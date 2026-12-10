package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/odinnordico/go-up/internal/download"
)

// PrivilegedCommand is the name of the hidden command that runs the privileged step; see
// RunPrivileged.
const PrivilegedCommand = "__install"

// PrivilegedNoResultStatus is the exit status of PrivilegedCommand when RunPrivileged could not
// write its result. It is neither 0, the status once the result is written, nor 1, which sudo
// uses when it does not run the command, so that go-up can tell the two failures apart.
const PrivilegedNoResultStatus = 3

// ArchiveWarnPrivilegedTemp: a private directory that holds a copy of the artifact was not
// removed (Detail: its path), because the removal failed or because the installer may still be
// reading the copy. Only root, or administrators, can use it.
const ArchiveWarnPrivilegedTemp ArchiveWarningCode = "privileged_temp_not_removed"

const (
	// maxArtifactBytes bounds the copy of the artifact. The largest official file is a few
	// hundred MiB; internal/download refuses anything above the same limit.
	maxArtifactBytes = 1 << 30
	sha256HexLen     = 64

	privilegedTempPattern = "go-up-privileged-*"
)

// privilegedRequest is what the unprivileged go-up asks the privileged step to install. It
// travels as the arguments of PrivilegedCommand, one --name=value each.
type privilegedRequest struct {
	// Kind is KindArchive or KindPkg.
	Kind Kind
	// Artifact is the absolute path of the verified artifact, which the user can change.
	Artifact string
	// SHA256 is its published digest, as 64 lowercase hexadecimal digits.
	SHA256 string

	// Format, GOROOT and Version are those of ArchiveOptions; Home, when not empty, too. Only
	// an archive has them.
	Format  ArchiveFormat
	GOROOT  string
	Version string
	Home    string
}

// The names of the arguments, in the order they are written.
const (
	argKind     = "kind"
	argArtifact = "artifact"
	argSHA256   = "sha256"
	argFormat   = "format"
	argGOROOT   = "goroot"
	argVersion  = "version"
	argHome     = "home"
)

// args encodes r as --name=value arguments. A value is never split or quoted: each argument is
// one element of the command, and the name ends at the first "=".
func (r privilegedRequest) args() []string {
	args := []string{
		"--" + argKind + "=" + string(r.Kind),
		"--" + argArtifact + "=" + r.Artifact,
		"--" + argSHA256 + "=" + r.SHA256,
	}
	if r.Kind == KindArchive {
		args = append(args,
			"--"+argFormat+"="+string(r.Format),
			"--"+argGOROOT+"="+r.GOROOT,
			"--"+argVersion+"="+r.Version,
		)
		if r.Home != "" {
			args = append(args, "--"+argHome+"="+r.Home)
		}
	}
	return args
}

// parsePrivilegedArgs decodes the arguments of PrivilegedCommand. It is strict: every argument
// is --name=value with a known name, given once, with a value that is valid for the kind;
// anything else is an error.
func parsePrivilegedArgs(args []string) (privilegedRequest, error) {
	values := make(map[string]string, len(args))
	for _, arg := range args {
		name, value, ok := strings.Cut(strings.TrimPrefix(arg, "--"), "=")
		switch {
		case !strings.HasPrefix(arg, "--") || !ok:
			return privilegedRequest{}, fmt.Errorf("argument %q is not --name=value", arg)
		case !slices.Contains([]string{argKind, argArtifact, argSHA256, argFormat, argGOROOT, argVersion, argHome}, name):
			return privilegedRequest{}, fmt.Errorf("unknown argument --%s", name)
		}
		if _, dup := values[name]; dup {
			return privilegedRequest{}, fmt.Errorf("argument --%s is given twice", name)
		}
		values[name] = value
	}
	kind := Kind(values[argKind])
	allowed := []string{argKind, argArtifact, argSHA256}
	if kind == KindArchive {
		allowed = append(allowed, argFormat, argGOROOT, argVersion, argHome)
	}
	for name := range values {
		if !slices.Contains(allowed, name) {
			return privilegedRequest{}, fmt.Errorf("argument --%s does not apply to kind %q", name, kind)
		}
	}
	r := privilegedRequest{
		Kind:     kind,
		Artifact: values[argArtifact],
		SHA256:   values[argSHA256],
		Format:   ArchiveFormat(values[argFormat]),
		GOROOT:   values[argGOROOT],
		Version:  values[argVersion],
		Home:     values[argHome],
	}
	if h, given := values[argHome]; given && h == "" {
		return privilegedRequest{}, errors.New("argument --home is empty")
	}
	return r, r.validate()
}

