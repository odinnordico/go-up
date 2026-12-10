// Package install puts Go on disk. The archive installer replaces a standalone GOROOT with the
// contents of a verified .tar.gz or .zip without ever extracting over the old tree: it stages
// the new one next to GOROOT, moves the old one aside, swaps, checks the result and either
// deletes the backup or puts the old tree back. The native installers run the official .pkg
// and .msi. Preflight decides whether root is needed; the archive installation and a silent
// .pkg then run in a privileged step (RunPrivileged) started through sudo.
//
// Callers map the sentinel errors to user-facing codes: ErrUnsafeGOROOT to "unsafe_goroot",
// ErrLeftoverBackup to "leftover_backup", ErrRollbackFailed to "rollback_failed",
// ErrVerificationFailed to "verification_failed", ErrElevationRequired to
// "elevation_required" and ErrInstallFailed to "install_failed"; the privileged step and the
// private copy of a silent .msi can also report internal/download's ErrChecksumMismatch
// ("checksum_mismatch"). A native installer the
// user cancelled is not an error: its status is NativeCancelled ("cancelled").
// An error that wraps ErrInstallFailed may also wrap the operating system's error, for
// example fs.ErrPermission when the parent of GOROOT is not writable. A canceled context is
// reported by wrapping its error, never as ErrInstallFailed. Errors carry no localized text.
package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// ArchiveFormat is how an archive is packed. The caller chooses it; the file name is never
// used to guess.
type ArchiveFormat string

const (
	// ArchiveFormatTarGz is a gzip-compressed tar, the format of the Linux and macOS releases.
	ArchiveFormatTarGz ArchiveFormat = "tar.gz"
	// ArchiveFormatZip is a zip, the format of the Windows releases.
	ArchiveFormatZip ArchiveFormat = "zip"
)

var (
	// ErrUnsafeGOROOT indicates that the target is not absent, an empty directory or a
	// recognized Go root, or that it is a filesystem root, the home directory or a source
	// checkout. The message says why.
	ErrUnsafeGOROOT = errors.New("target is not absent, empty or a Go root")
	// ErrLeftoverBackup indicates that a backup of an interrupted run of this GOROOT exists and
	// GOROOT is missing or empty, so the previous installation is only in the backup. The
	// message names the backup; it is never deleted automatically.
	ErrLeftoverBackup = errors.New("a backup of an interrupted run exists and GOROOT is missing")
	// ErrInstallFailed indicates that the installation could not be carried out: the archive
	// could not be extracted or the trees could not be moved. Nothing was changed, or the
	// previous installation was restored, unless ErrRollbackFailed is also reported.
	ErrInstallFailed = errors.New("installation failed")
	// ErrInvalidArchive indicates that the archive is malformed, would write outside its
	// top-level go directory, holds anything but files and directories, or exceeds the
	// extraction limits. It is always reported together with ErrInstallFailed.
	ErrInvalidArchive = errors.New("archive is malformed, unsafe or too large")
	// ErrVerificationFailed indicates that the installed go could not be run or does not
	// report the target version. The previous installation was restored.
	ErrVerificationFailed = errors.New("installed go does not report the target version")
	// ErrRollbackFailed indicates that the previous installation could not be put back. The
	// backup is kept and its path is in ArchiveResult.BackupPath and in the message.
	ErrRollbackFailed = errors.New("the previous installation could not be restored")
)

// ArchiveWarningCode identifies a condition the caller should show to the user.
type ArchiveWarningCode string

const (
	// ArchiveWarnBackupNotRemoved: the installation succeeded but the backup of the previous
	// one (Detail: its path) could not be deleted.
	ArchiveWarnBackupNotRemoved ArchiveWarningCode = "backup_not_removed"
	// ArchiveWarnStagingNotRemoved: the staging directory (Detail: its path) could not be
	// deleted.
	ArchiveWarnStagingNotRemoved ArchiveWarningCode = "staging_not_removed"
	// ArchiveWarnLeftoverBackup: a backup of an interrupted run (Detail: its path) is next to
	// GOROOT. It may hold the previous installation; it is never deleted automatically.
	ArchiveWarnLeftoverBackup ArchiveWarningCode = "leftover_backup_found"
	// ArchiveWarnLeftoverStaging: a staging directory of an interrupted run (Detail: its
	// path) is next to GOROOT and can be deleted.
	ArchiveWarnLeftoverStaging ArchiveWarningCode = "leftover_staging_found"
)

// ArchiveWarning is a condition that did not stop the installation.
type ArchiveWarning struct {
	Code   ArchiveWarningCode
	Detail string
}

