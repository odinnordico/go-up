package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"runtime/debug"
	"strings"
	"testing"

	"github.com/odinnordico/go-up/internal/detect"
	"github.com/odinnordico/go-up/internal/i18n"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
	"github.com/odinnordico/go-up/internal/verify"
)

// invocation is one run of the command line with a controlled environment.
type invocation struct {
	args         []string
	env          map[string]string
	windowsLangs []string
	// goos defaults to darwin, where every installation mode exists, and goarch to amd64.
	goos, goarch string
	buildInfo    *debug.BuildInfo
	// privileged stands for install.RunPrivileged; a run that reaches it unexpectedly fails.
	privileged func(ctx context.Context, args []string, stdout, stderr io.Writer) error
	// feed serves the release feed of go.dev; nil serves releases.
	feed http.RoundTripper
	// local is the active Go installation; when its Mode is empty, there is none.
	local detect.Result
	// targets are the installations at the paths given with --goroot; nothing is installed at a
	// path that is not listed.
	targets map[string]detect.Result
	// command is the upgrade command of a managed installation, where <version> stands for the
	// target version without its go prefix.
	command  string
	elevated bool
	// detectErr and inspectErr fail the detection of the active Go and of the one at --goroot.
	detectErr, inspectErr error
	// guard stands for install.GuardGOROOT; nil accepts every GOROOT.
	guard func(path, home string) (string, install.GOROOTState, error)

	// stdin is the input of the run, unless input is set, and terminal says whether it is a
	// terminal.
	stdin    string
	input    io.Reader
	terminal bool
	// leftovers stands for install.FindLeftovers; nil finds none.
	leftovers func(goroot string) (install.Leftovers, error)
	// preflight stands for install.Preflight; nil needs no administrator privileges.
	preflight func(install.PreflightOptions) (install.Elevation, error)
	// archive and native stand for install.InstallArchive and install.InstallNative; nil installs
	// the artifact, which must have been downloaded. sudo stands for
	// install.InstallArchiveElevated; a run that reaches it unexpectedly fails.
	archive func(context.Context, install.ArchiveOptions) (install.ArchiveResult, error)
	sudo    func(context.Context, install.ArchiveOptions, install.ElevateOptions) (install.ArchiveResult, error)
	native  func(context.Context, install.NativeOptions) (install.NativeResult, error)
	// verify stands for verify.Verifier.Verify; nil finds the new go first on PATH.
	verify func(context.Context, verify.Target) (verify.Result, error)
	// goVersions are the versions that go binaries report, by path, where "" stands for a go
	// that cannot be run; no other exists. files are the files that exist, by path; reading
	// another fails with readErr, or fs.ErrNotExist.
	goVersions map[string]string
	files      map[string]string
	readErr    error
	// msiLocation stands for detect.Detector.MSIInstallLocation; nil finds the .msi in
	// C:\Program Files\Go. homes are the home directories of the users, by name.
	msiLocation func(arch string) (string, error)
	homes       map[string]string
}

func (inv invocation) run(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	return inv.runContext(t, context.Background())
}

func (inv invocation) runContext(t *testing.T, ctx context.Context) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(ctx, inv.args, inv.system(t, &out, &errOut))
	// app.msg shows a message missing from the catalog as the error that names it.
	if output := out.String() + errOut.String(); strings.Contains(output, i18n.ErrMessageNotFound.Error()) {
		t.Errorf("%q wrote a message missing from the catalog: %q", inv.args, output)
	}
	return code, out.String(), errOut.String()
}

