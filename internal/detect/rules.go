package detect

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"

	"github.com/odinnordico/go-up/internal/gotool"
)

// Manager identifies a package or version manager that owns a Go installation.
type Manager struct {
	// Name is one of: mise, asdf, gvm, goenv, goup, golang.org/dl, nix, snap,
	// brew, apt, dnf, zypper, pacman, apk, macports, scoop, chocolatey.
	Name string

	// suggest is the upgrade command, where "<version>" stands for the target
	// version without its "go" prefix. It is empty when the manager has no
	// single command (nix).
	suggest string
}

// SuggestedUpgradeCmd returns the manager's command to move to target, a
// version such as "go1.27.5". It returns "" when the manager has no command.
// Without a target, the "<version>" placeholder is kept.
func (m Manager) SuggestedUpgradeCmd(target string) string {
	version := strings.TrimPrefix(target, "go")
	if version == "" {
		return m.suggest
	}
	return strings.ReplaceAll(m.suggest, "<version>", version)
}

var (
	mgrMise       = Manager{Name: "mise", suggest: "mise use -g go@<version>"}
	mgrAsdf       = Manager{Name: "asdf", suggest: "asdf install golang <version> && asdf set -u golang <version>"}
	mgrGvm        = Manager{Name: "gvm", suggest: "gvm install go<version> && gvm use go<version> --default"}
	mgrGoenv      = Manager{Name: "goenv", suggest: "goenv install <version> && goenv global <version>"}
	mgrGoup       = Manager{Name: "goup", suggest: "goup install <version>"}
	mgrGoDL       = Manager{Name: "golang.org/dl", suggest: "go install golang.org/dl/go<version>@latest && go<version> download"}
	mgrNix        = Manager{Name: "nix"}
	mgrSnap       = Manager{Name: "snap", suggest: "sudo snap refresh go --classic"}
	mgrBrew       = Manager{Name: "brew", suggest: "brew upgrade go"}
	mgrApt        = Manager{Name: "apt", suggest: "sudo apt update && sudo apt install --only-upgrade golang-go"}
	mgrDnf        = Manager{Name: "dnf", suggest: "sudo dnf upgrade golang"}
	mgrZypper     = Manager{Name: "zypper", suggest: "sudo zypper update go"}
	mgrPacman     = Manager{Name: "pacman", suggest: "sudo pacman -Syu go"}
	mgrApk        = Manager{Name: "apk", suggest: "sudo apk upgrade go"}
	mgrMacports   = Manager{Name: "macports", suggest: "sudo port upgrade go"}
	mgrScoop      = Manager{Name: "scoop", suggest: "scoop update go"}
	mgrChocolatey = Manager{Name: "chocolatey", suggest: "choco upgrade golang"}
)

// mgrBrewVersioned is Homebrew's versioned formulae (go@1.22), which have no
// single upgrade command: "brew upgrade go" does not touch them.
var mgrBrewVersioned = Manager{Name: "brew"}

// probe holds the paths a rule is tested against: the PATH entry and its
// resolved target, because snap and mise shims are symlinks to the manager's
// own binary.
type probe struct {
	segs     [][]string
	resolved string
	// query is the file that the package databases are asked about, the
	// resolved target unless newGOROOTProbe says otherwise. They are not asked
	// when it is empty.
	query string
	// goroot marks a probe of a target GOROOT (newGOROOTProbe).
	goroot bool
}

func (d *Detector) newProbe(entry string) probe {
	resolved := gotool.Resolve(entry, d.evalSymlinks)
	p := probe{resolved: resolved, query: resolved, segs: [][]string{d.target().Split(entry)}}
	if resolved != entry {
		p.segs = append(p.segs, d.target().Split(resolved))
	}
	return p
}

// newGOROOTProbe returns the probe of a target GOROOT, whose go binary is
// goBinary, or "" when it has none. The path rules apply to the directory, but
// the package databases are asked about the go binary alone: a directory such
// as /opt or /usr/local belongs to the package of the filesystem, whatever it
// holds. Without a go binary, nothing there was installed by a package.
func (d *Detector) newGOROOTProbe(goroot, goBinary string) probe {
	p := d.newProbe(goroot)
	p.query, p.goroot = "", true
	if goBinary != "" {
		p.query = gotool.Resolve(goBinary, d.evalSymlinks)
	}
	return p
}

func (p probe) anyPath(match func(segs []string) bool) bool {
	return slices.ContainsFunc(p.segs, match)
}

type rule struct {
	oses []string // nil applies on every OS
	// match reports whether the manager owns the probed path. A non-nil error
	// means the rule could not be evaluated, which is not the same as "no".
	match func(ctx context.Context, p probe) (Manager, bool, error)
}

