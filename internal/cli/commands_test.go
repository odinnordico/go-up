package cli

import (
	"cmp"
	"fmt"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

func TestHelp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want []string
		// absent must not appear: flags the command does not accept, and anything hidden.
		absent []string
	}{
		{
			name: "root",
			args: []string{"--help"},
			want: []string{
				"go-up fetches the latest Go release", "temporary files.\n\nUsage:\n  go-up [flags]\n  go-up [command]",
				"Available Commands:", "  check ", "  completion ", "  help ", "  version ",
				"Flags:", "  -c, --check ", "      --go-version version ", "  -m, --mode mode ",
				"      --goroot path ", "  -l, --lang language ", "  -h, --help ", "(default: auto)",
				`Use "go-up [command] --help" for more information about a command.`,
			},
			absent: []string{"__install", "__complete", "Global Flags:", "(default \"", " string "},
		},
		{
			name: "root in Spanish",
			args: []string{"-h", "--lang", "es-419"},
			want: []string{
				"go-up consulta la última versión de Go", "Uso:\n  go-up [opciones]\n  go-up [comando]",
				"Comandos disponibles:", "Opciones:", "\n      --go-version versión   Usa esta versión de Go",
				"\n  -l, --lang idioma          Idioma de la interfaz", "\n  -h, --help                 Muestra la ayuda\n",
				"(predeterminado: auto)", `Use "go-up [comando] --help" para obtener más información sobre un comando.`,
			},
			absent: []string{"Usage:", "Flags:", "__install"},
		},
		{
			name:   "help command without a topic",
			args:   []string{"help"},
			want:   []string{"Usage:\n  go-up [flags]", "Available Commands:"},
			absent: []string{"__install"},
		},
		{
			name: "check",
			args: []string{"check", "--help"},
			want: []string{
				"Same as go-up --check.\n\nUsage:\n  go-up check [flags]", "Flags:", "      --exit-code ",
				"      --json ", "  -m, --mode mode ",
				"\n\nGlobal Flags:\n  -h, --help            Show help\n  -l, --lang language   Interface language: en, es or es-419 (overrides the environment)\n",
			},
			absent: []string{"--yes", "--silent", "--force", "--no-elevate", "--version", "Available Commands:"},
		},
		{
			name:   "check through the help command in Spanish",
			args:   []string{"help", "check", "-l", "es"},
			want:   []string{"Uso:\n  go-up check [opciones]", "Opciones globales:", "      --exit-code "},
			absent: []string{"--yes"},
		},
		{
			name:   "version",
			args:   []string{"version", "-h"},
			want:   []string{"Usage:\n  go-up version [flags]", "      --json ", "Global Flags:"},
			absent: []string{"--mode", "--yes"},
		},
		{
			name:   "completion",
			args:   []string{"help", "completion"},
			want:   []string{"bash, zsh, fish or powershell", "Usage:\n  go-up completion bash|zsh|fish|powershell", "Global Flags:"},
			absent: []string{"--json"},
		},
		{
			name: "help",
			args: []string{"help", "help"},
			want: []string{"Show help for go-up or one of its commands", "Usage:\n  go-up help [command]"},
		},
		{
			name: "help flag with --json=false",
			args: []string{"check", "-h", "--json=false"},
			want: []string{"Usage:\n  go-up check [flags]"},
		},
		{
			name: "help flag wins over conflicting flags",
			args: []string{"--check", "--yes", "--help"},
			want: []string{"Usage:\n  go-up [flags]"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: tc.args}.run(t)
			if code != ExitOK || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want 0 and nothing", code, stderr)
			}
			for _, want := range tc.want {
				if !strings.Contains(stdout, want) {
					t.Errorf("help lacks %q:\n%s", want, stdout)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(stdout, absent) {
					t.Errorf("help contains %q:\n%s", absent, stdout)
				}
			}
		})
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()

	stamped := &debug.BuildInfo{
		Main: debug.Module{Path: "github.com/odinnordico/go-up", Version: "v1.2.3"},
		Settings: []debug.BuildSetting{
			{Key: "vcs", Value: "git"},
			{Key: "vcs.revision", Value: "0123456789abcdef"},
			{Key: "vcs.time", Value: "2026-12-08T00:00:00Z"},
		},
	}
	platform := runtime.Version() + " " + runtime.GOOS + "/" + runtime.GOARCH

	tests := []struct {
		name      string
		args      []string
		buildInfo *debug.BuildInfo
		want      string
	}{
		{
			name: "flag without build information",
			args: []string{"--version"},
			want: "go-up (devel)\n  commit:      unknown\n  commit date: unknown\n  go:          " + platform + "\n",
		},
		{
			name:      "command with build information",
			args:      []string{"version"},
			buildInfo: stamped,
			want:      "go-up v1.2.3\n  commit:      0123456789abcdef\n  commit date: 2026-12-08T00:00:00Z\n  go:          " + platform + "\n",
		},
		{
			name: "Spanish",
			args: []string{"version", "--lang", "es-419"},
			want: "go-up (devel)\n  commit:           desconocido\n  fecha del commit: desconocido\n  go:               " + platform + "\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: tc.args, buildInfo: tc.buildInfo}.run(t)
			if code != ExitOK || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want 0 and nothing", code, stderr)
			}
			if stdout != tc.want {
				t.Fatalf("stdout = %q, want %q", stdout, tc.want)
			}
		})
	}
}

