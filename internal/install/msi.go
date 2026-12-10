package install

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Exit statuses of msiexec.
const (
	msiSuccess        = 0
	msiUserExit       = 1602 // ERROR_INSTALL_USEREXIT: the user cancelled.
	msiAlreadyRunning = 1618 // ERROR_INSTALL_ALREADY_RUNNING: another installation is in progress.
	msiOpenFailed     = 1619 // ERROR_INSTALL_PACKAGE_OPEN_FAILED: the package could not be opened.
	msiRebootInitiate = 1641 // ERROR_SUCCESS_REBOOT_INITIATED: success, and a restart was started.
	msiRebootRequired = 3010 // ERROR_SUCCESS_REBOOT_REQUIRED: success, and a restart is needed.
)

// installMSI runs msiexec on the .msi and maps its exit status. In an elevated process, which a
// silent installation needs, msiexec runs on a private copy (see installMSIPrivate).
func (n *nativeInstaller) installMSI(ctx context.Context, opts NativeOptions, res NativeResult) (NativeResult, error) {
	elevated := n.elevated()
	if opts.Silent && !elevated {
		return res, &ElevationError{Reason: ElevationSilentMSI}
	}
	msiexec, err := n.msiexec()
	if err != nil {
		return res, installFailed("locate msiexec", err)
	}
	if elevated {
		return n.installMSIPrivate(ctx, msiexec, opts)
	}
	// An interactive installation does not need go-up elevated: msiexec asks for consent,
	// showing the publisher of the signed package, and elevates itself. Without elevation no
	// directory that only administrators can use can be made, so it runs on the artifact as it is.
	code, err := n.runMSI(ctx, msiexec, opts.Artifact, opts)
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		res.KeepArtifact = true
		return res, err
	}
	return msiResult(res, code, err)
}

// installMSIPrivate runs msiexec, elevated, silent or not, on a copy of the artifact in a
// directory that only administrators can use: the artifact is in the user's temporary
// directory, where processes of the user that are not elevated could replace it after it was
// verified, and msiexec then runs it with administrator rights without asking. The copy is
// checked against opts.SHA256 and held open, readable by others but not writable or removable,
// until msiexec ends. Should msiexec fail to open the package while it is held (1619), it runs
// once more without the hold; the directory is still private. The directory is removed at the
// end, unless msiexec may still be reading the copy, because ctx ended: then, as when the
// removal fails, ArchiveWarnPrivilegedTemp names it, and KeepArtifact is not set, since nothing
// reads the artifact.
func (n *nativeInstaller) installMSIPrivate(ctx context.Context, msiexec string, opts NativeOptions) (res NativeResult, err error) {
	dir, err := n.adminTemp()
	if err != nil {
		return res, installFailed("create a private directory for the installer", err)
	}
	inUse := false
	defer func() {
		if inUse || os.RemoveAll(dir) != nil {
			res.Warnings = append(res.Warnings, ArchiveWarning{Code: ArchiveWarnPrivilegedTemp, Detail: dir})
		}
	}()
	artifact, err := n.copyArtifact(ctx, opts.Artifact, filepath.Join(dir, "go.msi"), opts.SHA256)
	if err != nil {
		return res, err
	}
	lock, err := n.lockFile(artifact)
	if err != nil {
		return res, installFailed("lock "+artifact, err)
	}
	// Deferred after the removal, so it runs first: Windows removes no file that is open. A
	// second Close only reports that the file is closed already.
	defer func() { _ = lock.Close() }()
	code, err := n.runMSI(ctx, msiexec, artifact, opts)
	if err == nil && code == msiOpenFailed {
		_ = lock.Close()
		code, err = n.runMSI(ctx, msiexec, artifact, opts)
	}
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		inUse = true
		return res, err
	}
	return msiResult(res, code, err)
}

// runMSI runs msiexec on the package at path, with its output on stderr; see runCommand.
func (n *nativeInstaller) runMSI(ctx context.Context, msiexec, path string, opts NativeOptions) (int, error) {
	line, err := msiCommandLine(msiexec, path, opts.Silent, opts.Reinstall)
	if err != nil {
		return -1, err
	}
	cmd := msiCommand(msiexec, line)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	return n.run(ctx, cmd)
}

// msiResult maps the outcome of msiexec, which ran to its end, into res.
func msiResult(res NativeResult, code int, err error) (NativeResult, error) {
	if err != nil {
		return res, installFailed("run msiexec", err)
	}
	switch code {
	case msiSuccess:
		res.Status = NativeInstalled
	case msiRebootRequired, msiRebootInitiate:
		res.Status, res.RebootRequired = NativeInstalled, true
	case msiUserExit:
		res.Status = NativeCancelled
	case msiAlreadyRunning:
		return res, fmt.Errorf("%w: %w: %w", ErrInstallFailed, ErrInstallerBusy, &InstallerExitError{Program: "msiexec", Code: code})
	default:
		return res, exitFailed("msiexec", code)
	}
	return res, nil
}

// msiCommandLine is the command line that runs msiexec on the .msi at path. msiexec parses its
// command line itself, not with the rules Go quotes arguments for, so the line is built here,
// exactly as tested, and given to Windows verbatim (see msiCommand). Every path is quoted as
// is, so that spaces do not split it; one that holds a double quote, which no Windows path can,
// or a control character cannot be quoted and is refused. A reinstall replaces every file
// (REINSTALLMODE=amus: a), also one that was changed, which "o" (only older files) would keep.
func msiCommandLine(msiexec, path string, silent, reinstall bool) (string, error) {
	for _, p := range []string{msiexec, path} {
		if strings.ContainsFunc(p, func(r rune) bool { return r == '"' || r < 0x20 || r == 0x7f }) {
			return "", fmt.Errorf("the path %q cannot be passed to msiexec", p)
		}
	}
	line := `"` + msiexec + `" /i "` + path + `"`
	if silent {
		line += " /qn /norestart"
	}
	if reinstall {
		line += " REINSTALL=ALL REINSTALLMODE=amus"
	}
	return line, nil
}