// system is the system of the invocation, with stdout and stderr.
func (inv invocation) system(t *testing.T, stdout, stderr io.Writer) system {
	privileged := inv.privileged
	if privileged == nil {
		privileged = func(context.Context, []string, io.Writer, io.Writer) error {
			t.Error("the privileged step ran")
			return nil
		}
	}
	var feed http.RoundTripper = releases
	if inv.feed != nil {
		feed = inv.feed
	}
	goos := cmp.Or(inv.goos, "darwin")
	stdin := inv.input
	if stdin == nil {
		stdin = strings.NewReader(inv.stdin)
	}
	local := inv.local
	if local.Mode == "" {
		local = notInstalled(goos)
	}
	guard := inv.guard
	if guard == nil {
		// As install.GuardGOROOT does: a Go root where detection finds Go, nothing elsewhere.
		guard = func(path, _ string) (string, install.GOROOTState, error) {
			if target, ok := inv.targets[path]; ok && target.Installed || local.Installed && path == local.GOROOT {
				return path, install.GOROOTRecognized, nil
			}
			return path, install.GOROOTAbsent, nil
		}
	}
	return system{
		stdout:       stdout,
		stderr:       stderr,
		getenv:       func(key string) string { return inv.env[key] },
		windowsLangs: func() ([]string, error) { return inv.windowsLangs, nil },
		goos:         goos,
		goarch:       cmp.Or(inv.goarch, "amd64"),
		readBuildInfo: func() (*debug.BuildInfo, bool) {
			return inv.buildInfo, inv.buildInfo != nil
		},
		runPrivileged: privileged,
		releases:      &upstream.Client{HTTPClient: &http.Client{Transport: feed}},
		detectGo: func(context.Context) (detect.Result, error) {
			return local, inv.detectErr
		},
		inspectGOROOT: func(_ context.Context, goroot string) (detect.Result, error) {
			target, ok := inv.targets[goroot]
			if !ok {
				target = notInstalled(goos)
				target.GOROOT = goroot
			}
			return target, inv.inspectErr
		},
		// As detect.Result.SuggestedUpgradeCmd does.
		suggestCmd: func(r detect.Result, target string) string {
			version := strings.TrimPrefix(target, "go")
			switch {
			case r.Mode != detect.ModeManaged:
				return ""
			case version == "":
				return inv.command
			}
			return strings.ReplaceAll(inv.command, "<version>", version)
		},
		elevated:    func() bool { return inv.elevated },
		guardGOROOT: guard,
		stdin:       stdin,
		terminal:    inv.terminal,
		findLeftovers: func(goroot string) (install.Leftovers, error) {
			if inv.leftovers == nil {
				return install.Leftovers{}, nil
			}
			return inv.leftovers(goroot)
		},
		preflight: func(opts install.PreflightOptions) (install.Elevation, error) {
			if inv.preflight == nil {
				return install.ElevationNone, nil
			}
			return inv.preflight(opts)
		},
		installArchive: func(ctx context.Context, opts install.ArchiveOptions) (install.ArchiveResult, error) {
			if inv.archive != nil {
				return inv.archive(ctx, opts)
			}
			return install.ArchiveResult{GOROOT: opts.GOROOT}, downloaded(opts.Artifact)
		},
		installArchiveElevated: func(ctx context.Context, opts install.ArchiveOptions, el install.ElevateOptions) (install.ArchiveResult, error) {
			if inv.sudo == nil {
				t.Error("the archive was installed through sudo")
				return install.ArchiveResult{}, nil
			}
			return inv.sudo(ctx, opts, el)
		},
		installNative: func(ctx context.Context, opts install.NativeOptions) (install.NativeResult, error) {
			if inv.native != nil {
				return inv.native(ctx, opts)
			}
			return install.NativeResult{Status: install.NativeInstalled}, downloaded(opts.Artifact)
		},
		verify: func(ctx context.Context, target verify.Target) (verify.Result, error) {
			if inv.verify != nil {
				return inv.verify(ctx, target)
			}
			if target.RebootRequired {
				return verify.Result{Status: verify.StatusRebootRequired}, nil
			}
			bin := target.GOROOT + "/bin/go"
			return verify.Result{Status: verify.StatusOK, GoBinary: bin, Version: target.Version, PathBinary: bin}, nil
		},
		goVersion: func(_ context.Context, goBinary string) (string, error) {
			version, ok := inv.goVersions[goBinary]
			switch {
			case !ok:
				return "", &fs.PathError{Op: "fork/exec", Path: goBinary, Err: fs.ErrNotExist}
			case version == "":
				return "", errors.New("exit status 2")
			}
			return version, nil
		},
		readFile: func(name string) ([]byte, error) {
			if data, ok := inv.files[name]; ok {
				return []byte(data), nil
			}
			return nil, &fs.PathError{Op: "open", Path: name, Err: cmp.Or(inv.readErr, fs.ErrNotExist)}
		},
		installerLocation: func(arch string) (string, error) {
			if inv.msiLocation != nil {
				return inv.msiLocation(arch)
			}
			return `C:\Program Files\Go`, nil
		},
		lookupHome: func(name string) (string, error) {
			if home, ok := inv.homes[name]; ok {
				return home, nil
			}
			return "", user.UnknownUserError(name)
		},
	}
}