// ArchiveOptions describes one archive installation.
type ArchiveOptions struct {
	// Artifact is the path of the verified archive.
	Artifact string
	// Format says how Artifact is packed.
	Format ArchiveFormat
	// GOROOT is the directory to install into. It must be absent, an empty directory or a
	// recognized Go root; symbolic links are resolved first.
	GOROOT string
	// Home is the home directory of the user the installation is for, when it can differ from
	// that of the process: a privileged process started with sudo may have another HOME. It is
	// refused as a target like the home directory of the process. Optional.
	Home string
	// Version is the version the installed go must report, such as "go1.27.5".
	Version string
	// RunGoVersion runs the go binary at goBinary and returns the version it reports, such as
	// "go1.27.5". It is required. It must run go with GOTOOLCHAIN=local so that a go.mod
	// cannot switch toolchains. The caller's own SIGINT, SIGTERM and SIGHUP are held while it
	// runs, but a terminal sends Ctrl+C to every process of the foreground group, so the child
	// should be started in a process group of its own: otherwise it is interrupted, the check
	// fails and the installation is rolled back, with Signal set in the result. Signal may
	// accompany a verification failure for that reason.
	RunGoVersion func(ctx context.Context, goBinary string) (string, error)
}

// ArchiveResult describes what an installation did, also when it failed.
type ArchiveResult struct {
	// GOROOT is the directory that was installed into, with symbolic links resolved. It is
	// empty when the target was rejected before it could be resolved.
	GOROOT string
	// BackupPath is where the previous installation was kept, when it was: because it could
	// not be deleted (see ArchiveWarnBackupNotRemoved) or could not be restored
	// (ErrRollbackFailed). It is empty otherwise.
	BackupPath string
	// Warnings lists what the caller should tell the user.
	Warnings []ArchiveWarning
	// Signal is the first SIGINT, SIGTERM or SIGHUP that arrived while the trees were being
	// swapped, checked and the backup deleted. Those signals are held until that is complete,
	// so the outcome is still reported; the caller should then stop as interrupted. It can
	// accompany a verification failure that the signal caused (see RunGoVersion).
	Signal os.Signal
}

const (
	stagingPrefix = ".go-up-staging-"
	backupPrefix  = ".go-up-backup-"

	// topDir is the directory every official archive holds everything in.
	topDir = "go"

	// defaultVerifyTimeout bounds how long the installed go may take to report its version.
	defaultVerifyTimeout = time.Minute
)

// archiveInstaller carries what tests replace: the operating system the paths follow, the
// extraction limits and the operations that would otherwise touch the real system.
type archiveInstaller struct {
	goos          string
	limits        archiveLimits
	verifyTimeout time.Duration

	homeDir func() (string, error)
	// euid returns the effective user ID, -1 where there is none.
	euid func() int
	// ownerOf returns the user that owns what info describes, and whether it can be told.
	ownerOf func(info fs.FileInfo) (uid int, known bool)
	// lstat describes a directory above the target, for the trust of a run as root.
	lstat     func(name string) (fs.FileInfo, error)
	rename    func(oldpath, newpath string) error
	removeAll func(path string) error
	// syncDisks asks the system to write what it holds in memory to disk.
	syncDisks func()
	// attempts is how many times a rename or a removal is tried, pausing backoff, then twice
	// that and so on, between the tries by calling sleep.
	attempts    int
	backoff     time.Duration
	sleep       func(time.Duration)
	holdSignals func() (release func() os.Signal)
	// afterEntry, when not nil, is called with the name of every entry once it is extracted.
	afterEntry func(name string)
}

func newArchiveInstaller() *archiveInstaller {
	return &archiveInstaller{
		goos:          runtime.GOOS,
		limits:        defaultArchiveLimits,
		verifyTimeout: defaultVerifyTimeout,
		homeDir:       os.UserHomeDir,
		euid:          os.Geteuid,
		ownerOf:       ownerOf,
		lstat:         os.Lstat,
		rename:        os.Rename,
		removeAll:     os.RemoveAll,
		syncDisks:     syncDisks,
		attempts:      defaultAttempts(runtime.GOOS),
		backoff:       100 * time.Millisecond,
		sleep:         time.Sleep,
		holdSignals:   holdSignals,
	}
}

// defaultAttempts is how many times a rename or a removal is tried: five on Windows, where
// other programs hold files for a moment, and one elsewhere, where a failure is not transient.
func defaultAttempts(goos string) int {
	if goos == "windows" {
		return 5
	}
	return 1
}

