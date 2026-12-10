package install

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
)

// openPath and installerPath are where macOS keeps the programs that run a .pkg, and
// installerBundleID names Installer, which open must use whatever the user chose to open
// packages with.
const (
	openPath          = "/usr/bin/open"
	installerPath     = "/usr/sbin/installer"
	installerBundleID = "com.apple.installer"
)

// installPkgGUI runs the .pkg through Installer and tells a cancellation from the installed
// version, before (given) and after.
func (n *nativeInstaller) installPkgGUI(ctx context.Context, opts NativeOptions, before string, res NativeResult) (NativeResult, error) {
	args := pkgOpenArgs(opts.Artifact)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	// The terminal's Ctrl+C reaches go-up's process group, not open: go-up stops waiting, and
	// open does not end as if it had failed.
	cmd.SysProcAttr = ownProcessGroup()
	code, err := n.run(ctx, cmd)
	switch {
	case ctx.Err() != nil:
		// However open ended, Installer may still be reading the package.
		res.KeepArtifact = true
		return res, ctx.Err()
	case err != nil:
		return res, installFailed("run open", err)
	case code != 0:
		return res, exitFailed("open", code)
	}
	after, err := opts.InstalledVersion(context.WithoutCancel(ctx))
	if err != nil {
		return res, installFailed("read the installed version after Installer quit", err)
	}
	switch {
	case after == "" && before != "":
		// The package deletes the old tree first; a failure after that leaves nothing.
		return res, installFailed("check the installation", errors.New("go is no longer installed after Installer quit"))
	case after != before:
		// Also when the version is neither the old one nor the target, which the verification
		// that follows reports.
		res.Status = NativeInstalled
	case after == opts.Version:
		// A reinstall, or a cancelled one: open does not say which.
		res.Status = NativeInstalled
		if !slices.Contains(res.Notes, NotePkgCancelUndetectable) {
			res.Notes = append(res.Notes, NotePkgCancelUndetectable)
		}
	default:
		// Unchanged, or still absent after a fresh install.
		res.Status = NativeCancelled
	}
	return res, nil
}

// installPkgSilent installs the .pkg with installer, as root: through the privileged step when
// this process is not root.
func (n *nativeInstaller) installPkgSilent(ctx context.Context, opts NativeOptions, res NativeResult) (NativeResult, error) {
	if opts.Elevation == ElevationNone {
		if n.euid() != 0 {
			return res, &ElevationError{Reason: ElevationSilentPkg}
		}
		sig, err := n.installPkg(ctx, opts.Artifact, os.Stderr)
		res.Signal = sig
		if err == nil {
			res.Status = NativeInstalled
		}
		return res, err
	}
	out, err := n.elevate(ctx, opts.Elevation, privilegedRequest{
		Kind:     KindPkg,
		Artifact: filepath.Clean(opts.Artifact),
		SHA256:   opts.SHA256,
	})
	res.Signal, res.Warnings = out.Signal, out.Warnings
	if err == nil {
		res.Status = NativeInstalled
	}
	return res, err
}

// installPkg runs installer -pkg pkg -target / to its end. The signals that would stop it are
// held meanwhile, and installer runs in a process group of its own so that Ctrl+C on the
// terminal does not reach it: the official package deletes /usr/local/go first, so stopping it
// halfway would leave no Go at all.
func (n *nativeInstaller) installPkg(ctx context.Context, pkg string, stderr io.Writer) (os.Signal, error) {
	release := n.holdSignals()
	if err := ctx.Err(); err != nil {
		release()
		return nil, err
	}
	args := pkgInstallerArgs(pkg)
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdout, cmd.Stderr = stderr, stderr // stdout of the privileged step is its result
	cmd.SysProcAttr = ownProcessGroup()
	code, err := n.run(context.WithoutCancel(ctx), cmd)
	sig := release()
	switch {
	case err != nil:
		return sig, installFailed("run installer", err)
	case code != 0:
		return sig, exitFailed("installer", code)
	}
	return sig, nil
}

// pkgOpenArgs is the command that opens pkg in Installer, by its bundle identifier, and waits
// until Installer quits.
func pkgOpenArgs(pkg string) []string {
	return []string{openPath, "-W", "-b", installerBundleID, pkg}
}

// pkgInstallerArgs is the command that installs pkg without a user interface.
func pkgInstallerArgs(pkg string) []string {
	return []string{installerPath, "-pkg", pkg, "-target", "/"}
}
