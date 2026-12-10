package install

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"runtime"
	"strings"
)

// Kind is how an artifact is installed.
type Kind string

const (
	// KindArchive is a .tar.gz or .zip unpacked by InstallArchive.
	KindArchive Kind = "archive"
	// KindPkg is a macOS .pkg, run by Installer.
	KindPkg Kind = "pkg"
	// KindMSI is a Windows .msi, run by Windows Installer.
	KindMSI Kind = "msi"
)

var (
	// ErrElevationRequired indicates that the installation needs administrator rights that
	// go-up may not or cannot obtain. It is reported by an *ElevationError, which says why.
	ErrElevationRequired = errors.New("administrator privileges are required")
	// ErrInstallerBusy indicates that Windows Installer refused to start because another
	// installation is in progress (exit status 1618). It is always reported together with
	// ErrInstallFailed and an *InstallerExitError; trying again later may succeed.
	ErrInstallerBusy = errors.New("another installation is in progress")
)

// InstallerExitError is the exit status of a native installer, or of the program that runs it,
// that did not succeed. It is reported together with ErrInstallFailed, except for sudo, whose
// failure is an *ElevationError.
type InstallerExitError struct {
	// Program is the name of the program, such as "installer" or "msiexec".
	Program string
	// Code is its exit status.
	Code int
}

func (e *InstallerExitError) Error() string {
	return fmt.Sprintf("%s exited with status %d", e.Program, e.Code)
}

// exitFailed is the error of a program that ended with a status that means failure.
func exitFailed(program string, code int) error {
	return fmt.Errorf("%w: %w", ErrInstallFailed, &InstallerExitError{Program: program, Code: code})
}

// NativeStatus is the outcome of a native installer that ran to its end.
type NativeStatus string

const (
	// NativeInstalled means the installer reported success.
	NativeInstalled NativeStatus = "installed"
	// NativeCancelled means the user cancelled the installer; nothing was changed. It maps to
	// the "cancelled" status and exit status 0.
	NativeCancelled NativeStatus = "cancelled"
)

// NativeNote is something to tell the user about a native installation.
type NativeNote string

const (
	// NotePkgRemovesGOROOT: a Go is installed in /usr/local/go, which the official .pkg
	// deletes before it installs, with no rollback.
	NotePkgRemovesGOROOT NativeNote = "pkg_removes_goroot"
	// NotePkgQuitInstaller: go-up waits until Installer quits, including an instance that was
	// already open, so the user has to quit Installer for go-up to finish.
	NotePkgQuitInstaller NativeNote = "pkg_quit_installer"
	// NotePkgCancelUndetectable: the same version is reinstalled through Installer, which
	// does not report a cancellation, so a cancelled reinstall is reported as installed.
	NotePkgCancelUndetectable NativeNote = "pkg_cancel_undetectable"
)

// NativeOptions describes one installation by a native installer.
type NativeOptions struct {
	// Kind is KindPkg (macOS) or KindMSI (Windows).
	Kind Kind
	// Artifact is the absolute path of the verified installer package.
	Artifact string
	// SHA256 is the published digest of the artifact, as 64 lowercase hexadecimal digits. An
	// .msi run by an elevated process, and a silent .pkg run through sudo, install a private
	// copy that is checked against it, since the artifact can be changed by the user who
	// downloaded it. Every .msi and a silent .pkg run through sudo require it.
	SHA256 string
	// Silent runs the installer without its user interface: installer -pkg, or msiexec
	// /qn /norestart.
	Silent bool
	// Reinstall says that the target version is the installed one. Windows Installer then
	// needs REINSTALL=ALL REINSTALLMODE=amus, or it opens its maintenance mode; a .pkg
	// reinstall through Installer cannot be told apart from a cancelled one.
	Reinstall bool
	// Version is the version the installed go reports after a successful installation, such
	// as "go1.27.5". It is required for a .pkg run through Installer.
	Version string
	// InstalledVersion returns the version of the Go in /usr/local/go, where the .pkg
	// installs, or "" when there is none. It is required for every .pkg: it is called before
	// the installer, for the notes, and after Installer quits, which does not report a
	// cancellation: an unchanged version means the user cancelled.
	InstalledVersion func(ctx context.Context) (string, error)
	// Elevation says how a silent .pkg obtains root, as Preflight decided. ElevationNone runs
	// installer in this process, which must then be root.
	Elevation Elevation
}

// Notes returns what the user should be told before the installer runs, given whether a Go is
// installed in /usr/local/go; NativeResult.Notes repeats them.
func (o NativeOptions) Notes(goInstalled bool) []NativeNote {
	if o.Kind != KindPkg {
		return nil
	}
	var notes []NativeNote
	if goInstalled {
		notes = append(notes, NotePkgRemovesGOROOT)
	}
	if !o.Silent {
		notes = append(notes, NotePkgQuitInstaller)
		if o.Reinstall {
			notes = append(notes, NotePkgCancelUndetectable)
		}
	}
	return notes
}

