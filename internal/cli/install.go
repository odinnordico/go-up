package cli

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/odinnordico/go-up/internal/download"
	"github.com/odinnordico/go-up/internal/gotool"
	"github.com/odinnordico/go-up/internal/i18n"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
	"github.com/odinnordico/go-up/internal/verify"
)

// installReport is the document of CLI.md §5.2.
type installReport struct {
	Status string `json:"status"`
	// PreviousVersion is the version of the Go checked before the run, and InstalledVersion
	// the version installed when it ends: the target once it is installed, the previous one
	// otherwise.
	PreviousVersion  string `json:"previous_version"`
	InstalledVersion string `json:"installed_version"`
	Mode             string `json:"mode"`
	GOROOT           string `json:"goroot"`
	PathVerified     bool   `json:"path_verified"`
	PathShadowed     bool   `json:"path_shadowed"`
	ShadowBinary     string `json:"shadow_binary"`
	RebootRequired   bool   `json:"reboot_required"`
}

// Statuses of an installation that changed nothing (CLI.md §5.2).
const (
	statusUpToDate  = "up_to_date"
	statusCancelled = "cancelled"
)

// installStatuses are the statuses of an installation that succeeded, by its action.
var installStatuses = map[upstream.Action]string{
	upstream.ActionInstall:   "installed",
	upstream.ActionUpgrade:   "updated",
	upstream.ActionDowngrade: "downgraded",
	upstream.ActionReplace:   "replaced",
	upstream.ActionReinstall: "reinstalled",
}

// installation is one run of the installation flow once its front half, shared with go-up
// check, has resolved what to install.
type installation struct {
	*app
	ctx context.Context
	// w is stdout: the lines of CLI.md §6 in text, the document of §5.2 with --json.
	w   io.Writer
	o   *options
	res checkResult
	// kind is how the artifact is installed, and goroot where.
	kind   install.Kind
	goroot string
}

// install runs go-up: it resolves the target as go-up check does, refuses a Go that a manager
// owns, checks the permissions and leftovers of an earlier run, asks for confirmation, and then
// downloads, installs and verifies Go (DESIGN §2).
func (a *app) install(ctx context.Context, w io.Writer, o *options) error {
	res, err := a.resolve(ctx, w, o)
	if err != nil {
		return err
	}
	if res.report.Action == upstream.ActionNone {
		if !o.json {
			return a.printCheck(w, res)
		}
		r := res.report
		return writeJSON(w, installReport{
			Status: statusUpToDate, PreviousVersion: r.CurrentVersion, InstalledVersion: r.CurrentVersion,
			Mode: string(r.DetectedMode), GOROOT: r.GOROOT,
		})
	}
	if res.owner != nil {
		return a.managedError(res)
	}
	in := &installation{app: a, ctx: ctx, w: w, o: o, res: res, kind: install.KindArchive, goroot: res.report.GOROOT}
	if res.kind == upstream.KindInstaller {
		in.kind = install.KindPkg
		if a.sys.goos == "windows" {
			in.kind = install.KindMSI
		}
	}
	return in.run()
}

// managedError is package_manager_managed for a Go that a package or version manager owns
// (CLI.md §6, Scenario C), with the manager's command when it has one. No flag overrides it.
func (a *app) managedError(res checkResult) error {
	r, owner := res.report, res.owner
	data := map[string]string{
		"Manager": owner.ManagerName,
		"Binary":  cmp.Or(owner.GoBinary, owner.GOROOT),
		"Command": r.SuggestedCommand,
		"Target":  r.TargetVersion,
	}
	how := "error.managed.no_command"
	switch {
	case r.SuggestedCommand == "":
	case r.UpdateAvailable:
		how = "error.managed.update"
	default:
		how = "error.managed.command"
	}
	message := a.msg("error.managed.detected", data) + "\n" + a.msg(how, data) + "\n\n" + a.msg("error.managed.remove", data)
	return &codedError{code: codePackageManagerManaged, message: message}
}