func (r rule) applies(goos string) bool {
	return r.oses == nil || slices.Contains(r.oses, goos)
}

// findOwner evaluates the detection matrix of docs/DESIGN.md §3.3 from top to
// bottom and returns the first manager that owns the probed path. When none
// does, failed lists the rules that could not be evaluated, because then the
// path may still be managed.
func (d *Detector) findOwner(ctx context.Context, p probe) (owner Manager, owned bool, failed []Warning) {
	for _, r := range d.rules() {
		if !r.applies(d.goos) {
			continue
		}
		m, ok, err := r.match(ctx, p)
		if ok {
			return m, true, nil
		}
		if err != nil {
			failed = append(failed, Warning{Code: WarnOwnershipQueryFailed, Detail: err.Error()})
		}
		if ctx.Err() != nil {
			break
		}
	}
	return Manager{}, false, failed
}

// rules returns the detection matrix in evaluation order. Segment patterns are
// lower case because Windows paths are lower-cased before matching; the only
// mixed-case pattern, Homebrew's Cellar, applies to macOS.
func (d *Detector) rules() []rule {
	var homeSegs []string
	if home, err := d.homeDir(); err == nil {
		homeSegs = d.target().Split(home)
	}

	byPath := func(m Manager, match func(segs []string) bool, oses ...string) rule {
		return rule{oses: oses, match: func(_ context.Context, p probe) (Manager, bool, error) {
			return m, p.anyPath(match), nil
		}}
	}
	prefix := func(want ...string) func([]string) bool {
		return func(segs []string) bool { return hasPrefix(segs, want...) }
	}
	seq := func(want ...string) func([]string) bool {
		return func(segs []string) bool { return hasSeq(segs, want...) }
	}
	either := func(matches ...func([]string) bool) func([]string) bool {
		return func(segs []string) bool {
			return slices.ContainsFunc(matches, func(m func([]string) bool) bool { return m(segs) })
		}
	}
	// queries reports ownership through the system package manager.
	queries := func(m func() Manager, name string, args ...string) rule {
		return rule{oses: []string{"linux"}, match: func(ctx context.Context, p probe) (Manager, bool, error) {
			if p.query == "" {
				return Manager{}, false, nil
			}
			owned, err := d.owns(ctx, name, append(slices.Clone(args), p.query)...)
			if !owned {
				return Manager{}, false, err
			}
			return m(), true, nil
		}}
	}
	fixed := func(m Manager) func() Manager { return func() Manager { return m } }

	// golang.org/dl installs go<version> and gotip under <home>/sdk. A bare
	// <home>/sdk/go is a manual extraction that no manager would update.
	golangDL := func(segs []string) bool {
		if len(homeSegs) == 0 {
			return false
		}
		sdk := append(slices.Clone(homeSegs), "sdk")
		return len(segs) > len(sdk) && hasPrefix(segs, sdk...) && (segs[len(sdk)] == "gotip" || isGoVersionSegment(segs[len(sdk)]))
	}
	// brewGo matches Homebrew's go formula or a versioned one (go@1.22) directly
	// below dir.
	brewGo := func(dir ...string) func([]string) bool {
		return func(segs []string) bool {
			if len(segs) <= len(dir) || !hasPrefix(segs, dir...) {
				return false
			}
			return segs[len(dir)] == "go" || strings.HasPrefix(segs[len(dir)], "go@")
		}
	}
	// brew owns the paths inPrefix matches, telling versioned formulae apart.
	brew := func(inPrefix func([]string) bool, oses ...string) rule {
		versioned := func(segs []string) bool {
			return slices.ContainsFunc(segs, func(s string) bool { return strings.HasPrefix(s, "go@") })
		}
		return rule{oses: oses, match: func(_ context.Context, p probe) (Manager, bool, error) {
			switch {
			case !p.anyPath(inPrefix):
				return Manager{}, false, nil
			case p.anyPath(versioned):
				return mgrBrewVersioned, true, nil
			default:
				return mgrBrew, true, nil
			}
		}}
	}
	goup := func(segs []string) bool {
		for i := 0; i+1 < len(segs); i++ {
			if segs[i] == ".go" && (segs[i+1] == "current" || isGoVersionSegment(segs[i+1])) {
				return true
			}
		}
		return false
	}

	return []rule{
		byPath(mgrMise, either(seq("mise", "installs"), seq("mise", "shims"), seq(".rtx"))),
		byPath(mgrAsdf, seq(".asdf")),
		byPath(mgrGvm, seq(".gvm")),
		byPath(mgrGoenv, seq(".goenv")),
		byPath(mgrGoup, goup),
		byPath(mgrGoDL, golangDL),
		byPath(mgrNix, prefix("nix", "store"), "linux", "darwin"),
		byPath(mgrSnap, either(func(segs []string) bool { return slices.Equal(segs, []string{"snap", "bin", "go"}) }, prefix("snap", "go")), "linux"),
		brew(seq(".linuxbrew"), "linux"),
		queries(fixed(mgrApt), "dpkg", "-S"),
		queries(d.rpmManager, "rpm", "-qf"),
		queries(fixed(mgrPacman), "pacman", "-Qo"),
		queries(fixed(mgrApk), "apk", "info", "--who-owns"),
		brew(either(prefix("opt", "homebrew"), brewGo("usr", "local", "Cellar"), brewGo("usr", "local", "opt")), "darwin"),
		byPath(mgrMacports, prefix("opt", "local"), "darwin"),
		byPath(mgrScoop, either(seq("scoop", "apps", "go"), seq("scoop", "shims")), "windows"),
		{oses: []string{"windows"}, match: d.matchChocolatey},
	}
}