// validate checks every field of r, so that a request is refused before sudo asks for a
// password, and again by the privileged step. Paths must be valid UTF-8, so that the result,
// which is JSON, can name them exactly.
func (r privilegedRequest) validate() error {
	for _, p := range []string{r.Artifact, r.GOROOT, r.Home} {
		if !utf8.ValidString(p) {
			return fmt.Errorf("path %q is not valid UTF-8", p)
		}
	}
	switch {
	case r.Kind != KindArchive && r.Kind != KindPkg:
		return fmt.Errorf("kind %q is not %q or %q", r.Kind, KindArchive, KindPkg)
	case !filepath.IsAbs(r.Artifact):
		return fmt.Errorf("artifact %q is not an absolute path", r.Artifact)
	case !isSHA256Hex(r.SHA256):
		return fmt.Errorf("sha256 %q is not 64 lowercase hexadecimal digits", r.SHA256)
	case r.Kind == KindPkg:
		return nil
	case r.Format != ArchiveFormatTarGz && r.Format != ArchiveFormatZip:
		return fmt.Errorf("format %q is not %q or %q", r.Format, ArchiveFormatTarGz, ArchiveFormatZip)
	case !filepath.IsAbs(r.GOROOT):
		return fmt.Errorf("goroot %q is not an absolute path", r.GOROOT)
	case !isGoVersion(r.Version):
		return fmt.Errorf("version %q is not a go version", r.Version)
	case r.Home != "" && !filepath.IsAbs(r.Home):
		return fmt.Errorf("home %q is not an absolute path", r.Home)
	}
	return nil
}