// run carries out the installation that in describes.
func (in *installation) run() error {
	res, o := in.res, in.o
	if !o.json {
		if _, err := io.WriteString(in.w, in.summary(res)+"\n"); err != nil {
			return err
		}
	}
	native := in.kind != install.KindArchive
	silent := native && (o.silent || o.unattended)
	if !native {
		// Only a backup that holds the sole copy of the previous installation stops it here.
		// What cannot be read is left for the installation, which may run as root, to report.
		// The backups are next to the directory that a link at GOROOT leads to.
		root := cmp.Or(res.resolved, in.goroot)
		if left, err := in.sys.findLeftovers(root); errors.Is(err, install.ErrLeftoverBackup) {
			return in.withRestore(err, left.Backups, root)
		}
	}
	pre := install.PreflightOptions{Kind: in.kind, Silent: silent, NoElevate: o.noElevate, Terminal: in.sys.terminal}
	if !native {
		pre.GOROOT = in.goroot
	}
	elevation, err := in.sys.preflight(pre)
	if err != nil {
		return in.elevationError(err)
	}

	nopts := install.NativeOptions{
		Kind:      in.kind,
		SHA256:    res.artifact.SHA256,
		Silent:    silent,
		Reinstall: res.report.Action == upstream.ActionReinstall,
		Version:   res.release.Version,
		Elevation: elevation,
	}
	if in.kind == install.KindPkg {
		nopts.InstalledVersion = in.installedVersion
		// The guard let /usr/local/go through only absent, empty or holding a Go, which the
		// .pkg deletes. Nothing is run before the user agrees.
		in.notes(nopts.Notes(res.state == install.GOROOTRecognized))
	}

	if !o.yes {
		if o.json || !in.sys.terminal {
			return &codedError{code: codeConfirmationRequired, message: in.text("error.confirmation_required")}
		}
		data := map[string]string{"Current": in.current(res), "Target": res.release.Version}
		ok, err := in.confirm(in.ctx, in.msg("prompt."+string(res.report.Action), data))
		if err != nil {
			return err
		}
		if !ok {
			return in.finish(statusCancelled, verify.Result{})
		}
	}

	ws, err := download.NewWorkspace()
	if err != nil {
		return err
	}
	// The workspace is closed explicitly once the installation succeeds; Close then does
	// nothing. Otherwise it is removed here, unless an installer may still read the artifact.
	defer func() { _ = ws.Close() }()
	artifact, err := in.download(ws)
	if err != nil {
		return err
	}

	var (
		reboot bool
		status = installStatuses[res.report.Action]
	)
	if native {
		nopts.Artifact = artifact
		if status, reboot, err = in.native(nopts, ws); err != nil {
			return err
		}
		if status == statusCancelled {
			return in.finish(status, verify.Result{})
		}
	} else if err := in.archive(artifact, elevation); err != nil {
		return err
	}

	result, err := in.sys.verify(in.ctx, verify.Target{GOROOT: in.goroot, Version: res.release.Version, RebootRequired: reboot, Installer: native})
	if err != nil {
		if in.ctx.Err() != nil {
			return in.interruptedAfterInstall()
		}
		return err
	}
	in.verifyWarnings(result.Warnings)
	guidance, err := result.Guidance(in.loc)
	if err != nil {
		return err
	}
	switch {
	case result.Status != verify.StatusOK:
		fmt.Fprintln(in.sys.stderr, guidance)
	case !o.json:
		if _, err := fmt.Fprintln(in.w, guidance); err != nil {
			return err
		}
	}

	if err := in.say("install.cleaning_up", nil); err != nil {
		return err
	}
	if err := ws.Close(); err != nil {
		in.warning("warning.workspace_not_removed", map[string]string{"Detail": err.Error()})
	}
	return in.finish(status, result)
}

// installedVersion returns the version of the Go in GOROOT, where the .pkg installs, or "" when
// there is none, as NativeOptions.InstalledVersion requires: what its go reports, or the first
// line of its VERSION file when go cannot run, as one built for another architecture.
func (in *installation) installedVersion(ctx context.Context) (string, error) {
	target := in.target()
	version, err := in.sys.goVersion(ctx, target.Join(in.goroot, "bin", target.GoExe()))
	if err == nil {
		return version, nil
	}
	data, readErr := in.sys.readFile(target.Join(in.goroot, "VERSION"))
	line, _, _ := strings.Cut(string(data), "\n")
	if line = strings.TrimSpace(line); readErr == nil && line != "" {
		return line, nil
	}
	if errors.Is(err, fs.ErrNotExist) && errors.Is(readErr, fs.ErrNotExist) {
		return "", nil
	}
	return "", err
}

// say writes the line key of CLI.md §6 to stdout, which holds only the document with --json.
func (in *installation) say(key string, data any) error {
	if in.o.json {
		return nil
	}
	_, err := fmt.Fprintln(in.w, in.msg(key, data))
	return err
}

// notice writes the line key where the user sees it before something happens: on stdout, with
// the lines of CLI.md §6, and on stderr with --json.
func (in *installation) notice(key string, data any) error {
	w := in.w
	if in.o.json {
		w = in.sys.stderr
	}
	_, err := fmt.Fprintln(w, in.msg(key, data))
	return err
}

