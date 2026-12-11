package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/odinnordico/go-up/internal/detect"
	"github.com/odinnordico/go-up/internal/gotool"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
)

// checkReport is the document of CLI.md §5.1.
type checkReport struct {
	Installed        bool            `json:"installed"`
	CurrentVersion   string          `json:"current_version"`
	TargetVersion    string          `json:"target_version"`
	Action           upstream.Action `json:"action"`
	UpdateAvailable  bool            `json:"update_available"`
	OS               string          `json:"os"`
	Arch             string          `json:"arch"`
	DetectedMode     detect.Mode     `json:"detected_mode"`
	PackageManager   string          `json:"package_manager"`
	SuggestedCommand string          `json:"suggested_command"`
	GOROOT           string          `json:"goroot"`
	GoBinary         string          `json:"go_binary"`
	// Artifact is the file that go-up would install, and null when it would install nothing:
	// the action is none, or a manager owns Go.
	Artifact *artifactReport `json:"artifact"`
}

// artifactReport is the artifact member of the document of CLI.md §5.1.
type artifactReport struct {
	Filename string `json:"filename"`
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	URL      string `json:"url"`
}

// checkResult is what the check found, which the installation goes on from: its document, and
// what the text says besides.
type checkResult struct {
	report checkReport
	// local is the installation checked: the active Go, or the one at --goroot.
	local detect.Result
	// owner is the managed installation that go-up does not install over: local, or the
	// active Go when local is the one at --goroot.
	owner *detect.Result
	// unrecognized reports that local's version is not one that go-up can compare, and newer
	// that it is newer than the latest release, which no version was requested instead of.
	unrecognized, newer bool
	// requested and inspected report that --go-version and --goroot were given.
	requested, inspected bool
	// elsewhere is the Go that --mode=installer leaves in place, in a location other than the
	// installer's: local is then the Go in the installer's location (DESIGN §3.3).
	elsewhere string
	// resolved and state are what the GOROOT guard found at the target of an archive or a
	// .pkg: the target with its links resolved, and what it holds.
	resolved string
	state    install.GOROOTState
	// release is the target release, kind the kind of file that go-up installs unless a
	// manager owns Go, and artifact that file when the action is not none (report.Artifact).
	release  upstream.Release
	kind     string
	artifact upstream.Artifact
}

// check runs go-up check: it reports the installed Go, the target release and the file that
// go-up would install, and changes nothing.
func (a *app) check(ctx context.Context, w io.Writer, o *options) error {
	res, err := a.resolve(ctx, w, o)
	if err != nil {
		return err
	}
	if o.exitCode && res.report.UpdateAvailable {
		a.status = ExitUpdateAvailable
	}
	if o.json {
		return writeJSON(w, &res.report)
	}
	return a.printCheck(w, res)
}