// NativeResult describes what a native installation did, also when it failed.
type NativeResult struct {
	// Status is the outcome when the installer ran to its end without an error.
	Status NativeStatus
	// RebootRequired: Windows Installer succeeded and asked for a restart (3010), or started
	// one (1641). The new go may not work until then.
	RebootRequired bool
	// Notes is what the user should be told; see NativeOptions.Notes.
	Notes []NativeNote
	// KeepArtifact: go-up stopped waiting for the installer because ctx ended, and the
	// installer may still be running and reading the artifact. The caller must not delete it,
	// and should print its path. It is not set when the installer runs on a private copy (an
	// .msi in an elevated process): the artifact can then be deleted, and a warning
	// ArchiveWarnPrivilegedTemp names the private directory that is kept instead.
	KeepArtifact bool
	// Signal is the first SIGINT, SIGTERM or SIGHUP that arrived while a silent .pkg was being
	// installed. They are held until installer ends, since stopping it halfway would leave no
	// Go at all; the caller should then stop as interrupted.
	Signal os.Signal
	// Warnings lists what the privileged step reports, and a private copy of an .msi that was
	// not removed (ArchiveWarnPrivilegedTemp).
	Warnings []ArchiveWarning
}

const (
	// maxReportBytes bounds the result of the privileged step, which lists a warning for each
	// directory an interrupted run left.
	maxReportBytes = 1 << 20
	// maxGoVersionBytes bounds what go version may print.
	maxGoVersionBytes = 64 << 10
)

// dirAccess is what an archive installation does to a directory; see canWrite.
type dirAccess int

const (
	// accessCreate: directories are created in it and renamed into it, as in the parent of
	// GOROOT, where the new tree is staged and the old one moved aside.
	accessCreate dirAccess = iota + 1
	// accessRemove: it is renamed and deleted with what it holds, as GOROOT and the directories
	// below it are once the new tree works.
	accessRemove
)

// nativeInstaller carries what tests replace: the operating system, the identity and rights
// of the process, and how programs are found and run.
type nativeInstaller struct {
	goos string
	euid func() int
	// elevated reports whether the token of the process is elevated (Windows).
	elevated func() bool
	// canWrite returns nil when the rights of the process allow need in dir, and an error
	// wrapping fs.ErrPermission when they do not. It changes nothing.
	canWrite func(dir string, need dirAccess) error
	// ownerOf and lstat tell who could change a directory; see untrustedDir.
	ownerOf func(info fs.FileInfo) (uid int, known bool)
	lstat   func(name string) (fs.FileInfo, error)
	// maxWalk bounds the entries Preflight looks at below GOROOT.
	maxWalk    int
	executable func() (string, error)
	homeDir    func() (string, error)
	msiexec    func() (string, error)
	// run runs cmd until it ends or ctx is done; see runCommand.
	run         func(ctx context.Context, cmd *exec.Cmd) (int, error)
	holdSignals func() (release func() os.Signal)

	// The private copies of the artifact: the privileged step makes its own in tempBase, and
	// an elevated, silent .msi in a directory of adminTemp, locked with lockFile.
	tempBase     func() string
	adminTemp    func() (string, error)
	openArtifact func(name string) (*os.File, error)
	lockFile     func(name string) (*os.File, error)
	maxBytes     int64

	// The privileged step.
	installArchive func(ctx context.Context, opts ArchiveOptions) (ArchiveResult, error)
	runGoVersion   func(ctx context.Context, dir, goBinary string, stderr io.Writer) (string, error)
}

func newNativeInstaller() *nativeInstaller {
	return &nativeInstaller{
		goos:           runtime.GOOS,
		euid:           os.Geteuid,
		elevated:       tokenElevated,
		canWrite:       canWrite,
		ownerOf:        ownerOf,
		lstat:          os.Lstat,
		maxWalk:        defaultArchiveLimits.entries,
		executable:     os.Executable,
		homeDir:        os.UserHomeDir,
		msiexec:        msiexecPath,
		run:            runCommand,
		holdSignals:    holdSignals,
		tempBase:       os.TempDir,
		adminTemp:      adminTempDir,
		openArtifact:   func(name string) (*os.File, error) { return os.OpenFile(name, openArtifactFlags, 0) },
		lockFile:       lockFile,
		maxBytes:       maxArtifactBytes,
		installArchive: InstallArchive,
		runGoVersion:   runGoVersion,
	}
}

// IsElevated reports whether the process has administrator rights: whether it runs as root on
// Unix, and whether its token is elevated, as User Account Control sees it, on Windows.
func IsElevated() bool { return newNativeInstaller().isElevated() }

func (n *nativeInstaller) isElevated() bool {
	if n.goos == "windows" {
		return n.elevated()
	}
	return n.euid() == 0
}