// downloaded checks that the artifact at path is the file of the feed that it is named after,
// which holds its own name.
func downloaded(path string) error {
	data, err := os.ReadFile(path)
	if err == nil && string(data) != filepath.Base(path) {
		err = fmt.Errorf("%s holds %q", path, data)
	}
	return err
}

// notInstalled is what detection finds on goos when no Go is installed.
func notInstalled(goos string) detect.Result {
	r := detect.Result{Mode: detect.ModeNotInstalled, DefaultGOROOT: "/usr/local/go", DefaultMode: detect.ModeInstaller}
	switch goos {
	case "windows":
		r.DefaultGOROOT = `C:\Program Files\Go`
	case "linux":
		r.DefaultMode = detect.ModeArchive
	}
	return r
}

// errorDoc is the document of CLI.md §5.3.
type errorDoc struct {
	Status  string `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// decodeOne decodes out, which must hold exactly one JSON document and nothing else, into v,
// rejecting unknown and missing members.
func decodeOne(t *testing.T, out string, v any) {
	t.Helper()
	dec := jsontext.NewDecoder(strings.NewReader(out))
	value, err := dec.ReadValue()
	if err != nil {
		t.Fatalf("stdout %q is not a JSON document: %v", out, err)
	}
	// The value is valid only until the next read.
	value = value.Clone()
	if _, err := dec.ReadValue(); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout %q holds more than one JSON document (%v)", out, err)
	}
	if err := json.Unmarshal(value, v, json.RejectUnknownMembers(true)); err != nil {
		t.Fatalf("decode %s: %v", value, err)
	}
}

// TestExitCodes checks the exit statuses against CLI.md §3, on which scripts rely.
func TestExitCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		got, want int
	}{
		{name: "success", got: ExitOK, want: 0},
		{name: "error", got: ExitError, want: 1},
		{name: "update available", got: ExitUpdateAvailable, want: 2},
	}
	for _, tc := range tests {
		if tc.got != tc.want {
			t.Errorf("%s: exit status = %d, want %d", tc.name, tc.got, tc.want)
		}
	}
}

func TestLanguageSelection(t *testing.T) {
	t.Parallel()

	// A run without a command installs Go, after asking, which the tests decline.
	const (
		english = "Checking official Go releases..."
		spanish = "Consultando las versiones oficiales de Go..."
	)
	tests := []struct {
		name string
		inv  invocation
		// wantCode is the exit status; wantStdout and wantStderr are substrings of the output.
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{
			name:       "defaults to English",
			wantStdout: english,
		},
		{
			name:       "lang flag selects Spanish",
			inv:        invocation{args: []string{"--lang", "es-419"}},
			wantStdout: spanish,
		},
		{
			name:       "env fallback selects Spanish",
			inv:        invocation{env: map[string]string{"LANG": "es_MX.UTF-8"}},
			wantStdout: spanish,
		},
		{
			name:       "Spanish Windows UI without variables selects Spanish",
			inv:        invocation{windowsLangs: []string{"es-MX"}},
			wantStdout: spanish,
		},
		{
			name:       "Spanish Windows UI localizes argument errors",
			inv:        invocation{args: []string{"--lang=fr"}, windowsLangs: []string{"es-MX"}},
			wantCode:   ExitError,
			wantStderr: `Idioma no compatible "fr"`,
		},
		{
			name:       "short flag with separate value",
			inv:        invocation{args: []string{"-l", "es"}},
			wantStdout: spanish,
		},
		{
			name:       "short flag with equals value",
			inv:        invocation{args: []string{"-l=es"}},
			wantStdout: spanish,
		},
		{
			name:       "short flag with attached value",
			inv:        invocation{args: []string{"-les"}},
			wantStdout: spanish,
		},
		{
			name:       "short flag closing a boolean group",
			inv:        invocation{args: []string{"-ycfhl", "es"}},
			wantStdout: "Uso:",
		},
		{
			name:       "attached value inside a boolean group",
			inv:        invocation{args: []string{"-ylen", "--check"}, env: map[string]string{"LANG": "es_MX.UTF-8"}},
			wantCode:   ExitError,
			wantStderr: "--yes cannot be used with --check.",
		},
		{
			name:       "last language flag wins",
			inv:        invocation{args: []string{"--lang", "es", "--lang=en"}},
			wantStdout: english,
		},
		{
			name:       "overridden invalid value is not an error",
			inv:        invocation{args: []string{"--lang=fr", "-l", "es"}},
			wantStdout: spanish,
		},
		{
			name:       "double dash ends flag parsing",
			inv:        invocation{args: []string{"--", "-l", "es"}},
			wantCode:   ExitError,
			wantStderr: `Unknown command "-l".`,
		},
		{
			name:       "attached mode value is not read as language flag",
			inv:        invocation{args: []string{"-minstaller"}},
			wantStdout: english,
		},
		{
			name:       "value consumed by another flag is not read as language flag",
			inv:        invocation{args: []string{"--goroot", "--lang=es"}},
			wantStdout: english,
		},
		{
			name:       "lang flag after a subcommand",
			inv:        invocation{args: []string{"check", "-l", "es"}},
			wantStdout: "Consultando las versiones oficiales de Go...",
		},
		{
			name:       "later flag without a value keeps the language",
			inv:        invocation{args: []string{"-l", "es", "--goroot"}},
			wantCode:   ExitError,
			wantStderr: "La opción --goroot requiere un argumento.",
		},
		{
			name:       "short mode flag consumes a separate value",
			inv:        invocation{args: []string{"-m", "-l", "es"}},
			wantCode:   ExitError,
			wantStderr: `Unknown command "es".`,
		},
		{
			name:       "mode flag consumes the next argument",
			inv:        invocation{args: []string{"--mode", "--lang=es"}},
			wantCode:   ExitError,
			wantStderr: `Invalid mode "--lang=es"`,
		},
		{
			name:       "go-version flag consumes the next argument",
			inv:        invocation{args: []string{"--go-version", "--lang=es"}},
			wantCode:   ExitError,
			wantStderr: `Invalid Go version "--lang=es"`,
		},
		{
			name:       "bare equals sign is the attached value",
			inv:        invocation{args: []string{"-l=", "es"}},
			wantCode:   ExitError,
			wantStderr: `Unsupported language "="`,
		},
		{
			name:       "unknown shorthand hides the rest of its group",
			inv:        invocation{args: []string{"-xl", "es"}},
			wantCode:   ExitError,
			wantStderr: "Unknown flag: -x",
		},
		{
			name:       "positional argument is not a shorthand group",
			inv:        invocation{args: []string{"l", "es"}},
			wantCode:   ExitError,
			wantStderr: `Unknown command "l".`,
		},
		{
			name:       "invalid lang returns error",
			inv:        invocation{args: []string{"--lang=fr"}},
			wantCode:   ExitError,
			wantStderr: `Unsupported language "fr"`,
		},
		{
			name:       "empty explicit lang returns localized error",
			inv:        invocation{args: []string{"--lang", ""}, env: map[string]string{"LANG": "es_MX.UTF-8"}},
			wantCode:   ExitError,
			wantStderr: `Idioma no compatible ""`,
		},
		{
			name:       "missing lang flag value returns error",
			inv:        invocation{args: []string{"--lang"}},
			wantCode:   ExitError,
			wantStderr: "Flag --lang requires an argument.",
		},
		{
			name:       "missing short flag value in a group returns localized error",
			inv:        invocation{args: []string{"-yl"}, env: map[string]string{"LANG": "es_MX.UTF-8"}},
			wantCode:   ExitError,
			wantStderr: "La opción -l requiere un argumento.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.terminal, inv.stdin = true, "n\n"
			code, stdout, stderr := inv.run(t)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout, stderr)
			}
			if tc.wantStdout != "" && !strings.Contains(stdout, tc.wantStdout) {
				t.Fatalf("stdout = %q, want substring %q", stdout, tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr, tc.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr, tc.wantStderr)
			}
			// A declined installation asked its question on stderr, in the language of the run;
			// a run that succeeds writes nothing else there.
			prompts := map[string]string{"Cancelled; nothing was changed.": "[y/N]: ", "Operación cancelada; no se realizó ningún cambio.": "[s/N]: "}
			prompt := ""
			for line, p := range prompts {
				if strings.Contains(stdout, line) {
					prompt = p
				}
			}
			switch {
			case prompt != "" && !strings.HasSuffix(stderr, prompt):
				t.Fatalf("stderr = %q, want the question, ending in %q", stderr, prompt)
			case prompt == "" && tc.wantCode == ExitOK && stderr != "":
				t.Fatalf("stderr = %q, want nothing", stderr)
			}
			if tc.wantCode != ExitOK && stdout != "" {
				t.Fatalf("stdout = %q, want nothing", stdout)
			}
		})
	}
}

func TestPrivilegedStep(t *testing.T) {
	t.Parallel()

	type ctxKey struct{}
	ctx := context.WithValue(context.Background(), ctxKey{}, "run")
	// The arguments of the step look like go-up's own flags, including --version and --help,
	// and must reach it untouched.
	stepArgs := []string{"--kind=archive", "--artifact=/tmp/go.tar.gz", "--version=go1.27.5", "--help", "--lang=xx", "-y", "--"}

	tests := []struct {
		name       string
		err        error
		wantCode   int
		wantStderr string
	}{
		{name: "the step wrote its document", wantCode: ExitOK},
		{name: "the step could not write its document", err: errors.New("write |1: broken pipe"), wantCode: 3, wantStderr: "write |1: broken pipe\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotArgs []string
			calls := 0
			inv := invocation{
				args: append([]string{"__install"}, stepArgs...),
				env:  map[string]string{"LANG": "es_MX.UTF-8"},
				privileged: func(got context.Context, args []string, stdout, stderr io.Writer) error {
					calls++
					if got.Value(ctxKey{}) != "run" {
						t.Error("the step did not get the context of the run")
					}
					gotArgs = args
					_, _ = io.WriteString(stdout, "{}\n")
					_, _ = io.WriteString(stderr, "step output\n")
					return tc.err
				},
			}
			code, stdout, stderr := inv.runContext(t, ctx)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d", code, tc.wantCode)
			}
			if calls != 1 || strings.Join(gotArgs, "\x00") != strings.Join(stepArgs, "\x00") {
				t.Fatalf("the step ran %d times with %q, want once with %q", calls, gotArgs, stepArgs)
			}
			if stdout != "{}\n" {
				t.Fatalf("stdout = %q, want only the document of the step", stdout)
			}
			if want := "step output\n" + tc.wantStderr; stderr != want {
				t.Fatalf("stderr = %q, want %q", stderr, want)
			}
		})
	}
}

func TestPrivilegedStepOnlyAsFirstArgument(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"__installX"},
		{"__install=1"},
		{"--version", "__install"},
		{"-l", "en", "__install"},
		{"check", "__install"},
		{"--", "__install"},
	} {
		code, stdout, stderr := invocation{args: args}.run(t)
		if code != ExitError || stdout != "" || !strings.Contains(stderr, "__install") {
			t.Errorf("run(%q) = %d, stdout %q, stderr %q; want an argument error", args, code, stdout, stderr)
		}
	}
}