func TestVersionJSON(t *testing.T) {
	t.Parallel()

	stamped := &debug.BuildInfo{
		Main:     debug.Module{Version: "v1.2.3"},
		Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: "abc1234"}, {Key: "vcs.time", Value: "2026-12-08T00:00:00Z"}},
	}
	// CLI.md §5.4: every member, in this order, even when unknown.
	document := func(version, commit, date string) string {
		return fmt.Sprintf("{\n  \"version\": %q,\n  \"commit\": %q,\n  \"date\": %q,\n  \"go_version\": %q,\n  \"os\": %q,\n  \"arch\": %q\n}\n",
			version, commit, date, runtime.Version(), runtime.GOOS, runtime.GOARCH)
	}

	tests := []struct {
		name      string
		args      []string
		buildInfo *debug.BuildInfo
		want      string
	}{
		{name: "flag", args: []string{"--version", "--json"}, buildInfo: stamped, want: document("v1.2.3", "abc1234", "2026-12-08T00:00:00Z")},
		{name: "command", args: []string{"version", "--json"}, buildInfo: stamped, want: document("v1.2.3", "abc1234", "2026-12-08T00:00:00Z")},
		{name: "--json before the command, in Spanish", args: []string{"--json", "version", "-l", "es"}, buildInfo: stamped, want: document("v1.2.3", "abc1234", "2026-12-08T00:00:00Z")},
		{name: "without build information", args: []string{"version", "--json"}, want: document("(devel)", "", "")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: tc.args, buildInfo: tc.buildInfo}.run(t)
			if code != ExitOK || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want 0 and nothing", code, stderr)
			}
			if stdout != tc.want {
				t.Fatalf("stdout = %q, want %q", stdout, tc.want)
			}
		})
	}
}

func TestReadMetadata(t *testing.T) {
	t.Parallel()

	stamped := &debug.BuildInfo{
		Main: debug.Module{Version: "v1.2.3"},
		Settings: []debug.BuildSetting{
			{Key: "vcs.revision", Value: "fedcba9876543210"},
			{Key: "vcs.modified", Value: "true"},
			{Key: "vcs.time", Value: "2026-01-02T03:04:05Z"},
		},
	}
	platform := buildInfo{GoVersion: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH}
	with := func(version, commit, date string) buildInfo {
		info := platform
		info.Version, info.Commit, info.Date = version, commit, date
		return info
	}

	tests := []struct {
		name   string
		linked buildInfo
		info   *debug.BuildInfo
		want   buildInfo
	}{
		{
			name:   "link-time values win",
			linked: buildInfo{Version: "v9.9.9", Commit: "abc1234", Date: "2026-12-08T00:00:00Z"},
			info:   stamped,
			want:   with("v9.9.9", "abc1234", "2026-12-08T00:00:00Z"),
		},
		{
			name: "build information fills in what was not linked",
			info: stamped,
			want: with("v1.2.3", "fedcba9876543210", "2026-01-02T03:04:05Z"),
		},
		{
			name:   "each value falls back on its own",
			linked: buildInfo{Version: "v9.9.9"},
			info:   stamped,
			want:   with("v9.9.9", "fedcba9876543210", "2026-01-02T03:04:05Z"),
		},
		{
			name: "a build without VCS stamps",
			info: &debug.BuildInfo{Main: debug.Module{Version: "(devel)"}},
			want: with("(devel)", "", ""),
		},
		{
			name: "a module version left empty",
			info: &debug.BuildInfo{},
			want: with("(devel)", "", ""),
		},
		{
			name: "no build information",
			want: with("(devel)", "", ""),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := readMetadata(tc.linked, func() (*debug.BuildInfo, bool) { return tc.info, tc.info != nil })
			if got != tc.want {
				t.Fatalf("readMetadata = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestCompletion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		shell  string
		marker string
	}{
		{shell: "bash", marker: "# bash completion V2 for go-up"},
		{shell: "zsh", marker: "#compdef go-up"},
		{shell: "fish", marker: "complete -c go-up"},
		{shell: "powershell", marker: "Register-ArgumentCompleter"},
	}

	for _, tc := range tests {
		t.Run(tc.shell, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: []string{"completion", tc.shell}}.run(t)
			if code != ExitOK || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want 0 and nothing", code, stderr)
			}
			if !strings.Contains(stdout, tc.marker) {
				t.Fatalf("the %s script lacks %q", tc.shell, tc.marker)
			}
			if strings.Contains(stdout, "__install") {
				t.Fatalf("the %s script names the privileged step", tc.shell)
			}
		})
	}
}