// isSHA256Hex reports whether s is a SHA-256 digest in exactly 64 lowercase hexadecimal digits.
// A copy of internal/download's, which keeps its own private.
func isSHA256Hex(s string) bool {
	if len(s) != sha256HexLen {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// isGoVersion reports whether v looks like a version go reports, such as go1.27.5 or
// go1.27rc1: "go" followed by a digit, then digits, lowercase letters and dots.
func isGoVersion(v string) bool {
	rest, ok := strings.CutPrefix(v, "go")
	if !ok || rest == "" || rest[0] < '0' || rest[0] > '9' {
		return false
	}
	return !strings.ContainsFunc(rest, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && r != '.'
	})
}

// RunPrivileged is the privileged step: go-up runs it as root through sudo, as the hidden
// PrivilegedCommand with args, which are go-up's own and must reach it as they are: the command
// must not parse them as flags (cobra's DisableFlagParsing), and in particular the --version
// flag of the root command must not take --version=go1.27.5.
//
// It copies the artifact into a temporary directory that only root can use, refusing a
// symbolic link and anything but a regular file and reading at most 1 GiB; checks the SHA-256
// digest of the copy, since the original can be changed by the user; installs the copy, an
// archive with InstallArchive, which applies the GOROOT guard again, or a .pkg with installer;
// and removes the directory. The temporary directory is created in os.TempDir, which must be
// owned by root, as must every directory above it, and none of them may be writable by others
// unless it is sticky.
//
// It writes exactly one JSON document to stdout, whatever happens, and everything else, such
// as the output of installer and go, to stderr; a panic is reported in the document too, and
// then goes on. The caller exits with status 0 once the document is written; RunPrivileged
// returns an error only when it could not be, and the caller then exits with
// PrivilegedNoResultStatus. ctx must end on SIGINT, SIGTERM and SIGHUP (closing the terminal):
// they stop the step before it changes anything, and are held while the trees are swapped or
// installer runs.
func RunPrivileged(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	return newNativeInstaller().runPrivileged(ctx, args, stdout, stderr)
}

func (n *nativeInstaller) runPrivileged(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	defer func() {
		if p := recover(); p != nil {
			// The document is all go-up reads, so it is written before the panic goes on.
			_ = writeReport(stdout, ArchiveResult{}, installFailed("run the privileged step", fmt.Errorf("panic: %v", p)))
			panic(p)
		}
	}()
	var res ArchiveResult
	req, err := parsePrivilegedArgs(args)
	if err != nil {
		err = installFailed("read the request", err)
	} else {
		res, err = n.privileged(ctx, req, stderr)
	}
	return writeReport(stdout, res, err)
}

// writeReport writes the document that reports res and err to w, as one line. A message can
// hold a path that is not UTF-8; it is mangled rather than lost, since the document must be
// written whatever happens.
func writeReport(w io.Writer, res ArchiveResult, err error) error {
	var b bytes.Buffer
	if err := json.MarshalWrite(&b, reportDocument(res, err), jsontext.AllowInvalidUTF8(true)); err != nil {
		return err
	}
	b.WriteByte('\n')
	_, err = w.Write(b.Bytes())
	return err
}

// privileged installs a private copy of what req names.
func (n *nativeInstaller) privileged(ctx context.Context, req privilegedRequest, stderr io.Writer) (res ArchiveResult, err error) {
	if err := ctx.Err(); err != nil {
		return res, err
	}
	dir, err := n.privateTemp()
	if err != nil {
		return res, err
	}
	defer func() {
		if rmErr := os.RemoveAll(dir); rmErr != nil {
			res.Warnings = append(res.Warnings, ArchiveWarning{Code: ArchiveWarnPrivilegedTemp, Detail: dir})
		}
	}()

	name := "go.pkg"
	if req.Kind == KindArchive {
		name = "go." + string(req.Format)
	}
	artifact, err := n.copyArtifact(ctx, req.Artifact, filepath.Join(dir, name), req.SHA256)
	if err != nil {
		return res, err
	}

	if req.Kind == KindPkg {
		res.Signal, err = n.installPkg(ctx, artifact, stderr)
		return res, err
	}
	// The deferred removal adds its warning to what the installation reports.
	return n.installArchive(ctx, ArchiveOptions{
		Artifact: artifact,
		Format:   req.Format,
		GOROOT:   req.GOROOT,
		Home:     req.Home,
		Version:  req.Version,
		RunGoVersion: func(ctx context.Context, goBinary string) (string, error) {
			return n.runGoVersion(ctx, dir, goBinary, stderr)
		},
	})
}

// privateTemp creates a directory that only this user can use, in a temporary directory that
// nobody else can replace it in: it, and every directory above it, must be owned by root or by
// this user, and must not be writable by others unless it is sticky.
func (n *nativeInstaller) privateTemp() (string, error) {
	base, err := filepath.EvalSymlinks(n.tempBase())
	if err != nil {
		return "", installFailed("locate the temporary directory", err)
	}
	// base is resolved: untrustedDir sees what it is and refuses anything but a directory.
	reason, err := untrustedDir(base, n.lstat, n.ownerOf, n.euid())
	switch {
	case err != nil:
		return "", err
	case reason != "":
		return "", installFailed("use "+base, fmt.Errorf("%s, so someone else could replace the private copy", reason))
	}
	dir, err := os.MkdirTemp(base, privilegedTempPattern) // mode 0700
	if err != nil {
		return "", installFailed("create a temporary directory", err)
	}
	return dir, nil
}

// copyArtifact copies the regular file src to dst, which must not exist, and checks the
// SHA-256 digest of what it wrote against want. src must not be a symbolic link; it is opened
// without following one where the system allows, and must still be the file that was looked
// at once open.
func (n *nativeInstaller) copyArtifact(ctx context.Context, src, dst, want string) (string, error) {
	info, err := os.Lstat(src)
	if err != nil {
		return "", installFailed("inspect "+src, err)
	}
	if !info.Mode().IsRegular() {
		return "", installFailed("copy "+src, fmt.Errorf("it is not a regular file (%v)", info.Mode().Type()))
	}
	in, err := n.openArtifact(src)
	if err != nil {
		return "", installFailed("open "+src, err)
	}
	defer func() { _ = in.Close() }()
	opened, err := in.Stat()
	if err != nil {
		return "", installFailed("inspect "+src, err)
	}
	if !os.SameFile(info, opened) {
		return "", installFailed("copy "+src, errors.New("it was replaced while being opened"))
	}

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", installFailed("create "+dst, err)
	}
	h := sha256.New()
	copied, err := io.Copy(io.MultiWriter(out, h), &ctxReader{ctx: ctx, r: io.LimitReader(in, n.maxBytes+1)})
	if closeErr := out.Close(); err == nil {
		err = closeErr
	}
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		return "", installFailed("copy "+src, err)
	case copied > n.maxBytes:
		return "", fmt.Errorf("%w: %s is larger than %d bytes", download.ErrChecksumMismatch, src, n.maxBytes)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return "", fmt.Errorf("%w: the copy of %s has SHA-256 %s, want %s", download.ErrChecksumMismatch, src, got, want)
	}
	return dst, nil
}

