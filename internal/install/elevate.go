package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

// Elevation is how the install step obtains the rights it needs.
type Elevation int

const (
	// ElevationNone runs the install step in this process.
	ElevationNone Elevation = iota
	// ElevationSudo runs it through sudo, which can ask for a password on the terminal.
	ElevationSudo
	// ElevationSudoNonInteractive runs it through sudo -n, which fails instead of asking for a
	// password, because there is no terminal to ask on.
	ElevationSudoNonInteractive
)

// ElevationReason says why administrator rights are needed.
type ElevationReason string

const (
	// ElevationGOROOTNotWritable: the archive installation changes a directory
	// (ElevationError.Path) that the user cannot change.
	ElevationGOROOTNotWritable ElevationReason = "goroot_not_writable"
	// ElevationSilentPkg: a silent .pkg installation runs installer, which needs root.
	ElevationSilentPkg ElevationReason = "silent_pkg"
	// ElevationSilentMSI: a silent .msi installation needs an elevated process, since there is
	// no user interface to ask for consent.
	ElevationSilentMSI ElevationReason = "silent_msi"
	// ElevationSudoFailed: sudo did not run the install step, because it is missing, a password
	// was needed and there was no terminal, the password was wrong or the user may not use it.
	// sudo says which on stderr.
	ElevationSudoFailed ElevationReason = "sudo_failed"
)

// ElevationError reports that administrator rights are needed and not available. It wraps
// ErrElevationRequired and, when there is one, the cause.
type ElevationError struct {
	Reason ElevationReason
	// Path is the directory that cannot be changed, for ElevationGOROOTNotWritable.
	Path string
	// Err is the cause, when there is one: the system's error for Path, or why sudo failed.
	Err error
}

func (e *ElevationError) Error() string {
	msg := ErrElevationRequired.Error() + ": " + string(e.Reason)
	if e.Path != "" {
		msg += ": " + e.Path
	}
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	return msg
}

func (e *ElevationError) Unwrap() []error {
	if e.Err == nil {
		return []error{ErrElevationRequired}
	}
	return []error{ErrElevationRequired, e.Err}
}

// PreflightOptions describes an installation before anything is downloaded.
type PreflightOptions struct {
	// Kind is how the artifact will be installed.
	Kind Kind
	// Silent runs a native installer without its user interface.
	Silent bool
	// GOROOT is the target of an archive installation.
	GOROOT string
	// NoElevate forbids sudo (--no-elevate).
	NoElevate bool
	// Terminal says whether sudo can ask for a password, that is, whether go-up runs on a
	// terminal.
	Terminal bool
}

// Preflight decides, before anything is downloaded, whether the install step needs
// administrator rights and how it obtains them.
//
// On Linux and macOS, root is needed for an archive installation when the rights of the user
// do not allow creating directories in the parent of the resolved GOROOT, or changing GOROOT
// or a directory below it (the old tree is deleted once the new one works), and for a silent
// .pkg. Nothing is written to find out, and the directories of the tree are walked without
// following links, up to as many entries as an installation may hold. A process that is root
// already needs nothing more. Otherwise the install step runs through sudo, or sudo -n without a terminal; with
// NoElevate the result is an *ElevationError instead. Before that, the parent of GOROOT and
// every directory above it must pass the rule the install step applies as root (see
// GuardGOROOT): when one does not, the result is ErrUnsafeGOROOT, rather than a password asked
// for an installation that root refuses.
//
// On Windows, go-up never elevates itself: an archive target that cannot be changed, and a
// silent .msi in a process that is not elevated, are an *ElevationError. The interactive .msi
// asks for consent itself.
//
// Problems other than missing rights, such as a missing parent directory, a read-only file
// system or an immutable directory (EPERM, which root cannot change either), are not reported
// here: the installation reports them.
func Preflight(opts PreflightOptions) (Elevation, error) {
	return newNativeInstaller().preflight(opts)
}

