// Package verify checks an installation after the installer has run: that the go binary
// of the target GOROOT reports the target version, and that "go" on PATH is that binary.
// It never changes the system; when PATH needs attention it only produces instructions.
package verify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/odinnordico/go-up/internal/upstream"
)

// commandTimeout bounds every external command, since a broken go can hang.
const commandTimeout = 15 * time.Second

// The part of what a failed go wrote to stderr that is added to the error: it usually
// says why, such as "go: parsing $GOFLAGS: unknown flag -badflag".
const (
	maxStderrLines = 5
	maxStderrBytes = 1024
)

// ErrVerificationFailed indicates that the go binary of the target GOROOT does not report
// the target version: it printed something else, could not be run, or printed nothing
// recognizable. The error wraps what go actually reported, or why it could not be asked.
var ErrVerificationFailed = errors.New("installed go does not report the target version")

// Status is the outcome of the PATH check, and maps onto the install result of CLI.md:
// StatusOK is path_verified, StatusShadowed is path_shadowed (with Result.PathBinary as
// shadow_binary), StatusRebootRequired is reboot_required. StatusPathMissing is a
// path_verified of false without a shadow.
type Status string

const (
	// StatusOK means "go" on PATH is the go binary of the target GOROOT.
	StatusOK Status = "ok"
	// StatusPathMissing means there is no "go" on PATH.
	StatusPathMissing Status = "path_missing"
	// StatusShadowed means "go" on PATH is a different binary.
	StatusShadowed Status = "shadowed"
	// StatusRebootRequired means Windows Installer asked for a restart, so nothing was
	// checked: the new go may not be active until then.
	StatusRebootRequired Status = "reboot_required"
)

// WarningCode identifies a condition the caller should show to the user.
type WarningCode string

const (
	// WarnLookPathFailed: looking "go" up on PATH failed for a reason other than there
	// being no such program (Detail: why), so the PATH result may be wrong.
	WarnLookPathFailed WarningCode = "lookpath_failed"
	// WarnShadowVersionUnreadable: the go that shadows the new one could not be asked
	// for its version (Detail: why).
	WarnShadowVersionUnreadable WarningCode = "shadow_version_unreadable"
	// WarnRelativePathEntry: "go" was found through a relative PATH entry, such as an
	// empty one or ".", so it depends on the current directory (Detail: the path it
	// resolved to). It is reported as the shadow, but never run.
	WarnRelativePathEntry WarningCode = "relative_path_entry"
)

// Warning is a non-fatal observation made during verification.
type Warning struct {
	Code   WarningCode
	Detail string
}

// Target describes the installation to verify.
type Target struct {
	// GOROOT is the root the installer wrote to. It must be absolute by the rules of the
	// target OS (a leading "/", or a drive letter or UNC prefix on Windows); a relative
	// one is refused with an error that does not wrap ErrVerificationFailed.
	GOROOT string
	// Version is the version that was installed, such as "go1.27.5".
	Version string
	// RebootRequired is set when Windows Installer exited with 3010. Nothing is run
	// then.
	RebootRequired bool
	// Installer is set when a native installer (.pkg or .msi) did the install. Those
	// register GOROOT/bin for new terminals, which changes the advice when go is not on
	// PATH yet.
	Installer bool
}

// Result is what Verify found.
type Result struct {
	Status Status
	// GoBinary is the go binary of the target GOROOT.
	GoBinary string
	// Version is the version GoBinary reported, such as "go1.27.5". It is empty when
	// nothing was run (StatusRebootRequired) or the answer was unreadable.
	Version string
	// PathBinary is the go that PATH resolves to. It is empty when there is none. It is
	// also set for StatusOK, where it is the new binary itself: a caller reporting the
	// shadow_binary of CLI.md must do so for StatusShadowed only.
	PathBinary string
	// PathVersion is the version PathBinary reported when it shadows GoBinary. It is
	// empty when that go was not asked or could not answer.
	PathVersion string
	// Warnings lists non-fatal observations, in the order they were made.
	Warnings []Warning

	guide guide
}

// guide holds what Result.Guidance needs to write its advice.
type guide struct {
	goos      string
	shell     string // bash, zsh or fish; empty for any other
	installer bool
	binDir    string // GOROOT/bin
	pathDir   string // directory of the go that shadows the new one
	relative  bool   // the go on PATH was found through a relative entry and not run
	target    string // Target.Version
	output    string // first line of "go version" of the active go
}

// Verifier checks installations. Create it with New; every system interaction goes
// through a field so tests can replace it.
type Verifier struct {
	goos string
	env  []string // KEY=VALUE pairs, as os.Environ returns them

	lookPath     func(file string) (string, error)
	evalSymlinks func(path string) (string, error)
	// run executes a command; a non-zero exit status is an error.
	run     func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
	timeout time.Duration
}