// download fetches and verifies the artifact into ws, showing its progress on stderr except
// with --json, and returns its path. The progress is the line of the download: it names the
// file.
func (in *installation) download(ws *download.Workspace) (string, error) {
	name := in.res.artifact.Filename
	d := &download.Downloader{HTTPClient: in.sys.releases.HTTPClient}
	var progress *download.Reporter
	if !in.o.json {
		progress = download.NewReporter(in.sys.stderr, in.loc, name)
		d.Progress = progress.Update
	}
	path, err := d.Download(in.ctx, ws.Dir(), in.res.artifact)
	if progress != nil {
		// Its errors are those of stderr, where nothing else could be reported either.
		_ = progress.Close()
	}
	if err != nil {
		return "", err
	}
	return path, in.say("install.checksum_ok", nil)
}

// archive installs the archive at artifact into GOROOT, through sudo when elevation says so.
func (in *installation) archive(artifact string, elevation install.Elevation) error {
	target := in.target()
	format := install.ArchiveFormatTarGz
	if in.sys.goos == "windows" {
		format = install.ArchiveFormatZip
	}
	opts := install.ArchiveOptions{
		Artifact:     artifact,
		Format:       format,
		GOROOT:       in.goroot,
		Home:         in.userHome(),
		Version:      in.res.release.Version,
		RunGoVersion: in.sys.goVersion,
	}
	data := map[string]string{"GOROOT": in.goroot, "Version": in.res.release.Version, "Dir": target.Dir(in.goroot)}
	if elevation != install.ElevationNone {
		if err := in.notice("install.sudo_archive", data); err != nil {
			return err
		}
	}
	step := "install.installing"
	if in.res.local.Installed {
		step = "install.backing_up"
	}
	if err := in.say(step, data); err != nil {
		return err
	}

	var (
		result install.ArchiveResult
		err    error
	)
	if elevation == install.ElevationNone {
		result, err = in.sys.installArchive(in.ctx, opts)
	} else {
		result, err = in.sys.installArchiveElevated(in.ctx, opts, install.ElevateOptions{Elevation: elevation, SHA256: in.res.artifact.SHA256})
	}
	// The backups belong where links lead.
	goroot := cmp.Or(result.GOROOT, in.goroot)
	in.archiveWarnings(result.Warnings, goroot)
	if errors.Is(err, install.ErrRollbackFailed) && result.BackupPath != "" {
		return in.withRestore(err, []string{result.BackupPath}, goroot)
	}
	return in.afterInstall(result.Signal, in.elevationError(err))
}

// native runs the official installer on the artifact in nopts and returns the status of the
// installation and whether Windows must restart. The artifact is kept when the installer may
// still read it.
func (in *installation) native(nopts install.NativeOptions, ws *download.Workspace) (status string, reboot bool, err error) {
	if nopts.Elevation != install.ElevationNone {
		if err := in.notice("install.sudo_pkg", nil); err != nil {
			return "", false, err
		}
	}
	if err := in.say("install.running_installer", map[string]string{"File": in.res.artifact.Filename}); err != nil {
		return "", false, err
	}
	result, err := in.sys.installNative(in.ctx, nopts)
	in.archiveWarnings(result.Warnings, in.goroot)
	if result.KeepArtifact {
		in.warning("warning.artifact_kept", map[string]string{"Dir": ws.Keep()})
	}
	// NativeInstalled comes without an error.
	if result.Status == install.NativeInstalled && in.kind == install.KindMSI {
		in.goroot = in.msiLocation()
	}
	if err := in.afterInstall(result.Signal, in.elevationError(err)); err != nil {
		return "", false, err
	}
	status = installStatuses[in.res.report.Action]
	if result.Status == install.NativeCancelled {
		status = statusCancelled
	}
	return status, result.RebootRequired, nil
}

// msiLocation returns where Windows Installer says that the .msi installed Go, which the user
// can change in the installer, or, with a warning, where it installs by default when it cannot
// say.
func (in *installation) msiLocation() string {
	location, err := in.sys.installerLocation(in.res.artifact.Arch)
	if err == nil && location != "" {
		return location
	}
	key, data := "warning.msi_location_missing", map[string]string{"GOROOT": in.goroot}
	if err != nil {
		key, data["Detail"] = "warning.msi_location_failed", err.Error()
	}
	in.warning(key, data)
	return in.goroot
}