// runCommand starts cmd and waits until it ends or ctx is done. It returns the exit status, or
// -1 with the error when cmd cannot be started or does not exit normally. When ctx ends first
// it returns ctx's error and leaves the process running: a native installer may still be
// reading its file, and killing it halfway could leave a broken installation. Callers that must
// see the end pass a context that is never done.
func runCommand(ctx context.Context, cmd *exec.Cmd) (int, error) {
	if err := cmd.Start(); err != nil {
		return -1, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0, nil
		case errors.As(err, &exit) && exit.Exited():
			return exit.ExitCode(), nil
		}
		return -1, err
	case <-ctx.Done():
		return -1, ctx.Err()
	}
}

// InstallNative runs the official .pkg (macOS) or .msi (Windows) installer on a verified
// artifact and waits for it.
//
// A .pkg runs through Installer with open -W -b com.apple.installer, which does not report a
// cancellation: opts.InstalledVersion is compared before and after, and an unchanged version
// is NativeCancelled. A silent .pkg runs installer -pkg <file> -target / as root: through sudo
// and the privileged step when opts.Elevation says so, or in this process, which must then be
// root. An .msi runs msiexec /i, synchronously; a silent one needs an elevated process. In an
// elevated process, silent or not, msiexec runs on a private copy in a directory only
// administrators can use, checked against opts.SHA256 and locked against writes until msiexec
// ends.
//
// When ctx ends while a .pkg runs through Installer or an .msi runs, go-up stops waiting and
// returns ctx's error: the installer may still be reading the file, so KeepArtifact is set, or
// for the private copy of an .msi, the warning ArchiveWarnPrivilegedTemp names its directory. A
// silent .pkg is always installed to the end, with SIGINT, SIGTERM and SIGHUP held; the first
// one is returned in NativeResult.Signal.
//
// Errors: *ElevationError (ErrElevationRequired) when the rights are missing; ErrInstallFailed
// with an *InstallerExitError for an installer that failed, and also ErrInstallerBusy for
// msiexec's 1618; ErrChecksumMismatch of internal/download for a private copy that does not
// match; for a silent .pkg through sudo, what the privileged step reports (see RunPrivileged).
func InstallNative(ctx context.Context, opts NativeOptions) (NativeResult, error) {
	return newNativeInstaller().installNative(ctx, opts)
}

func (n *nativeInstaller) installNative(ctx context.Context, opts NativeOptions) (NativeResult, error) {
	var res NativeResult
	if err := n.checkNative(opts); err != nil {
		return res, err
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	if opts.Kind == KindMSI {
		return n.installMSI(ctx, opts, res)
	}
	before, err := opts.InstalledVersion(ctx)
	if err != nil {
		return res, installFailed("read the installed version before running the installer", err)
	}
	res.Notes = opts.Notes(before != "")
	if opts.Silent {
		return n.installPkgSilent(ctx, opts, res)
	}
	return n.installPkgGUI(ctx, opts, before, res)
}

// checkNative rejects options that cannot describe a native installation on this system.
func (n *nativeInstaller) checkNative(opts NativeOptions) error {
	want := map[Kind]string{KindPkg: "darwin", KindMSI: "windows"}[opts.Kind]
	switch {
	case want == "":
		return fmt.Errorf("install: %q is not a native installer", opts.Kind)
	case n.goos != want:
		return fmt.Errorf("install: a %s is installed only on %s, not on %s", opts.Kind, want, n.goos)
	case !isAbs(n.goos, opts.Artifact):
		return fmt.Errorf("install: the installer path %q is not absolute", opts.Artifact)
	case opts.Kind == KindPkg && opts.InstalledVersion == nil:
		return errors.New("install: a .pkg needs InstalledVersion")
	case opts.Kind == KindPkg && !opts.Silent && opts.Version == "":
		return errors.New("install: a .pkg run through Installer needs Version")
	case opts.Kind == KindMSI && !isSHA256Hex(opts.SHA256):
		// Required whether or not a private copy is made, which depends on the process.
		return fmt.Errorf("install: the SHA-256 %q of an .msi is not 64 lowercase hexadecimal digits", opts.SHA256)
	}
	return nil
}

// isAbs reports whether p is absolute on goos, so that the paths of one system can be tested on
// another: it starts with "/", or on Windows with a drive letter and a separator, or with two
// separators, as a UNC path does. A copy of internal/verify's, which keeps its own private.
func isAbs(goos, p string) bool {
	if goos != "windows" {
		return strings.HasPrefix(p, "/")
	}
	if len(p) < 3 {
		return false
	}
	isSep := func(c byte) bool { return c == '/' || c == '\\' }
	letter := p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z'
	return letter && p[1] == ':' && isSep(p[2]) || isSep(p[0]) && isSep(p[1]) && !isSep(p[2])
}

// boundedBuffer keeps the first limit bytes written to it and discards the rest, noting that
// there was more. It never fails a write, so that a child that prints too much is never left
// blocked on a full pipe.
type boundedBuffer struct {
	limit    int
	buf      []byte
	overflow bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	keep := min(len(p), b.limit-len(b.buf))
	b.buf = append(b.buf, p[:keep]...)
	if keep < len(p) {
		b.overflow = true
	}
	return len(p), nil
}