// Verify checks t. The go binary of t.GOROOT is run first, with GOTOOLCHAIN=local and
// without GOROOT in its environment, and must report t.Version; otherwise the error wraps
// ErrVerificationFailed. Then "go" is looked up on PATH: Result.Status says whether it is
// the new binary, a different one (which is also run, to report its version), or missing.
// A "go" that PATH reaches through a relative entry is reported as the shadow but never
// run. A Windows restart skips all of this and runs nothing.
//
// The error is also non-nil, wrapping the context's error, when ctx ends first, and, not
// wrapping ErrVerificationFailed, when t.GOROOT is not absolute or, unless a restart is
// pending, t.Version is not a Go version.
func (v *Verifier) Verify(ctx context.Context, t Target) (Result, error) {
	if !v.isAbs(t.GOROOT) {
		return Result{}, fmt.Errorf("verify: target GOROOT %q is not an absolute path", t.GOROOT)
	}
	binDir := v.join(t.GOROOT, "bin")
	res := Result{
		GoBinary: v.join(binDir, v.goExe()),
		guide:    guide{goos: v.goos, shell: v.shell(), installer: t.Installer, binDir: binDir, target: t.Version},
	}
	if t.RebootRequired {
		res.Status = StatusRebootRequired
		return res, nil
	}
	want, err := upstream.NormalizeVersion(t.Version)
	if err != nil {
		return res, fmt.Errorf("verify: target version: %w", err)
	}

	line, got, err := v.goVersion(ctx, res.GoBinary)
	if err != nil {
		if ctx.Err() != nil {
			return res, fmt.Errorf("verify: %w", ctx.Err())
		}
		return res, fmt.Errorf("%w: %s: %w", ErrVerificationFailed, res.GoBinary, err)
	}
	res.Version = got
	if normalized, err := upstream.NormalizeVersion(got); err != nil || normalized != want {
		return res, fmt.Errorf("%w: %s printed %q, want %s", ErrVerificationFailed, res.GoBinary, line, t.Version)
	}
	res.guide.output = line

	pathGo, err := v.lookPath("go")
	switch {
	case errors.Is(err, exec.ErrDot):
		// Found through a relative PATH entry. It is reported as the shadow, but never
		// run: that would execute whatever the current directory holds.
		res.Status = StatusShadowed
		res.PathBinary = pathGo
		res.guide.relative = true
		res.warn(WarnRelativePathEntry, pathGo)
		return res, nil
	case err != nil:
		res.Status = StatusPathMissing
		if !errors.Is(err, exec.ErrNotFound) {
			res.warn(WarnLookPathFailed, err.Error())
		}
		return res, nil
	}
	res.PathBinary = pathGo
	if v.samePath(pathGo, res.GoBinary) {
		res.Status = StatusOK
		return res, nil
	}

	res.Status = StatusShadowed
	res.guide.pathDir = v.dir(pathGo)
	_, shadowVersion, err := v.goVersion(ctx, pathGo)
	switch {
	case err != nil && ctx.Err() != nil:
		return res, fmt.Errorf("verify: %w", ctx.Err())
	case err != nil:
		res.warn(WarnShadowVersionUnreadable, err.Error())
	default:
		res.PathVersion = shadowVersion
	}
	return res, nil
}

func (r *Result) warn(code WarningCode, detail string) {
	r.Warnings = append(r.Warnings, Warning{Code: code, Detail: detail})
}

var errUnexpectedOutput = errors.New("unexpected go version output")

// goVersion runs "go version" with bin and returns the first line of its output and the
// version token on it. A development build yields the token "devel".
func (v *Verifier) goVersion(ctx context.Context, bin string) (line, token string, err error) {
	ctx, cancel := context.WithTimeout(ctx, v.timeout)
	defer cancel()
	out, err := v.run(ctx, v.goEnviron(), bin, "version")
	if err != nil {
		err = withStderr(err)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			err = fmt.Errorf("timed out: %w", err)
		}
		return "", "", err
	}
	line, token, ok := parseGoVersionOutput(string(out))
	if !ok {
		return "", "", fmt.Errorf("%w: %q", errUnexpectedOutput, strings.TrimSpace(string(out)))
	}
	return line, token, nil
}

// withStderr adds to err the first lines of what the process wrote to stderr, when err
// is, or wraps, an exit error that carries some.
func withStderr(err error) error {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}
	var lines []string
	for _, line := range strings.Split(strings.ToValidUTF8(string(exit.Stderr), ""), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			lines = append(lines, line)
		}
		if len(lines) == maxStderrLines {
			break
		}
	}
	if len(lines) == 0 {
		return err
	}
	msg := strings.Join(lines, "; ")
	if len(msg) > maxStderrBytes {
		cut := maxStderrBytes
		for !utf8.RuneStart(msg[cut]) {
			cut--
		}
		msg = msg[:cut] + "…"
	}
	return fmt.Errorf("%w: %s", err, msg)
}

// parseGoVersionOutput extracts the first line of the output of "go version", such as
// "go version go1.27.5 linux/amd64", and the version on it, "go1.27.5".
func parseGoVersionOutput(out string) (line, token string, ok bool) {
	line, _, _ = strings.Cut(strings.TrimSpace(out), "\n")
	line = strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(line, "go version ")
	if !ok {
		return "", "", false
	}
	// The line was trimmed, so rest ends with a non-space character and has a field.
	return line, strings.Fields(rest)[0], true
}