func (n *nativeInstaller) preflight(opts PreflightOptions) (Elevation, error) {
	switch {
	case opts.Kind == KindPkg && n.goos != "darwin", opts.Kind == KindMSI && n.goos != "windows":
		return ElevationNone, fmt.Errorf("install: a %s is installed only on %s, not on %s", opts.Kind, map[Kind]string{KindPkg: "macOS", KindMSI: "Windows"}[opts.Kind], n.goos)
	case opts.Kind != KindArchive && opts.Kind != KindPkg && opts.Kind != KindMSI:
		return ElevationNone, fmt.Errorf("install: unknown installation kind %q", opts.Kind)
	case opts.Kind == KindMSI:
		if opts.Silent && !n.elevated() {
			return ElevationNone, &ElevationError{Reason: ElevationSilentMSI}
		}
		return ElevationNone, nil
	case n.goos != "windows" && n.euid() == 0:
		return ElevationNone, nil
	}

	var need *ElevationError
	switch {
	case opts.Kind == KindPkg && opts.Silent:
		need = &ElevationError{Reason: ElevationSilentPkg}
	case opts.Kind == KindArchive:
		var err error
		if need, err = n.archiveNeedsRoot(opts.GOROOT); err != nil {
			return ElevationNone, err
		}
	}
	switch {
	case need == nil:
		return ElevationNone, nil
	case n.goos == "windows", opts.NoElevate:
		return ElevationNone, need
	case opts.Terminal:
		return ElevationSudo, nil
	}
	return ElevationSudoNonInteractive, nil
}

// archiveNeedsRoot says why an archive installation into goroot needs root, or returns nil when
// it does not. When it does, the parent of the resolved GOROOT must pass the trust rule of a run
// as root, or the result is ErrUnsafeGOROOT.
func (n *nativeInstaller) archiveNeedsRoot(goroot string) (*ElevationError, error) {
	if goroot == "" {
		return nil, nil
	}
	abs, err := filepath.Abs(goroot)
	if err != nil {
		return nil, nil
	}
	resolved, exists, err := resolveGOROOT(abs)
	if err != nil {
		if needsRoot(err) {
			return &ElevationError{Reason: ElevationGOROOTNotWritable, Path: abs, Err: err}, nil
		}
		return nil, nil
	}
	dir, err := n.unwritableDir(resolved, exists)
	if dir == "" {
		return nil, nil
	}
	if err := checkRootTrust(resolved, n.lstat, n.ownerOf); errors.Is(err, ErrUnsafeGOROOT) {
		return nil, err
	}
	return &ElevationError{Reason: ElevationGOROOTNotWritable, Path: dir, Err: err}, nil
}

// unwritableDir returns the first directory that an archive installation into resolved changes
// and that the rights of the process do not allow changing, with the system's error: the parent,
// where the new tree is staged and the old one moved aside, then GOROOT and every directory below
// it, which are deleted once the new tree works. Links are not followed, and at most n.maxWalk
// entries are looked at. It returns "" when there is none, and also for problems that sudo does
// not solve, which the installation reports.
func (n *nativeInstaller) unwritableDir(resolved string, exists bool) (string, error) {
	parent := filepath.Dir(resolved)
	if err := n.canWrite(parent, accessCreate); needsRoot(err) {
		return parent, err
	}
	if info, err := os.Lstat(resolved); !exists || err != nil || !info.IsDir() {
		return "", nil
	}
	var dir string
	var dirErr error
	seen := 0
	// The callback never returns an error, so neither does WalkDir.
	_ = filepath.WalkDir(resolved, func(path string, d fs.DirEntry, err error) error {
		if seen++; seen > n.maxWalk {
			return filepath.SkipAll
		}
		if err == nil && d.IsDir() {
			if d.Type() != fs.ModeDir {
				// Not a plain directory, though listed as one: a link where the system does not
				// tell links apart when listing (Wine), or another reparse point. Not followed.
				return filepath.SkipDir
			}
			err = n.canWrite(path, accessRemove)
		}
		if needsRoot(err) {
			// A directory that cannot be read cannot be emptied either.
			dir, dirErr = path, err
			return filepath.SkipAll
		}
		return nil
	})
	return dir, dirErr
}

// needsRoot reports whether err is a lack of rights that root has: EACCES, and on Windows
// ERROR_ACCESS_DENIED, but not EPERM, which is an immutable file (or one that System
// Integrity Protection keeps) that root cannot change either.
func needsRoot(err error) bool {
	return errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EPERM)
}

// ElevateOptions says how the install step runs through sudo.
type ElevateOptions struct {
	// Elevation is ElevationSudo or ElevationSudoNonInteractive, as Preflight decided.
	Elevation Elevation
	// SHA256 is the published digest of the artifact, as 64 lowercase hexadecimal digits. The
	// privileged step checks its own copy against it, since the original can be changed by the
	// user who downloaded it.
	SHA256 string
}

