// Package detect inspects the local Go installation and reports how it was
// installed. Every probe is read-only: nothing is written to disk or changed on
// the system.
//
// Detection never guesses a GOROOT. The layout of the go binary is trusted only
// when it leads to a tree with a VERSION file; otherwise go is asked. When
// neither gives an answer, Result.GOROOT is empty and the result, even with
// Mode set to ModeArchive, must not be used as an install target.
package detect

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/odinnordico/go-up/internal/gotool"
)

// Mode is how the active Go installation was put in place.
type Mode string

const (
	// ModeNotInstalled means no Go installation was found.
	ModeNotInstalled Mode = "not_installed"
	// ModeArchive is a standalone GOROOT, such as an extracted .tar.gz or .zip.
	ModeArchive Mode = "archive"
	// ModeInstaller is the official macOS .pkg or Windows .msi.
	ModeInstaller Mode = "installer"
	// ModeManaged is owned by a package or version manager.
	ModeManaged Mode = "managed"
)

// WarningCode identifies a condition the caller should show to the user.
type WarningCode string

const (
	// WarnGOROOTEnvConflict: the GOROOT environment variable (Detail) names a
	// different tree than the detected GOROOT.
	WarnGOROOTEnvConflict WarningCode = "goroot_env_conflict"
	// WarnGOROOTUnresolved: GOROOT could not be determined (Detail: why).
	WarnGOROOTUnresolved WarningCode = "goroot_unresolved"
	// WarnVersionUnreadable: the installed version could not be read (Detail: why).
	WarnVersionUnreadable WarningCode = "version_unreadable"
	// WarnNoVersionFile: go reports a GOROOT that has no VERSION file, so it may
	// not be a Go root at all; the GOROOT guard has the last word.
	WarnNoVersionFile WarningCode = "goroot_no_version_file"
	// WarnInstallerQueryFailed: the Windows Installer query failed (Detail: why),
	// so an MSI install may have been classified as an archive.
	WarnInstallerQueryFailed WarningCode = "installer_query_failed"
	// WarnOwnershipQueryFailed: a package-ownership query failed or timed out
	// (Detail: the command and why). The installation may belong to a package
	// manager even though none was found, so callers must not overwrite it
	// without confirming.
	WarnOwnershipQueryFailed WarningCode = "ownership_query_failed"
	// WarnInstallerLocationMissing: an official Go MSI product is installed but
	// records no install location, so it could not be matched to GOROOT and the
	// installation may be an MSI classified as an archive.
	WarnInstallerLocationMissing WarningCode = "installer_location_missing"
)

// Warning is a non-fatal observation made during detection.
type Warning struct {
	Code   WarningCode
	Detail string
}

// Result describes the local Go installation.
type Result struct {
	// Installed reports whether a Go installation was found, either through
	// PATH or at the platform's default location.
	Installed bool
	// GoBinary is the first go on PATH, or the binary in the default location
	// when PATH has none. It is empty when only a GOROOT was found.
	GoBinary string
	// ResolvedBinary is GoBinary with symlinks resolved.
	ResolvedBinary string
	// GOROOT is the root of the installation. It is empty when it could not be
	// established reliably, and then a result in ModeArchive must not be used as
	// an install target.
	GOROOT string
	// Version is the first line of GOROOT/VERSION, or the output of go version:
	// "go1.27.5", or a description such as "devel go1.28-abc1234 ...". Empty when
	// unreadable. Normalizing it is the caller's job.
	Version string
	// Mode is how the installation was put in place.
	Mode Mode
	// ManagerName names the package or version manager when Mode is ModeManaged.
	ManagerName string
	// DefaultGOROOT and DefaultMode are where and how a fresh install goes on
	// this platform: archive in /usr/local/go on Linux, the official installer
	// on macOS and Windows.
	DefaultGOROOT string
	DefaultMode   Mode
	// Warnings lists non-fatal observations, in the order they were made.
	Warnings []Warning

	suggest string
}

// SuggestedUpgradeCmd returns the command the owning manager uses to move to
// target, a version such as "go1.27.5". It returns "" when no manager owns the
// installation or the manager has no single command (nix). Without a target,
// the "<version>" placeholder is kept: a command without it, such as a package
// manager's, moves to the latest version the manager offers, not to target.
func (r Result) SuggestedUpgradeCmd(target string) string {
	return Manager{Name: r.ManagerName, suggest: r.suggest}.SuggestedUpgradeCmd(target)
}

