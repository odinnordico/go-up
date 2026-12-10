package verify

import (
	"errors"
	"fmt"
	"strings"

	"github.com/odinnordico/go-up/internal/i18n"
)

// Guidance returns the localized text that goes with r, ready to print and without a
// trailing newline: the confirmation for StatusOK, and for the other statuses what to do
// about it. When go is missing from PATH it names the line to add to the shell's startup
// file, or the PowerShell command on Windows, but go-up never edits either itself.
func (r Result) Guidance(loc *i18n.Localizer) (string, error) {
	if loc == nil {
		return "", errors.New("verify: no localizer for the guidance")
	}
	g := r.guide
	switch r.Status {
	case StatusOK:
		return loc.Format("verify.ok", map[string]any{"Output": g.output})
	case StatusRebootRequired:
		return loc.Format("verify.reboot_required", map[string]any{"Version": g.target})
	case StatusShadowed:
		if g.relative {
			return loc.Format("verify.relative_path", map[string]any{"Bin": r.GoBinary, "Path": r.PathBinary})
		}
		key := "verify.shadowed"
		if r.PathVersion == "" {
			key = "verify.shadowed_unknown"
		}
		return loc.Format(key, map[string]any{
			"Bin":      r.GoBinary,
			"Path":     r.PathBinary,
			"Version":  r.PathVersion,
			"Dir":      g.binDir,
			"OtherDir": g.pathDir,
		})
	case StatusPathMissing:
		return r.pathMissing(loc)
	default:
		return "", fmt.Errorf("verify: no guidance for status %q", r.Status)
	}
}

// pathMissing explains that go is not on PATH: the warning, the hint to open a new
// terminal when an installer did the install, and how to add GOROOT/bin.
func (r Result) pathMissing(loc *i18n.Localizer) (string, error) {
	g := r.guide
	type step struct {
		key  string
		data map[string]any
		cmd  string // shown verbatim below the message
	}
	steps := []step{{key: "verify.path_missing", data: map[string]any{"Bin": r.GoBinary}}}
	if g.installer {
		steps = append(steps, step{key: "verify.path_missing.new_terminal", data: map[string]any{"Dir": g.binDir}})
	}
	switch {
	case g.goos == "windows":
		steps = append(steps,
			step{"verify.path_add.windows", map[string]any{"Dir": g.binDir}, powershellAddPath(g.binDir)},
			step{key: "verify.path_add.windows_refresh"})
	case g.shell == "fish":
		steps = append(steps, step{"verify.path_add.fish", nil, fishAddPath(g.binDir)})
	default:
		steps = append(steps, step{"verify.path_add.posix", map[string]any{"File": startupFile(g.goos, g.shell)}, posixAddPath(g.binDir)})
	}

	lines := make([]string, 0, len(steps)*2)
	for _, s := range steps {
		msg, err := loc.Format(s.key, s.data)
		if err != nil {
			return "", err
		}
		lines = append(lines, msg)
		if s.cmd != "" {
			lines = append(lines, "  "+s.cmd)
		}
	}
	return strings.Join(lines, "\n"), nil
}

// startupFile is where a POSIX shell reads the PATH of new terminals: Terminal on macOS
// starts bash as a login shell, which skips ~/.bashrc.
func startupFile(goos, shell string) string {
	switch {
	case shell == "zsh":
		return "~/.zshrc"
	case shell == "bash" && goos == "darwin":
		return "~/.bash_profile"
	case shell == "bash":
		return "~/.bashrc"
	default:
		return "~/.profile"
	}
}

var posixDoubleQuoted = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "$", `\$`, "`", "\\`")

func posixAddPath(dir string) string {
	return `export PATH="$PATH:` + posixDoubleQuoted.Replace(dir) + `"`
}

var fishSingleQuoted = strings.NewReplacer(`\`, `\\`, `'`, `\'`)

func fishAddPath(dir string) string {
	return "fish_add_path --append '" + fishSingleQuoted.Replace(dir) + "'"
}

// PowerShell reads the typographic single quotes as it does the ASCII one, so a string
// delimited by ' ends at any of them, and each is doubled to stay inside it.
var powershellSingleQuoted = strings.NewReplacer(
	"'", "''",
	"\u2018", "\u2018\u2018",
	"\u2019", "\u2019\u2019",
	"\u201a", "\u201a\u201a",
	"\u201b", "\u201b\u201b",
)

// powershellAddPath adds dir to the user's Path, in one command that can be pasted. It
// reads the raw value of the user's own Path, not $env:Path, which also holds the
// machine's entries, and not the expanded value, which would bake the %VARIABLES% in it;
// does nothing when dir is already one of the entries, ignoring case and a trailing
// backslash; and writes the value back as REG_EXPAND_SZ, as it is normally kept.
func powershellAddPath(dir string) string {
	return `$dir = '` + powershellSingleQuoted.Replace(dir) + `'; ` +
		`$key = 'HKCU:\Environment'; ` +
		`$path = (Get-Item $key).GetValue('Path', '', 'DoNotExpandEnvironmentNames').TrimEnd(';'); ` +
		`if (-not ($path -split ';' | Where-Object { $_.TrimEnd('\') -eq $dir.TrimEnd('\') })) { ` +
		`Set-ItemProperty -Path $key -Name Path -Type ExpandString ` +
		`-Value $(if ($path) { $path + ';' + $dir } else { $dir }) }`
}