// rpmManager picks zypper when present and dnf otherwise, since both own rpm
// packages.
func (d *Detector) rpmManager() Manager {
	if _, err := d.lookPath("zypper"); err == nil {
		return mgrZypper
	}
	return mgrDnf
}

// matchChocolatey matches when Chocolatey's golang package is installed or the
// binary lives under Chocolatey's directory. The package runs the official .msi,
// which installs Go in its default location, so for a target GOROOT the
// package matches only there: any other GOROOT is not Chocolatey's.
func (d *Detector) matchChocolatey(_ context.Context, p probe) (Manager, bool, error) {
	programData := d.target().Getenv(d.env, "ProgramData")
	if programData == "" {
		return Manager{}, false, nil
	}
	if d.exists(d.target().Join(programData, "chocolatey", "lib", "golang")) &&
		(!p.goroot || d.target().SamePath(p.resolved, d.defaultGOROOT(), d.evalSymlinks)) {
		return mgrChocolatey, true, nil
	}
	root := append(d.target().Split(programData), "chocolatey")
	return mgrChocolatey, p.anyPath(func(segs []string) bool { return hasPrefix(segs, root...) }), nil
}

// exitNotOwned is the exit status that dpkg -S (dpkg-query(1): "no file or
// package being found"), rpm -qf (lib/query.cc: a null iterator makes
// rpmcliShowMatches return 1), pacman -Qo and apk info --who-owns (both count
// one error) return when no package owns the file. dpkg-query uses 2 for fatal
// errors; the other tools do not tell failures apart by status, so for them
// only a different status or a timeout is a failure.
const exitNotOwned = 1

// owns runs a package-ownership query. The error is non-nil when the query
// could not be answered (it timed out, or failed for a reason other than "no
// owner"); a package manager that is not installed simply owns nothing.
func (d *Detector) owns(ctx context.Context, name string, args ...string) (bool, error) {
	_, err := d.runCmd(ctx, nil, name, args...)
	if err == nil {
		return true, nil
	}
	var exit interface{ ExitCode() int }
	if errors.Is(err, exec.ErrNotFound) || (errors.As(err, &exit) && exit.ExitCode() == exitNotOwned) {
		return false, nil
	}
	return false, fmt.Errorf("%s: %w", strings.Join(append([]string{name}, args...), " "), err)
}

// succeeds reports whether the command ran and exited successfully. It is used
// for pkgutil, whose exit statuses for a missing receipt are not documented, so
// every failure counts as "no receipt".
func (d *Detector) succeeds(ctx context.Context, name string, args ...string) bool {
	_, err := d.runCmd(ctx, nil, name, args...)
	return err == nil
}

// hasSeq reports whether want appears as consecutive whole segments in segs.
func hasSeq(segs []string, want ...string) bool {
	for i := 0; i+len(want) <= len(segs); i++ {
		if slices.Equal(segs[i:i+len(want)], want) {
			return true
		}
	}
	return false
}

// hasPrefix reports whether segs starts with the whole segments in want.
func hasPrefix(segs []string, want ...string) bool {
	return len(segs) >= len(want) && slices.Equal(segs[:len(want)], want)
}

// isGoVersionSegment matches directory names such as "go1.27.5".
func isGoVersionSegment(s string) bool {
	return len(s) > 2 && strings.HasPrefix(s, "go") && s[2] >= '0' && s[2] <= '9'
}