func (r *Result) warn(code WarningCode, detail string) {
	r.warnAll(Warning{Code: code, Detail: detail})
}

// warnAll records warnings, skipping those already recorded.
func (r *Result) warnAll(ws ...Warning) {
	for _, w := range ws {
		if !slices.Contains(r.Warnings, w) {
			r.Warnings = append(r.Warnings, w)
		}
	}
}

// commandTimeout bounds every external command, since a broken shim can hang.
const commandTimeout = 15 * time.Second

// macOSPkgGOROOT is where the official macOS package installs Go.
const macOSPkgGOROOT = "/usr/local/go"

// Official Go MSI upgrade codes for amd64 and arm64, from golang/build
// (internal/installer/windowsmsi, installer.wxs). Both are queried, whatever
// the architecture of go-up, so an emulated install is still recognized.
var msiUpgradeCodes = []string{msiUpgradeCodeAMD64, msiUpgradeCodeARM64}

const (
	msiUpgradeCodeAMD64 = "{22ea7650-4ac6-4001-bf29-f4b8775db1c0}"
	msiUpgradeCodeARM64 = "{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}"
)

// MSIInstallLocation returns where Windows Installer records that the official
// Go MSI for arch ("amd64" or "arm64") is installed, without a separator at the
// end, or "" when no such product records a location. The user can choose
// another folder than the default one in the installer.
func (d *Detector) MSIInstallLocation(arch string) (string, error) {
	code, ok := map[string]string{"amd64": msiUpgradeCodeAMD64, "arm64": msiUpgradeCodeARM64}[arch]
	if !ok {
		return "", fmt.Errorf("detect: no UpgradeCode of the official Go installer for %q", arch)
	}
	locations, err := d.msiLocations(code)
	if err != nil {
		return "", err
	}
	for _, location := range locations {
		if location == "" {
			continue
		}
		if trimmed := strings.TrimRight(location, `\/`); !strings.HasSuffix(trimmed, ":") {
			return trimmed, nil
		}
		return location, nil
	}
	return "", nil
}

// Detector inspects the local system. Create it with New; every system
// interaction goes through a field so tests can replace it.
type Detector struct {
	goos string
	env  []string // what detection reads: KEY=VALUE pairs, as os.Environ returns them
	// goEnv is the whole environment of every go that it runs. It is never nil: a nil env
	// would give go the environment of the process.
	goEnv []string

	homeDir      func() (string, error)
	absPath      func(path string) (string, error)
	lookPath     func(file string) (string, error)
	evalSymlinks func(path string) (string, error)
	readFile     func(name string) ([]byte, error)
	exists       func(path string) bool
	// run executes a command; a nil env inherits the process environment, and a
	// non-zero exit status is an error.
	run func(ctx context.Context, env []string, name string, args ...string) ([]byte, error)
	// msiLocations returns the install locations of the products related to an
	// MSI UpgradeCode, with an empty string for a product that records none.
	msiLocations func(upgradeCode string) ([]string, error)
}

// Detect inspects the local Go installation. It returns an error only when ctx
// ends before the probes finish.
func (d *Detector) Detect(ctx context.Context) (Result, error) {
	res := Result{
		Mode:          ModeNotInstalled,
		DefaultGOROOT: d.defaultGOROOT(),
		DefaultMode:   d.defaultMode(),
	}

	entry, err := d.lookPath("go")
	if err != nil {
		entry = ""
	}
	standalone := "" // default GOROOT, when PATH has no go
	if entry == "" {
		if _, ok := d.versionFile(res.DefaultGOROOT); !ok {
			return res, ctx.Err()
		}
		standalone = res.DefaultGOROOT
		if bin := d.target().Join(standalone, "bin", d.target().GoExe()); d.exists(bin) {
			entry = bin
		}
	}
	res.Installed = true
	res.GoBinary = entry

	probed := entry
	if probed == "" {
		probed = standalone
	}
	p := d.newProbe(probed)
	if entry != "" {
		res.ResolvedBinary = p.resolved
	}
	manager, managed, failed := d.findOwner(ctx, p)
	res.warnAll(failed...)

	var goroot string
	switch {
	case standalone != "":
		goroot = standalone
	case managed:
		// A shim's location says nothing about GOROOT.
		goroot = d.goEnvGOROOT(ctx, entry, &res)
	default:
		goroot, manager, managed = d.unmanagedGOROOT(ctx, entry, p, &res)
	}

	version, hasVersionFile := d.versionFile(goroot)
	if !hasVersionFile && entry != "" {
		v, err := d.goVersion(ctx, entry)
		if err != nil {
			res.warn(WarnVersionUnreadable, err.Error())
		}
		version = v
	}
	res.GOROOT = goroot
	res.Version = version

	if managed {
		res.Mode = ModeManaged
		res.ManagerName = manager.Name
		res.suggest = manager.suggest
	} else {
		res.Mode = d.installerMode(ctx, goroot, &res)
		if res.Mode == ModeArchive && goroot != "" && !hasVersionFile {
			res.warn(WarnNoVersionFile, goroot)
		}
	}

	if env := strings.TrimSpace(d.target().Getenv(d.env, "GOROOT")); env != "" && goroot != "" && !d.target().SamePath(env, goroot, d.evalSymlinks) {
		res.warn(WarnGOROOTEnvConflict, env)
	}

	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return res, nil
}