// TestCompletionRequests runs the requests that the completion scripts send to go-up.
func TestCompletionRequests(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		args   []string
		goos   string
		want   []string
		absent []string
	}{
		{
			name:   "commands",
			args:   []string{"__complete", ""},
			want:   []string{"check\tReport the installed and target Go versions", "completion\t", "help\t", "version\t"},
			absent: []string{"__install", "__complete"},
		},
		{
			name: "commands in Spanish",
			args: []string{"__complete", "-l", "es", ""},
			want: []string{"check\tInforma la versión instalada de Go y la versión objetivo, sin cambiar nada\n"},
		},
		{
			name: "languages",
			args: []string{"__complete", "--lang", ""},
			want: []string{"en\nes\nes-419\n:4\n"},
		},
		{
			name: "languages without descriptions",
			args: []string{"__completeNoDesc", "--lang", ""},
			want: []string{"en\nes\nes-419\n:4\n"},
		},
		{
			// The value being typed is not a language yet; it is not an error.
			name: "languages being typed after a command",
			args: []string{"__complete", "version", "-l", "e"},
			want: []string{"en\nes\nes-419\n:4\n"},
		},
		{
			name: "modes",
			args: []string{"__complete", "--mode", ""},
			want: []string{"auto\narchive\ninstaller\n:4\n"},
		},
		{
			name:   "modes on Linux",
			args:   []string{"__complete", "check", "-m", ""},
			goos:   "linux",
			want:   []string{"auto\narchive\n:4\n"},
			absent: []string{"installer"},
		},
		{
			name:   "flags of check",
			args:   []string{"__complete", "check", "--"},
			want:   []string{"--exit-code\tWith check, exit with status 2", "--go-version\t", "--lang\t"},
			absent: []string{"--yes"},
		},
		{
			name: "shells",
			args: []string{"__complete", "completion", ""},
			want: []string{"bash", "zsh", "fish", "powershell"},
		},
		{
			name:   "help topics",
			args:   []string{"__complete", "help", "c"},
			want:   []string{"check\t", "completion\t"},
			absent: []string{"version\t", "help\t"},
		},
		{
			name:   "every help topic",
			args:   []string{"__complete", "help", ""},
			want:   []string{"check\t", "completion\t", "help\t", "version\t", ":4\n"},
			absent: []string{"__complete", "__install"},
		},
		{
			name: "help takes one topic",
			args: []string{"__complete", "help", "check", ""},
			want: []string{":4\n"},
			// Only the directive: no file names and no topics.
			absent: []string{"check\t", "version\t"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, _ := invocation{args: tc.args, goos: tc.goos}.run(t)
			if code != ExitOK {
				t.Fatalf("exit code = %d, want 0", code)
			}
			for _, want := range tc.want {
				if !strings.Contains(stdout, want) {
					t.Errorf("completions lack %q:\n%s", want, stdout)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(stdout, absent) {
					t.Errorf("completions contain %q:\n%s", absent, stdout)
				}
			}
		})
	}
}

func TestCommandsAcceptedFlags(t *testing.T) {
	t.Parallel()

	// CLI.md §2: check accepts only these, plus the global --lang and --help.
	root := (&app{loc: localizer("en"), sys: system{goos: "darwin"}}).newRoot()
	check, _, err := root.Find([]string{"check"})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	check.Flags().VisitAll(func(f *pflag.Flag) { names = append(names, f.Name) })
	slices.Sort(names)
	want := []string{"exit-code", "go-version", "goroot", "json", "mode"}
	if !slices.Equal(names, want) {
		t.Fatalf("check flags = %q, want %q", names, want)
	}
}

// TestUsageHidesHiddenCommands checks that the usage text lists no hidden command, such as one
// that cobra adds for its own use.
func TestUsageHidesHiddenCommands(t *testing.T) {
	t.Parallel()

	var stdout strings.Builder
	a := &app{loc: localizer("en"), sys: system{stdout: &stdout, goos: "darwin"}}
	root := a.newRoot()
	root.AddCommand(&cobra.Command{Use: "secret", Short: "Hidden command", Hidden: true, Run: func(*cobra.Command, []string) {}})
	root.SetArgs([]string{"--help"})
	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stdout.String(), "  version ") || strings.Contains(stdout.String(), "secret") {
		t.Fatalf("help lists the hidden command or not the others:\n%s", stdout.String())
	}
}