// InstallArchiveElevated runs InstallArchive as root through sudo and the hidden
// PrivilegedCommand (see RunPrivileged), and returns what it reported. The privileged step
// copies the artifact, checks the copy against el.SHA256, applies the GOROOT guard again,
// with the parent trust of a run as root, and installs; opts.RunGoVersion is not used, since
// the privileged step runs go itself. opts.Home defaults to the home directory of this
// process, the user's, which sudo may not pass on.
//
// sudo and the privileged step write to stderr. ctx does not stop them: the privileged step
// gets the signals of the terminal itself and reports how it ended, and go-up waits for that
// report. The errors are those of InstallArchive, plus ErrChecksumMismatch of
// internal/download for a copy that does not match, and an *ElevationError when sudo did not
// run the step.
func InstallArchiveElevated(ctx context.Context, opts ArchiveOptions, el ElevateOptions) (ArchiveResult, error) {
	return newNativeInstaller().installArchiveElevated(ctx, opts, el)
}

func (n *nativeInstaller) installArchiveElevated(ctx context.Context, opts ArchiveOptions, el ElevateOptions) (ArchiveResult, error) {
	if opts.GOROOT == "" {
		return ArchiveResult{}, fmt.Errorf("%w: the path is empty", ErrUnsafeGOROOT)
	}
	req := privilegedRequest{
		Kind:     KindArchive,
		Artifact: opts.Artifact,
		SHA256:   el.SHA256,
		Format:   opts.Format,
		GOROOT:   opts.GOROOT,
		Version:  opts.Version,
		Home:     opts.Home,
	}
	if req.Home == "" {
		req.Home, _ = n.homeDir() // optional: the guard then knows only root's home
	}
	for _, p := range []*string{&req.Artifact, &req.GOROOT, &req.Home} {
		if *p == "" {
			continue
		}
		abs, err := filepath.Abs(*p)
		if err != nil {
			return ArchiveResult{}, installFailed("locate "+*p, err)
		}
		*p = abs
	}
	return n.elevate(ctx, el.Elevation, req)
}

// elevate runs the privileged step for req through sudo and returns what it reported. It waits
// for sudo to end whatever ctx does: the privileged step sees the signals of the terminal
// itself, and only its report says what state the installation is in.
func (n *nativeInstaller) elevate(ctx context.Context, el Elevation, req privilegedRequest) (ArchiveResult, error) {
	if el != ElevationSudo && el != ElevationSudoNonInteractive {
		return ArchiveResult{}, fmt.Errorf("install: elevation %d does not run sudo", el)
	}
	if err := req.validate(); err != nil {
		return ArchiveResult{}, fmt.Errorf("install: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ArchiveResult{}, err
	}
	self, err := n.executable()
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		return ArchiveResult{}, installFailed("locate the go-up executable", err)
	}
	args := sudoArgs(self, el, req)
	cmd := exec.Command(args[0], args[1:]...)
	out := &boundedBuffer{limit: maxReportBytes}
	cmd.Stdout, cmd.Stderr = out, os.Stderr
	cmd.WaitDelay = time.Second
	code, err := n.run(context.WithoutCancel(ctx), cmd)
	if len(out.buf) > 0 || out.overflow {
		if out.overflow {
			return ArchiveResult{}, installFailed("read the result of the privileged step", fmt.Errorf("it is larger than %d bytes", maxReportBytes))
		}
		return decodeReport(out.buf)
	}
	var notStarted *exec.Error
	switch {
	case ctx.Err() != nil:
		// Ctrl+C reached sudo too, at its password prompt or before the step began.
		return ArchiveResult{}, ctx.Err()
	case errors.As(err, &notStarted):
		return ArchiveResult{}, &ElevationError{Reason: ElevationSudoFailed, Err: err}
	case err != nil:
		return ArchiveResult{}, installFailed("run sudo", err)
	case code == sudoFailure:
		return ArchiveResult{}, &ElevationError{Reason: ElevationSudoFailed, Err: &InstallerExitError{Program: "sudo", Code: code}}
	case code == PrivilegedNoResultStatus:
		return ArchiveResult{}, installFailed("run the privileged step", errors.New("it could not write its result"))
	}
	return ArchiveResult{}, installFailed("run the privileged step", fmt.Errorf("it exited with status %d and no result", code))
}

// sudoFailure is the exit status of sudo when it does not run the command, among other
// failures of its own. The privileged step never exits with it; see PrivilegedNoResultStatus.
const sudoFailure = 1

// sudoArgs is the command that runs the privileged step for req through sudo. self is the
// absolute path of go-up with its links resolved. "--" ends the options of sudo, and every
// value of req is one argument, so nothing is parsed by a shell.
func sudoArgs(self string, el Elevation, req privilegedRequest) []string {
	args := []string{"sudo"}
	if el == ElevationSudoNonInteractive {
		args = append(args, "-n")
	}
	args = append(args, "--", self, PrivilegedCommand)
	return append(args, req.args()...)
}