// resolve finds what go-up check reports and what the installation starts from: the installed
// Go, the target release, the action and the file to install. Detection, the GOROOT guard and
// the choice of the mode come first, so that what the installation would refuse fails without a
// query to go.dev. The guard applies to the GOROOT given with --goroot and to /usr/local/go,
// which the .pkg deletes, and for an installation also to the GOROOT that an archive would
// replace. With --mode=installer over a Go installed elsewhere, the action is that of the Go in
// the installer's location, which is the one that changes.
func (a *app) resolve(ctx context.Context, w io.Writer, o *options) (checkResult, error) {
	a.warnSudo()
	active, err := a.sys.detectGo(ctx)
	if err != nil {
		return checkResult{}, err
	}
	res := checkResult{local: active, requested: o.goVersion != "", inspected: o.goroot != ""}
	warnings := active.Warnings
	if res.inspected {
		if res.local, err = a.sys.inspectGOROOT(ctx, o.goroot); err != nil {
			return checkResult{}, err
		}
		warnings = slices.Concat(warnings, res.local.Warnings)
	}
	a.warn(warnings)
	local := res.local
	switch {
	case local.Mode == detect.ModeManaged:
		res.owner = &res.local
	case active.Mode == detect.ModeManaged:
		res.owner = &active
	}
	goroot := local.GOROOT
	home := a.userHome()
	if res.owner == nil {
		if res.inspected {
			if res.resolved, res.state, err = a.sys.guardGOROOT(local.GOROOT, home); err != nil {
				return checkResult{}, err
			}
		}
		if res.kind, err = a.checkKind(o, local); err != nil {
			return checkResult{}, err
		}
		switch {
		case res.kind == upstream.KindInstaller && local.Mode != detect.ModeInstaller:
			// The installer installs Go in its own location, not over a Go elsewhere, which
			// stays and may come first on PATH.
			goroot = local.DefaultGOROOT
			if local.Installed && !a.target().SamePath(local.GOROOT, goroot, filepath.EvalSymlinks) {
				res.elsewhere = cmp.Or(local.GOROOT, local.GoBinary)
				a.warning("warning.installer_elsewhere", map[string]string{"Path": res.elsewhere, "GOROOT": goroot})
				if res.local, err = a.sys.inspectGOROOT(ctx, goroot); err != nil {
					return checkResult{}, err
				}
				a.warn(res.local.Warnings)
				if local = res.local; local.Mode == detect.ModeManaged {
					res.owner = &res.local
				}
			}
		case local.Mode == detect.ModeNotInstalled && local.GOROOT == "":
			// A fresh install goes where this system's Go goes.
			goroot = local.DefaultGOROOT
		}
		archive := !o.check && !res.inspected && res.kind == upstream.KindArchive
		pkg := res.kind == upstream.KindInstaller && a.sys.goos == "darwin"
		if res.owner == nil && (archive || pkg) {
			if goroot == "" {
				return checkResult{}, &codedError{code: codeUnsafeGOROOT, message: a.text("error.goroot_unknown")}
			}
			if res.resolved, res.state, err = a.sys.guardGOROOT(goroot, home); err != nil {
				return checkResult{}, err
			}
		}
	}

	if !o.json {
		if _, err := fmt.Fprintln(w, a.text("check.querying")); err != nil {
			return checkResult{}, err
		}
	}
	if res.requested {
		res.release, err = a.sys.releases.Find(ctx, o.goVersion)
	} else {
		res.release, err = a.sys.releases.Latest(ctx)
	}
	if err != nil {
		return checkResult{}, err
	}
	release := res.release

	current, invalid := upstream.NormalizeVersion(local.Version)
	// Latest and Find return only versions that normalize.
	target, _ := upstream.NormalizeVersion(release.Version)
	res.unrecognized = local.Installed && invalid != nil
	var action upstream.Action
	switch {
	case res.unrecognized && res.requested:
		action = upstream.ActionReplace
	case res.unrecognized:
		action = upstream.ActionNone
	default:
		// The target normalizes, which is all that can fail.
		action, _ = upstream.ResolveAction(local.Version, release.Version, upstream.ActionOptions{Explicit: res.requested, Force: o.force})
		// A recognized Go that is not the target is left as it is only when it is newer and no
		// version was requested.
		res.newer = action == upstream.ActionNone && current != target
	}

	res.report = checkReport{
		Installed:       local.Installed,
		CurrentVersion:  local.Version,
		TargetVersion:   release.Version,
		Action:          action,
		UpdateAvailable: action == upstream.ActionInstall || action == upstream.ActionUpgrade,
		OS:              a.sys.goos,
		Arch:            a.sys.goarch,
		DetectedMode:    local.Mode,
		GOROOT:          goroot,
		GoBinary:        local.GoBinary,
	}
	r := &res.report
	if res.owner != nil {
		r.DetectedMode, r.PackageManager = detect.ModeManaged, res.owner.ManagerName
		// A version manager's command names the version, through a placeholder. A package
		// manager's moves to the latest release that the manager offers, so it is given only
		// for an installation or an upgrade to the latest release, not to a requested version.
		if r.UpdateAvailable && !res.requested || strings.Contains(a.sys.suggestCmd(*res.owner, ""), "<version>") {
			r.SuggestedCommand = a.sys.suggestCmd(*res.owner, release.Version)
		}
	}
	if res.owner == nil && action != upstream.ActionNone {
		if res.artifact, err = a.sys.releases.Artifact(release, a.sys.goos, a.sys.goarch, res.kind); err != nil {
			return checkResult{}, err
		}
		f := res.artifact
		r.Artifact = &artifactReport{Filename: f.Filename, Kind: f.Kind, Size: f.Size, SHA256: f.SHA256, URL: f.URL}
	}
	return res, nil
}

// checkKind returns the kind of file that go-up would install over local (DESIGN §3.3, Mode
// Selection): an archive with --goroot, the installer where the official installer put Go and
// for a fresh install on macOS and Windows, and the kind that --mode names. An archive over
// the official installer's Go is refused.
func (a *app) checkKind(o *options, local detect.Result) (string, error) {
	switch {
	case o.goroot != "" || o.mode == "archive":
		if local.Mode == detect.ModeInstaller {
			return "", &codedError{code: codeUnsupportedMode, message: a.msg("error.archive_on_installer", map[string]string{"GOROOT": local.GOROOT})}
		}
		return upstream.KindArchive, nil
	case o.mode == "installer", local.Mode == detect.ModeInstaller,
		local.Mode == detect.ModeNotInstalled && local.DefaultMode == detect.ModeInstaller:
		return upstream.KindInstaller, nil
	}
	return upstream.KindArchive, nil
}

// userHome returns the home directory of the user that go-up runs as root for through sudo,
// which the GOROOT guard refuses as a target like the process's own (install.GuardGOROOT), or ""
// otherwise or when it cannot be found.
func (a *app) userHome() string {
	name := a.sys.getenv("SUDO_USER")
	if a.sys.goos == "windows" || name == "" || !a.sys.elevated() {
		return ""
	}
	// A user that cannot be found has no home directory to protect: lookupHome returns "".
	home, _ := a.sys.lookupHome(name)
	return home
}