// Ownership is the answer of Owner.
type Ownership struct {
	// Owned reports whether a package or version manager owns the path.
	Owned bool
	// Manager is the owner when Owned is true.
	Manager Manager
	// Warnings lists the ownership queries that could not be answered. When
	// Owned is false the path may still be managed.
	Warnings []Warning
}

// Owner reports the package or version manager that owns path, typically a go
// binary or a target GOROOT given by the user. A relative path is made absolute
// first, because dpkg -S matches a pattern without a leading slash as a
// substring. It returns an error only when that fails or ctx ends before the
// probes finish.
func (d *Detector) Owner(ctx context.Context, path string) (Ownership, error) {
	abs, err := d.absPath(path)
	if err != nil {
		return Ownership{}, fmt.Errorf("make %q absolute: %w", path, err)
	}
	m, ok, failed := d.findOwner(ctx, d.newProbe(abs))
	if err := ctx.Err(); err != nil {
		return Ownership{}, err
	}
	return Ownership{Owned: ok, Manager: m, Warnings: failed}, nil
}

// Inspect describes the Go installation at goroot, a target GOROOT given by the user, as Detect
// describes the active one. A relative goroot is made absolute first, and it is the GOROOT of
// the result even when nothing is installed there. Installed reports whether goroot holds a
// VERSION file, and GoBinary is its go when there is one. Mode is ModeManaged when goroot lies
// in a manager's tree, whatever it holds, since nothing may be installed there, or when a
// package database owns GoBinary (see newGOROOTProbe). It returns an error only when making
// goroot absolute fails or ctx ends before the probes finish.
func (d *Detector) Inspect(ctx context.Context, goroot string) (Result, error) {
	abs, err := d.absPath(goroot)
	if err != nil {
		return Result{}, fmt.Errorf("make %q absolute: %w", goroot, err)
	}
	res := Result{
		Mode:          ModeNotInstalled,
		GOROOT:        abs,
		DefaultGOROOT: d.defaultGOROOT(),
		DefaultMode:   d.defaultMode(),
	}
	version, installed := d.versionFile(abs)
	if installed {
		res.Installed, res.Version = true, version
		if bin := d.target().Join(abs, "bin", d.target().GoExe()); d.exists(bin) {
			res.GoBinary = bin
		}
	}
	manager, managed, failed := d.findOwner(ctx, d.newGOROOTProbe(abs, res.GoBinary))
	res.warnAll(failed...)
	switch {
	case managed:
		res.Mode, res.ManagerName, res.suggest = ModeManaged, manager.Name, manager.suggest
	case installed:
		res.Mode = d.installerMode(ctx, abs, &res)
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	return res, nil
}

func (d *Detector) defaultGOROOT() string {
	if d.goos == "windows" {
		programFiles := d.target().Getenv(d.env, "ProgramFiles")
		if programFiles == "" {
			programFiles = `C:\Program Files`
		}
		return d.target().Join(programFiles, "Go")
	}
	return macOSPkgGOROOT
}

func (d *Detector) defaultMode() Mode {
	switch d.goos {
	case "darwin", "windows":
		return ModeInstaller
	default:
		return ModeArchive
	}
}

// binGOROOT returns the parent of the bin directory holding binary, or "" when
// binary is not in a directory named bin.
func (d *Detector) binGOROOT(binary string) string {
	binDir := d.target().Dir(binary)
	if d.target().Norm(d.target().Base(binDir)) != "bin" {
		return ""
	}
	return d.target().Dir(binDir)
}

// unmanagedGOROOT finds the GOROOT of a go binary that no manager owns by its
// location. The layout <root>/bin/go is trusted only when <root> has a VERSION
// file, since a wrapper script or a copied binary says nothing about its tree.
// Otherwise go is asked, and its answer is checked against the detection matrix
// because it may point into a managed tree. goroot is empty when go could not
// say, never a guess.
func (d *Detector) unmanagedGOROOT(ctx context.Context, entry string, p probe, res *Result) (goroot string, owner Manager, managed bool) {
	layout := d.binGOROOT(p.resolved)
	if _, ok := d.versionFile(layout); ok {
		return layout, Manager{}, false
	}
	goroot = d.goEnvGOROOT(ctx, entry, res)
	if goroot == "" || d.target().SamePath(goroot, layout, d.evalSymlinks) {
		return goroot, Manager{}, false
	}
	owner, managed, failed := d.findOwner(ctx, d.newProbe(goroot))
	res.warnAll(failed...)
	return goroot, owner, managed
}

// goEnvGOROOT asks go for its GOROOT, recording a warning on failure.
func (d *Detector) goEnvGOROOT(ctx context.Context, goBinary string, res *Result) string {
	out, err := d.runCmd(ctx, d.goEnv, goBinary, "env", "GOROOT")
	if err != nil {
		res.warn(WarnGOROOTUnresolved, err.Error())
		return ""
	}
	goroot := strings.TrimSpace(string(out))
	if goroot == "" {
		res.warn(WarnGOROOTUnresolved, "go env GOROOT printed nothing")
	}
	return goroot
}

// goVersion runs go version.
func (d *Detector) goVersion(ctx context.Context, goBinary string) (string, error) {
	out, err := d.runCmd(ctx, d.goEnv, goBinary, "version")
	if err != nil {
		return "", err
	}
	version, ok := gotool.ParseVersionDescription(string(out))
	if !ok {
		return "", errUnexpectedVersionOutput
	}
	return version, nil
}

// versionFile returns the first line of root/VERSION.
func (d *Detector) versionFile(root string) (string, bool) {
	if root == "" {
		return "", false
	}
	content, err := d.readFile(d.target().Join(root, "VERSION"))
	if err != nil {
		return "", false
	}
	line, _, _ := strings.Cut(string(content), "\n")
	line = strings.TrimSpace(line)
	return line, line != ""
}

// installerMode classifies an installation no manager owns: the official
// macOS package, the official Windows MSI, or a plain archive.
func (d *Detector) installerMode(ctx context.Context, goroot string, res *Result) Mode {
	if goroot == "" {
		return ModeArchive
	}
	switch d.goos {
	case "darwin":
		if d.target().SamePath(goroot, macOSPkgGOROOT, d.evalSymlinks) && d.succeeds(ctx, "pkgutil", "--pkg-info", "org.golang.go") {
			return ModeInstaller
		}
	case "windows":
		if d.msiOwns(goroot, res) {
			return ModeInstaller
		}
	}
	return ModeArchive
}

// msiOwns reports whether an official Go MSI product is installed in goroot.
// When it is not, a failed query or a product without a recorded location is
// reported as a warning, since either may hide an MSI install.
func (d *Detector) msiOwns(goroot string, res *Result) bool {
	var failure error
	unlocated := false
	for _, code := range msiUpgradeCodes {
		locations, err := d.msiLocations(code)
		if err != nil {
			if failure == nil {
				failure = err
			}
			continue
		}
		for _, location := range locations {
			switch {
			case location == "":
				unlocated = true
			case d.target().SamePath(location, goroot, d.evalSymlinks):
				return true
			}
		}
	}
	if failure != nil {
		res.warn(WarnInstallerQueryFailed, failure.Error())
	}
	if unlocated {
		res.warn(WarnInstallerLocationMissing, goroot)
	}
	return false
}

func (d *Detector) runCmd(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, commandTimeout)
	defer cancel()
	out, err := d.run(ctx, env, name, args...)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("timed out: %w", err)
	}
	return out, err
}