// expectedStderr is what a valid run writes on stderr: the question, the notes of the .pkg and
// the progress of the download.
var expectedStderr = regexp.MustCompile(`(?m)^(Install Go go1\.27\.5\? \[y/N\]: \n?|Note: [^\n]*\n|Downloading \S+\.\.\. \d+% \([^)]*\)\n)`)

func TestValidArguments(t *testing.T) {
	t.Parallel()

	const (
		checked   = "Checking official Go releases..."
		installed = "Go go1.27.5 installed successfully"
	)
	tests := []struct {
		name string
		inv  invocation
		// want is in stdout, the line of a declined installation when empty, and code is the
		// exit status of a check, which finds an installation to make.
		want string
		code int
	}{
		{name: "archive mode", inv: invocation{args: []string{"--mode=archive"}, goos: "linux"}},
		{name: "auto mode", inv: invocation{args: []string{"-m", "auto"}, goos: "linux"}},
		{name: "installer mode on macOS", inv: invocation{args: []string{"--mode", "installer"}, goos: "darwin"}},
		{name: "installer mode on Windows", inv: invocation{args: []string{"--mode=installer", "--silent"}, goos: "windows"}},
		{name: "--goroot with the archive mode", inv: invocation{args: []string{"--goroot", "/opt/go", "--mode=archive"}, goos: "linux"}},
		{name: "--goroot with the default mode", inv: invocation{args: []string{"--goroot=/opt/go"}, goos: "windows"}},
		{name: "every install flag", inv: invocation{args: []string{"-yf", "--go-version", "go1.27.5", "--unattended", "--no-elevate", "--json=false"}}, want: installed},
		{
			name: "--check with its flags", inv: invocation{args: []string{"-c", "--exit-code", "--go-version=1.28rc1", "--goroot=/opt/go", "-m", "archive"}},
			want: checked, code: ExitUpdateAvailable,
		},
		{name: "--check=false with install flags", inv: invocation{args: []string{"--check=false", "--yes"}}, want: installed},
		{name: "--version=false with install flags", inv: invocation{args: []string{"--version=false", "--yes", "--mode=archive", "--goroot=/opt/go"}}, want: installed},
		{
			name: "check with its flags", inv: invocation{args: []string{"check", "--exit-code", "--go-version", "1.27.5", "--mode=installer"}},
			want: checked, code: ExitUpdateAvailable,
		},
		{name: "check with --exit-code=false", inv: invocation{args: []string{"check", "--exit-code=false"}}, want: checked},
		{name: "--exit-code before --check", inv: invocation{args: []string{"--exit-code", "--check"}}, want: checked, code: ExitUpdateAvailable},
		{name: "global flags before a command", inv: invocation{args: []string{"-l", "en", "check"}}, want: checked},
		{name: "a value that looks like a test flag", inv: invocation{args: []string{"--goroot", "-test.x"}}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// An installation asks first, unless --yes is given; the question is declined.
			inv := tc.inv
			inv.terminal, inv.stdin, inv.feed = true, "n\n", downloads
			code, stdout, stderr := inv.run(t)
			want := cmp.Or(tc.want, "Cancelled; nothing was changed.")
			if code != tc.code || !strings.Contains(stdout, want) {
				t.Fatalf("exit code = %d, stdout = %q, stderr = %q; want %d and %q", code, stdout, stderr, tc.code, want)
			}
			// Nothing else goes to stderr: no warning and no error.
			if rest := expectedStderr.ReplaceAllString(stderr, ""); rest != "" {
				t.Errorf("stderr = %q, want only the question, the notes and the progress", stderr)
			}
		})
	}
}

// TestLinkedMetadata sets the variables that a release sets at link time. It is not parallel:
// they are package variables.
func TestLinkedMetadata(t *testing.T) {
	saved := [3]string{version, commit, date}
	t.Cleanup(func() { version, commit, date = saved[0], saved[1], saved[2] })
	version, commit, date = "v9.9.9", "abc1234", "2026-12-08T00:00:00Z"

	code, stdout, stderr := invocation{args: []string{"--version"}, buildInfo: &debug.BuildInfo{Main: debug.Module{Version: "v1.2.3"}}}.run(t)
	if code != ExitOK || stderr != "" {
		t.Fatalf("exit code = %d, stderr = %q; want 0 and nothing", code, stderr)
	}
	if want := "go-up v9.9.9\n  commit:      abc1234\n  commit date: 2026-12-08T00:00:00Z\n"; !strings.HasPrefix(stdout, want) {
		t.Fatalf("stdout = %q, want it to start with %q", stdout, want)
	}
}