// target is the operating system whose paths go-up handles.
func (a *app) target() gotool.OS { return gotool.OS{GOOS: a.sys.goos} }

// warnSudo warns on stderr that go-up runs as root through sudo, which makes it inspect root's
// Go rather than the user's. It does not ask for root itself: only its install step does.
func (a *app) warnSudo() {
	if a.sys.goos != "windows" && a.sys.elevated() && a.sys.getenv("SUDO_USER") != "" {
		fmt.Fprintln(a.sys.stderr, a.msg("warning.line", map[string]string{"Message": a.text("warning.sudo")}))
	}
}

// warn writes the warnings of detection on stderr, each once.
func (a *app) warn(warnings []detect.Warning) {
	var shown []detect.Warning
	for _, w := range warnings {
		if slices.Contains(shown, w) {
			continue
		}
		shown = append(shown, w)
		message := a.msg("warning."+string(w.Code), map[string]string{"Detail": w.Detail})
		fmt.Fprintln(a.sys.stderr, a.msg("warning.line", map[string]string{"Message": message}))
	}
}

// printCheck writes the text of go-up check (CLI.md §6): the summary, then what go-up can do.
func (a *app) printCheck(w io.Writer, res checkResult) error {
	r := res.report
	data := map[string]string{"Current": a.current(res), "Target": r.TargetVersion, "Manager": r.PackageManager, "Command": r.SuggestedCommand}
	var b strings.Builder
	b.WriteString(a.summary(res) + "\n" + a.msg(checkStatus(res), data) + "\n")
	if res.owner != nil && (r.Action != upstream.ActionNone || res.unrecognized) {
		note := "check.managed_command"
		if r.SuggestedCommand == "" {
			note = "check.managed_no_command"
		}
		b.WriteString(a.msg(note, data) + "\n")
	}
	_, err := io.WriteString(w, b.String())
	return err
}

// current is the version of the installed Go as the text shows it.
func (a *app) current(res checkResult) string {
	return cmp.Or(res.local.Version, a.text("check.unknown_version"))
}

// summary returns the lines that go-up check and the installation start with (CLI.md §6): the
// installed Go, the target release and the file to install, with their labels aligned.
func (a *app) summary(res checkResult) string {
	r, local := res.report, res.local
	current := a.current(res)
	type line struct{ label, value string }
	var lines []line
	switch {
	case local.Installed:
		how := a.msg("check.managed_by", map[string]string{"Manager": local.ManagerName})
		if local.Mode != detect.ModeManaged {
			how = a.msg("check.mode", map[string]string{"Mode": a.text("mode." + string(local.Mode))})
		}
		where := cmp.Or(local.GOROOT, local.GoBinary)
		lines = append(lines, line{a.text("check.label.installed"), fmt.Sprintf("%s (%s, %s)", current, where, how)})
	case res.inspected || res.elsewhere != "":
		lines = append(lines, line{value: a.msg("check.not_installed_at", map[string]string{"GOROOT": local.GOROOT})})
	default:
		lines = append(lines, line{value: a.text("check.not_installed")})
	}
	target := a.text("check.label.latest")
	if res.requested {
		target = a.text("check.label.requested")
	}
	lines = append(lines, line{target, fmt.Sprintf("%s (%s/%s)", r.TargetVersion, r.OS, r.Arch)})
	if f := r.Artifact; f != nil {
		size := fmt.Sprintf("%.1f MiB", float64(f.Size)/(1<<20))
		if local.Installed {
			lines = append(lines, line{a.text("check.label.artifact"), fmt.Sprintf("%s (%s)", f.Filename, size)})
		} else {
			lines = append(lines, line{a.text("check.label.mode"), fmt.Sprintf("%s (%s, %s)", a.text("mode."+f.Kind), f.Filename, size)})
		}
	}

	width := 0
	for _, l := range lines {
		width = max(width, utf8.RuneCountInString(l.label))
	}
	var b strings.Builder
	for _, l := range lines {
		if l.label != "" {
			b.WriteString(l.label + strings.Repeat(" ", width-utf8.RuneCountInString(l.label)+1))
		}
		b.WriteString(l.value + "\n")
	}
	return b.String()
}

// checkStatus returns the key of the line that says what go-up can do. For a managed Go, which
// go-up does not install over, it only says what is available.
func checkStatus(res checkResult) string {
	r := res.report
	managed := res.owner != nil
	switch {
	case res.unrecognized && r.Action == upstream.ActionNone && managed:
		return "check.status.managed_unrecognized"
	case res.unrecognized && r.Action == upstream.ActionNone:
		return "check.status.unrecognized"
	case res.newer:
		return "check.status.newer"
	case r.Action == upstream.ActionNone:
		return "check.status.up_to_date"
	case managed && r.UpdateAvailable:
		return "check.status.managed_available"
	case managed:
		return "check.status.managed_requested"
	}
	return "check.status." + string(r.Action)
}