// afterInstall returns the error of an installation and the signal held while it ran (DESIGN
// §3.5): the run stops as interrupted, saying what state Go is in. A failed rollback matters
// more, and keeps its own code.
func (in *installation) afterInstall(sig os.Signal, err error) error {
	interrupted := sig != nil || in.ctx.Err() != nil
	switch {
	case err == nil && interrupted:
		return in.interruptedAfterInstall()
	case err == nil, !interrupted, errors.Is(err, install.ErrRollbackFailed), errors.Is(err, context.Canceled):
		return err
	}
	return &codedError{code: codeInterrupted, message: in.msg("error.interrupted_install", map[string]string{"Detail": detailOf(err)})}
}

// interruptedAfterInstall is interrupted for a run stopped by a signal once Go was installed.
func (in *installation) interruptedAfterInstall() error {
	data := map[string]string{"Version": in.res.release.Version, "GOROOT": in.goroot}
	return &codedError{code: codeInterrupted, message: in.msg("error.interrupted_installed", data)}
}

// finish reports the outcome of the installation (CLI.md §5.2 and §6).
func (in *installation) finish(status string, result verify.Result) error {
	local := in.res.local
	r := installReport{
		Status:           status,
		PreviousVersion:  local.Version,
		InstalledVersion: in.res.release.Version,
		Mode:             in.res.kind,
		GOROOT:           in.goroot,
		PathVerified:     result.Status == verify.StatusOK,
		PathShadowed:     result.Status == verify.StatusShadowed,
		RebootRequired:   result.Status == verify.StatusRebootRequired,
	}
	if r.PathShadowed {
		r.ShadowBinary = result.PathBinary
	}
	if status == statusCancelled {
		r.InstalledVersion = local.Version
	}
	if in.o.json {
		return writeJSON(in.w, r)
	}
	return in.say("install.status."+status, map[string]string{"Version": in.res.release.Version, "GOROOT": in.goroot})
}

// confirm asks question and reads the answer (CLI.md §6): yes or no, where Enter and the end of
// the input mean no. The question goes to stderr, like the progress of the download, so that it
// is seen when stdout is redirected. A signal stops the wait.
func (in *installation) confirm(ctx context.Context, question string) (bool, error) {
	ok, err := i18n.Confirm(contextReader{ctx: ctx, r: in.sys.stdin}, in.sys.stderr, in.loc, question)
	if err != nil {
		// The line of the question is still open.
		fmt.Fprintln(in.sys.stderr)
	}
	if errors.Is(err, io.EOF) {
		return false, nil
	}
	return ok, err
}

// contextReader reads r until ctx ends. A read of a terminal cannot be interrupted, so each one
// runs in a goroutine of its own, which a signal leaves blocked until the process ends.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	type result struct {
		n   int
		err error
	}
	buf := make([]byte, len(p))
	done := make(chan result, 1)
	go func() {
		n, err := c.r.Read(buf)
		done <- result{n, err}
	}()
	select {
	case <-c.ctx.Done():
		return 0, c.ctx.Err()
	case res := <-done:
		return copy(p, buf[:res.n]), res.err
	}
}

// notes writes what the user should know before the native installer runs, on stderr.
func (in *installation) notes(notes []install.NativeNote) {
	for _, n := range notes {
		fmt.Fprintln(in.sys.stderr, in.msg("note.line", map[string]string{"Message": in.text("note." + string(n))}))
	}
}

// warning writes the warning key on stderr.
func (a *app) warning(key string, data any) {
	fmt.Fprintln(a.sys.stderr, a.msg("warning.line", map[string]string{"Message": a.msg(key, data)}))
}

// archiveWarnings writes the warnings of an installation on stderr. A backup of an interrupted
// run is shown with the command that restores it in place of the GOROOT at goroot.
func (in *installation) archiveWarnings(warnings []install.ArchiveWarning, goroot string) {
	for _, w := range warnings {
		data := map[string]string{"Detail": w.Detail, "GOROOT": goroot}
		if w.Code == install.ArchiveWarnLeftoverBackup {
			data["Command"], _ = install.RestoreCommand(w.Detail, goroot)
		}
		in.warning("warning."+string(w.Code), data)
	}
}

// verifyWarnings writes the warnings of the verification on stderr. A relative entry of PATH is
// not among them: the guidance explains it.
func (in *installation) verifyWarnings(warnings []verify.Warning) {
	for _, w := range warnings {
		if w.Code != verify.WarnRelativePathEntry {
			in.warning("warning."+string(w.Code), map[string]string{"Detail": w.Detail})
		}
	}
}