// goVersionEnv is the whole environment of the go that the privileged step runs as root. Nothing
// of the user's is passed on: GOTOOLCHAIN=local keeps go from fetching another toolchain,
// GOENV=off from reading a configuration file, and without HOME or XDG_CONFIG_HOME go has no
// configuration directory, so that telemetry turns itself off and writes nothing, as root, in
// the user's (macOS's sudo keeps HOME), and starts no process that outlives go version.
var goVersionEnv = []string{"GOTOOLCHAIN=local", "GOENV=off", "PATH=/usr/bin:/bin"}

// runGoVersion runs goBinary version in dir and returns the version it reports, as
// RunGoVersion of ArchiveOptions requires: with goVersionEnv as its whole environment, and in
// a process group of its own.
func runGoVersion(ctx context.Context, dir, goBinary string, stderr io.Writer) (string, error) {
	cmd := exec.CommandContext(ctx, goBinary, "version")
	cmd.Dir = dir
	cmd.Env = slices.Clone(goVersionEnv)
	cmd.SysProcAttr = ownProcessGroup()
	out := &boundedBuffer{limit: maxGoVersionBytes}
	cmd.Stdout, cmd.Stderr = out, stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		return "", err
	}
	version, ok := parseGoVersion(string(out.buf))
	if !ok || out.overflow {
		return "", fmt.Errorf("unexpected output of go version: %.200q", out.buf)
	}
	return version, nil
}

// parseGoVersion returns the version in the first line of the output of go version, such as
// go1.27.5 in "go version go1.27.5 linux/amd64". A copy of internal/verify's
// parseGoVersionOutput, which keeps its own private.
func parseGoVersion(out string) (string, bool) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "go version ")
	if !ok {
		return "", false
	}
	// The line was trimmed, so rest ends with a non-space character and has a field.
	return strings.Fields(rest)[0], true
}

// reportDoc is the JSON document of the privileged step. Its codes are internal to go-up.
type reportDoc struct {
	Status     string          `json:"status"`
	GOROOT     string          `json:"goroot,omitzero"`
	BackupPath string          `json:"backup_path,omitzero"`
	Warnings   []warningDoc    `json:"warnings,omitzero"`
	Signal     string          `json:"signal,omitzero"`
	Error      *reportErrorDoc `json:"error,omitzero"`
}

type warningDoc struct {
	Code   ArchiveWarningCode `json:"code"`
	Detail string             `json:"detail"`
}

type reportErrorDoc struct {
	// Codes names every sentinel the error wraps, so that the unprivileged go-up can wrap the
	// same ones (a failed rollback also wraps the failure that caused it).
	Codes   []string `json:"codes"`
	Message string   `json:"message"`
	// ExitCode is that of installer when it failed.
	ExitCode int `json:"exit_code,omitzero"`
}

const (
	reportOK    = "ok"
	reportError = "error"
)

// reportSentinel is an error the privileged step reports by name.
type reportSentinel struct {
	code string
	err  error
}

// reportSentinels are the errors the privileged step reports by name.
var reportSentinels = []reportSentinel{
	{"rollback_failed", ErrRollbackFailed},
	{"leftover_backup", ErrLeftoverBackup},
	{"unsafe_goroot", ErrUnsafeGOROOT},
	{"checksum_mismatch", download.ErrChecksumMismatch},
	{"verification_failed", ErrVerificationFailed},
	{"invalid_archive", ErrInvalidArchive},
	{"install_failed", ErrInstallFailed},
	{"permission_denied", fs.ErrPermission},
	{"interrupted", context.Canceled},
}