// goBinary returns the path of the go binary of the tree at dir.
func (i *archiveInstaller) goBinary(dir string) string {
	if i.goos == "windows" {
		return filepath.Join(dir, "bin", "go.exe")
	}
	return filepath.Join(dir, "bin", "go")
}

// unsafeGOROOT builds the error for a target that must not be replaced.
func unsafeGOROOT(path, format string, args ...any) error {
	return fmt.Errorf("%w: %s: %s", ErrUnsafeGOROOT, path, fmt.Sprintf(format, args...))
}

// installFailed builds the error for a step that could not be carried out; cause is wrapped
// so that errors.Is still sees the operating system's error.
func installFailed(step string, cause error) error {
	return fmt.Errorf("%w: %s: %w", ErrInstallFailed, step, cause)
}

// invalidArchive builds the error for an archive that must not be extracted.
func invalidArchive(format string, args ...any) error {
	return fmt.Errorf("%w: %w: %s", ErrInstallFailed, ErrInvalidArchive, fmt.Sprintf(format, args...))
}

func (o ArchiveOptions) validate() error {
	switch {
	case o.Artifact == "":
		return errors.New("install: no archive given")
	case o.Format != ArchiveFormatTarGz && o.Format != ArchiveFormatZip:
		return fmt.Errorf("install: unknown archive format %q", o.Format)
	case o.GOROOT == "":
		return fmt.Errorf("%w: the target path is empty", ErrUnsafeGOROOT)
	case strings.TrimSpace(o.Version) == "":
		return errors.New("install: no target version given")
	case o.RunGoVersion == nil:
		return errors.New("install: RunGoVersion is required")
	}
	return nil
}

// InstallArchive installs the archive described by opts. It returns a result even when it
// fails, since the backup, the warnings and the signal are needed to report a failure.
//
// The steps are: check the target (GuardGOROOT), refuse to go on when an interrupted run left
// the only copy of the previous installation in a backup, extract into a staging directory
// next to GOROOT, check that the staged tree is a Go root, then, with SIGINT and SIGTERM held,
// move GOROOT aside, move the staged tree in and run the installed go. A tree that does not
// report the target version is removed and the previous one restored; otherwise the backup is
// deleted. A canceled context stops the work before the swap starts, and is ignored once it
// has.
//
// The parent of GOROOT must be writable, because the staging directory and the backup live
// there; if it is not, the error wraps fs.ErrPermission and nothing has changed. Run as root,
// the parent must also be one that others cannot write to (see GuardGOROOT). Before the
// backup is deleted the file systems are flushed once. On Windows the renames and removals are
// tried again a few times, since other programs hold files for a moment.
func InstallArchive(ctx context.Context, opts ArchiveOptions) (ArchiveResult, error) {
	return newArchiveInstaller().install(ctx, opts)
}

func (i *archiveInstaller) install(ctx context.Context, opts ArchiveOptions) (res ArchiveResult, err error) {
	if err := opts.validate(); err != nil {
		return res, err
	}
	if err := ctx.Err(); err != nil {
		return res, fmt.Errorf("install: %w", err)
	}

	goroot, state, err := i.guard(opts.GOROOT, opts.Home)
	if err != nil {
		return res, err
	}
	res.GOROOT = goroot
	parent := filepath.Dir(goroot)

	left, err := scanLeftovers(goroot)
	if err != nil {
		return res, err
	}
	if state != GOROOTRecognized && len(left.Backups) > 0 {
		return res, left.backupError()
	}
	res.Warnings = left.warnings()

	staging, err := os.MkdirTemp(parent, stagingPrefix+leftoverTag(goroot)+"*")
	if err != nil {
		return res, installFailed("create a staging directory in "+parent, err)
	}
	defer func() {
		if err := i.removeAll(staging); err != nil {
			res.Warnings = append(res.Warnings, ArchiveWarning{Code: ArchiveWarnStagingNotRemoved, Detail: staging})
		}
	}()

	if err := i.extract(ctx, staging, opts); err != nil {
		return res, err
	}
	staged := filepath.Join(staging, topDir)
	if err := i.isGoRoot(staged); err != nil {
		return res, invalidArchive("the archive does not hold a Go distribution: %v", err)
	}

	// From here the trees are swapped, which must not be cut short: a signal waits until the
	// outcome is known, and the context no longer cancels the work.
	release := i.holdSignals()
	defer func() { res.Signal = release() }()
	// The context may have been canceled while the signals were being taken over.
	if err := ctx.Err(); err != nil {
		return res, fmt.Errorf("install: %w", err)
	}
	err = i.swap(context.WithoutCancel(ctx), &res, goroot, staged, state, opts)
	return res, err
}