// withRestore adds to the message of err, a failed rollback or a leftover backup, the command
// that restores each backup as goroot.
func (in *installation) withRestore(err error, backups []string, goroot string) error {
	code, message := in.describe(err)
	for _, backup := range backups {
		command, occupied := install.RestoreCommand(backup, goroot)
		key := "error.restore"
		if occupied {
			key = "error.restore_occupied"
		}
		message += "\n" + in.msg(key, map[string]string{"Backup": backup, "GOROOT": goroot, "Command": command})
	}
	return &codedError{code: code, message: message}
}

// elevationError explains an *install.ElevationError: why administrator privileges are needed,
// and what to do instead.
func (in *installation) elevationError(err error) error {
	var el *install.ElevationError
	if !errors.As(err, &el) {
		return err
	}
	key := "error.elevation_required"
	switch el.Reason {
	case install.ElevationGOROOTNotWritable:
		key = "error.elevation.no_elevate"
		if in.sys.goos == "windows" {
			key = "error.elevation.windows"
		}
	case install.ElevationSilentPkg:
		key = "error.elevation.silent_pkg"
	case install.ElevationSilentMSI:
		key = "error.elevation.silent_msi"
	case install.ElevationSudoFailed:
		key = "error.elevation.sudo_failed"
	}
	detail := detailOf(err)
	if el.Err != nil {
		// Why sudo failed, without the reason that the message gives in its own words.
		detail = el.Err.Error()
	}
	data := map[string]string{"Path": el.Path, "Detail": detail, "Example": in.userGOROOT()}
	return &codedError{code: codeElevationRequired, message: in.msg(key, data)}
}

// userGOROOT is the folder that the guidance of error.elevation.windows suggests: Go in the
// user's programs, expanded and quoted, so that it works in PowerShell and in cmd.
func (in *installation) userGOROOT() string {
	local := in.sys.getenv("LOCALAPPDATA")
	if local == "" {
		return `%LOCALAPPDATA%\Programs\Go`
	}
	return `"` + in.target().Join(local, "Programs", "Go") + `"`
}

// goVersionTimeout bounds how long go version may run.
const goVersionTimeout = time.Minute

// maxGoVersionOutput bounds the output of go version, which is one short line: more is a
// program that is not go, or one that is broken.
const maxGoVersionOutput = 64 << 10

// goRunner runs go version for the installation: with env as the whole environment of go, in a
// process group of its own, which the terminal's Ctrl+C does not reach, and for at most timeout.
// What go writes on stderr goes to stderr.
type goRunner struct {
	env     []string
	timeout time.Duration
	stderr  io.Writer
}

// goEnviron returns the environment of every go that go-up runs: detection's, the check of an
// installation and the verification's. It is env without GOROOT and with GOTOOLCHAIN=local
// (gotool.OS.Environ), so that neither a go.mod nor a stale GOROOT changes the answer, or, when
// go-up runs as root on Unix, the minimal one of the privileged step (install.GoVersionEnv), so
// that go writes nothing as root in the user's directories.
func goEnviron(goos string, root bool, env []string) []string {
	if goos != "windows" && root {
		return install.GoVersionEnv()
	}
	return gotool.OS{GOOS: goos}.Environ(env)
}

// version runs goBinary version and returns the version it reports, such as "go1.27.5".
func (g goRunner) version(ctx context.Context, goBinary string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, g.timeout)
	defer cancel()
	run, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(run, goBinary, "version")
	cmd.Env = g.env
	cmd.SysProcAttr = ownProcessGroup()
	out := &cappedBuffer{full: kill}
	cmd.Stdout, cmd.Stderr = out, g.stderr
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	switch {
	case out.over:
		return "", fmt.Errorf("%s version wrote more than %d bytes", goBinary, maxGoVersionOutput)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "", fmt.Errorf("%s version did not answer within %v", goBinary, g.timeout)
	case err != nil:
		return "", err
	}
	_, version, ok := gotool.ParseVersion(out.String())
	if !ok {
		return "", fmt.Errorf("unexpected output of %s version: %.200q", goBinary, out.String())
	}
	return version, nil
}

// cappedBuffer keeps what go writes on stdout, up to maxGoVersionOutput bytes. A write past
// that is refused, and full is called to end go. The buffer is not embedded: its ReadFrom,
// which io.Copy prefers, would bypass Write.
type cappedBuffer struct {
	buf  bytes.Buffer
	full func()
	over bool
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if b.buf.Len()+len(p) > maxGoVersionOutput {
		if !b.over {
			b.over = true
			b.full()
		}
		return 0, errGoVersionOutput
	}
	return b.buf.Write(p)
}

func (b *cappedBuffer) String() string { return b.buf.String() }

// errGoVersionOutput refuses the output of a go version that passes maxGoVersionOutput.
var errGoVersionOutput = errors.New("output too large")