// reportWarnings are the warning codes the privileged step may report.
var reportWarnings = []ArchiveWarningCode{
	ArchiveWarnBackupNotRemoved, ArchiveWarnStagingNotRemoved,
	ArchiveWarnLeftoverBackup, ArchiveWarnLeftoverStaging, ArchiveWarnPrivilegedTemp,
}

// reportSignal is a signal the privileged step reports by name.
type reportSignal struct {
	name string
	sig  os.Signal
}

// reportSignals are the signals that are held, and so reported.
var reportSignals = []reportSignal{
	{"SIGINT", syscall.SIGINT},
	{"SIGTERM", syscall.SIGTERM},
	{"SIGHUP", syscall.SIGHUP},
}

// reportDocument is the JSON document that reports res and err.
func reportDocument(res ArchiveResult, err error) reportDoc {
	doc := reportDoc{Status: reportOK, GOROOT: res.GOROOT, BackupPath: res.BackupPath}
	for _, w := range res.Warnings {
		doc.Warnings = append(doc.Warnings, warningDoc(w))
	}
	for _, s := range reportSignals {
		if res.Signal == s.sig {
			doc.Signal = s.name
		}
	}
	if err == nil {
		return doc
	}
	doc.Status = reportError
	doc.Error = &reportErrorDoc{Message: err.Error()}
	for _, s := range reportSentinels {
		if errors.Is(err, s.err) {
			doc.Error.Codes = append(doc.Error.Codes, s.code)
		}
	}
	if doc.Error.Codes == nil {
		doc.Error.Codes = []string{"install_failed"}
	}
	if exit, ok := errors.AsType[*InstallerExitError](err); ok {
		doc.Error.ExitCode = exit.Code
	}
	return doc
}

// decodeReport reads the one JSON document of the privileged step strictly: unknown members,
// duplicate names, invalid UTF-8, trailing data, unknown codes and missing fields are refused,
// as ErrInstallFailed. The error the document reports is returned as the step's own, wrapping
// the sentinels it names.
func decodeReport(data []byte) (ArchiveResult, error) {
	fail := func(err error) (ArchiveResult, error) {
		return ArchiveResult{}, installFailed("read the result of the privileged step", err)
	}
	var doc reportDoc
	if err := json.UnmarshalRead(bytes.NewReader(data), &doc, json.RejectUnknownMembers(true)); err != nil {
		return fail(err)
	}
	rep := ArchiveResult{GOROOT: doc.GOROOT, BackupPath: doc.BackupPath}
	for _, w := range doc.Warnings {
		if !slices.Contains(reportWarnings, w.Code) || w.Detail == "" {
			return fail(fmt.Errorf("invalid warning %q %q", w.Code, w.Detail))
		}
		rep.Warnings = append(rep.Warnings, ArchiveWarning(w))
	}
	if doc.Signal != "" {
		i := slices.IndexFunc(reportSignals, func(s reportSignal) bool { return s.name == doc.Signal })
		if i < 0 {
			return fail(fmt.Errorf("unknown signal %q", doc.Signal))
		}
		rep.Signal = reportSignals[i].sig
	}
	switch {
	case doc.Status == reportOK && doc.Error == nil:
		return rep, nil
	case doc.Status != reportError || doc.Error == nil:
		return fail(fmt.Errorf("status %q with error %v", doc.Status, doc.Error))
	case len(doc.Error.Codes) == 0 || doc.Error.Message == "":
		return fail(errors.New("an error without codes or message"))
	}
	remote := &remoteError{msg: doc.Error.Message}
	for _, code := range doc.Error.Codes {
		i := slices.IndexFunc(reportSentinels, func(s reportSentinel) bool { return s.code == code })
		if i < 0 || slices.Contains(remote.wraps, reportSentinels[i].err) {
			return fail(fmt.Errorf("unknown or repeated error code %q", code))
		}
		remote.wraps = append(remote.wraps, reportSentinels[i].err)
	}
	if doc.Error.ExitCode != 0 {
		remote.wraps = append(remote.wraps, &InstallerExitError{Program: "installer", Code: doc.Error.ExitCode})
	}
	return rep, remote
}

// remoteError is an error that the privileged step reported: the text is the step's own, and it
// wraps the sentinels the step's error wrapped.
type remoteError struct {
	msg   string
	wraps []error
}

func (e *remoteError) Error() string   { return e.msg }
func (e *remoteError) Unwrap() []error { return e.wraps }
