package cli

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/odinnordico/go-up/internal/detect"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/verify"
)

// installDoc is the document of CLI.md §5.2.
type installDoc struct {
	Status           string `json:"status"`
	PreviousVersion  string `json:"previous_version"`
	InstalledVersion string `json:"installed_version"`
	Mode             string `json:"mode"`
	GOROOT           string `json:"goroot"`
	PathVerified     bool   `json:"path_verified"`
	PathShadowed     bool   `json:"path_shadowed"`
	ShadowBinary     string `json:"shadow_binary"`
	RebootRequired   bool   `json:"reboot_required"`
}

// digest is the SHA-256 digest of the file of the feed called name.
func digest(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])
}

// untouched is the feed of a run that must not download anything.
func untouched(t *testing.T) feed {
	f := downloads
	f.download = func(r *http.Request) (*http.Response, error) {
		t.Errorf("downloaded %s", r.URL)
		return nil, errors.New("unexpected download")
	}
	return f
}

// noPreflight stands for install.Preflight in a run that must stop before it.
func noPreflight(t *testing.T) func(install.PreflightOptions) (install.Elevation, error) {
	return func(install.PreflightOptions) (install.Elevation, error) {
		t.Error("the preflight ran")
		return install.ElevationNone, errors.New("unexpected preflight")
	}
}

// sudoWarning is the warning of a run as root through sudo.
const sudoWarning = "Warning: go-up is running as root through sudo, so it inspects root's PATH and environment instead of yours. Run go-up without sudo: it asks for administrator privileges when it needs them.\n"

// Notes of the .pkg, as they are shown on stderr.
const (
	quitNote   = "Note: go-up waits until Installer quits: quit Installer when the installation finishes.\n"
	removeNote = "Note: the macOS installer deletes /usr/local/go before it installs Go, and cannot restore it if the installation fails.\n"
)

func TestInstallJSON(t *testing.T) {
	t.Parallel()

	yes := []string{"--yes", "--json"}
	with := func(args ...string) []string { return append(append([]string{}, yes...), args...) }
	archive := func(version string) detect.Result {
		return installed("linux", "/usr/local/go", version, detect.ModeArchive)
	}
	installerGo := installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller)
	brew := managed("darwin", brewDir, "go1.27.5", "brew")
	tests := []struct {
		name string
		inv  invocation
		want installDoc
		// stderr is what the run writes there, besides the guidance of the verification, which
		// is checked when guidance is set.
		stderr, guidance string
	}{
		{
			name:   "fresh install with the .pkg",
			inv:    invocation{args: yes},
			want:   installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: "/usr/local/go", PathVerified: true},
			stderr: quitNote,
		},
		{
			name: "fresh install with the .msi",
			inv:  invocation{args: yes, goos: "windows"},
			want: installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: `C:\Program Files\Go`, PathVerified: true},
		},
		{
			name: "fresh install of an archive",
			inv:  invocation{args: yes, goos: "linux"},
			want: installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go", PathVerified: true},
		},
		{
			name: "fresh install into --goroot",
			inv:  invocation{args: with("--goroot", "/opt/go"), goos: "linux"},
			want: installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/opt/go", PathVerified: true},
		},
		{
			name: "archive upgrade",
			inv:  invocation{args: yes, goos: "linux", local: archive("go1.27.0")},
			want: installDoc{Status: "updated", PreviousVersion: "go1.27.0", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go", PathVerified: true},
		},
		{
			name:   "installer upgrade",
			inv:    invocation{args: yes, local: installerGo, goVersions: map[string]string{"/usr/local/go/bin/go": "go1.27.0"}},
			want:   installDoc{Status: "updated", PreviousVersion: "go1.27.0", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: "/usr/local/go", PathVerified: true},
			stderr: removeNote + quitNote,
		},
		{
			name: "reinstall with --force",
			inv:  invocation{args: with("--force"), goos: "linux", local: archive("go1.27.5")},
			want: installDoc{Status: "reinstalled", PreviousVersion: "go1.27.5", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go", PathVerified: true},
		},
		{
			name: "requested downgrade",
			inv:  invocation{args: with("--go-version", "1.27.5"), goos: "linux", local: archive("go1.28rc1")},
			want: installDoc{Status: "downgraded", PreviousVersion: "go1.28rc1", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go", PathVerified: true},
		},
		{
			name: "replacement of an unrecognized Go",
			inv:  invocation{args: with("--go-version", "go1.27.5"), goos: "linux", local: archive(devel)},
			want: installDoc{Status: "replaced", PreviousVersion: devel, InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go", PathVerified: true},
		},
		{
			name: "up to date",
			inv:  invocation{args: yes, goos: "linux", local: archive("go1.27.5"), feed: untouched(t), preflight: noPreflight(t)},
			want: installDoc{Status: "up_to_date", PreviousVersion: "go1.27.5", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go"},
		},
		{
			name: "newer than the latest release",
			inv:  invocation{args: with("--force"), goos: "linux", local: archive("go1.28rc1"), feed: untouched(t), preflight: noPreflight(t)},
			want: installDoc{Status: "up_to_date", PreviousVersion: "go1.28rc1", InstalledVersion: "go1.28rc1", Mode: "archive", GOROOT: "/usr/local/go"},
		},
		{
			name: "unrecognized Go without --go-version",
			inv:  invocation{args: yes, goos: "linux", local: archive(devel), feed: untouched(t), preflight: noPreflight(t)},
			want: installDoc{Status: "up_to_date", PreviousVersion: devel, InstalledVersion: devel, Mode: "archive", GOROOT: "/usr/local/go"},
		},
		{
			name: "managed Go that is up to date",
			inv:  invocation{args: yes, local: brew, command: "brew upgrade go", feed: untouched(t), preflight: noPreflight(t)},
			want: installDoc{Status: "up_to_date", PreviousVersion: "go1.27.5", InstalledVersion: "go1.27.5", Mode: "managed", GOROOT: brewDir},
		},
		{
			name: "installer cancelled",
			inv: invocation{args: yes, local: installerGo, native: func(context.Context, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{Status: install.NativeCancelled}, nil
			}},
			want:   installDoc{Status: "cancelled", PreviousVersion: "go1.27.0", InstalledVersion: "go1.27.0", Mode: "installer", GOROOT: "/usr/local/go"},
			stderr: removeNote + quitNote,
		},
		{
			name: "restart required",
			inv: invocation{args: yes, goos: "windows", native: func(context.Context, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{Status: install.NativeInstalled, RebootRequired: true}, nil
			}},
			want:     installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: `C:\Program Files\Go`, RebootRequired: true},
			guidance: "but Windows must restart to finish the installation.",
		},
		{
			name: "go shadowed on PATH",
			inv: invocation{args: yes, goos: "linux", verify: func(_ context.Context, target verify.Target) (verify.Result, error) {
				return verify.Result{Status: verify.StatusShadowed, GoBinary: target.GOROOT + "/bin/go", PathBinary: "/usr/bin/go", PathVersion: "go1.26.0"}, nil
			}},
			want:     installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go", PathShadowed: true, ShadowBinary: "/usr/bin/go"},
			guidance: "Warning: Go was installed to /usr/local/go/bin/go, but 'go' on your PATH resolves to /usr/bin/go (go1.26.0).\n",
		},
		{
			name: "go missing from PATH",
			inv: invocation{args: yes, goos: "linux", verify: func(_ context.Context, target verify.Target) (verify.Result, error) {
				return verify.Result{Status: verify.StatusPathMissing, GoBinary: target.GOROOT + "/bin/go"}, nil
			}},
			want:     installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "archive", GOROOT: "/usr/local/go"},
			guidance: "Warning: Go was installed to /usr/local/go/bin/go, but 'go' was not found on your PATH.\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			if inv.feed == nil {
				inv.feed = downloads
			}
			code, stdout, stderr := inv.run(t)
			if code != ExitOK {
				t.Fatalf("exit code = %d, want 0 (stdout %q, stderr %q)", code, stdout, stderr)
			}
			var doc installDoc
			decodeOne(t, stdout, &doc)
			if doc != tc.want {
				t.Errorf("document = %+v\nwant %+v", doc, tc.want)
			}
			if !strings.HasPrefix(stderr, tc.stderr) || !strings.Contains(stderr, tc.guidance) || tc.guidance == "" && stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q and the guidance %q", stderr, tc.stderr, tc.guidance)
			}
		})
	}
}

func TestInstallText(t *testing.T) {
	t.Parallel()

	sudo := func(_ context.Context, opts install.ArchiveOptions, el install.ElevateOptions) (install.ArchiveResult, error) {
		want := install.ElevateOptions{Elevation: install.ElevationSudo, SHA256: digest("go1.27.5.linux-amd64.tar.gz")}
		if el != want || opts.GOROOT != "/usr/local/go" || opts.Version != "go1.27.5" || opts.Format != install.ArchiveFormatTarGz {
			return install.ArchiveResult{}, fmt.Errorf("install through sudo with %+v and %+v", opts, el)
		}
		return install.ArchiveResult{GOROOT: opts.GOROOT}, downloaded(opts.Artifact)
	}
	needsSudo := func(install.PreflightOptions) (install.Elevation, error) { return install.ElevationSudo, nil }
	upgrade := invocation{
		goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive),
		terminal: true, preflight: needsSudo, sudo: sudo,
	}
	tests := []struct {
		name string
		inv  invocation
		// stdout is the whole output, and stderr what it starts with: the question.
		stdout, stderr string
		// progress is in stderr when it is not empty.
		progress string
	}{
		{
			name: "archive upgrade (Scenario A)",
			inv:  merge(upgrade, invocation{stdin: "y\n"}),
			stdout: `Checking official Go releases...
Installed Go: go1.27.0 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)
Artifact:     go1.27.5.linux-amd64.tar.gz (0.0 MiB)

Verifying SHA-256 checksum... OK
Administrator privileges are required to write to /usr/local. Running the install step with sudo.
Backing up /usr/local/go and installing go1.27.5...
` + "Verified: \n" + `Cleaning up temporary files...
Go updated successfully to go1.27.5.
`,
			stderr:   "Update Go from go1.27.0 to go1.27.5? [y/N]: ",
			progress: "Downloading go1.27.5.linux-amd64.tar.gz... 100%",
		},
		{
			name: "archive upgrade in Spanish (Scenario A)",
			inv:  merge(upgrade, invocation{args: []string{"--lang", "es-419"}, stdin: "s\n"}),
			stdout: `Consultando las versiones oficiales de Go...
Go instalado:   go1.27.0 (/usr/local/go, modo: archivo)
Última versión: go1.27.5 (linux/amd64)
Paquete:        go1.27.5.linux-amd64.tar.gz (0.0 MiB)

Verificando suma SHA-256... Correcto
Se requieren privilegios de administrador para escribir en /usr/local. El paso de instalación se ejecutará con sudo.
Respaldando /usr/local/go e instalando go1.27.5...
` + "Verificado: \n" + `Eliminando archivos temporales...
Go se actualizó correctamente a go1.27.5.
`,
			stderr:   "¿Desea actualizar Go de go1.27.0 a go1.27.5? [s/N]: ",
			progress: "Descargando go1.27.5.linux-amd64.tar.gz... 100%",
		},
		{
			name: "fresh install (Scenario B)",
			inv:  invocation{goos: "windows", terminal: true, stdin: "y\n"},
			stdout: `Checking official Go releases...
No existing Go installation was found on this system.
Latest Go: go1.27.5 (windows/amd64)
Mode:      installer (go1.27.5.windows-amd64.msi, 0.0 MiB)

Verifying SHA-256 checksum... OK
Running the Go installer go1.27.5.windows-amd64.msi...
` + "Verified: \n" + `Cleaning up temporary files...
Go go1.27.5 installed successfully in C:\Program Files\Go.
`,
			stderr:   "Install Go go1.27.5? [y/N]: ",
			progress: "Downloading go1.27.5.windows-amd64.msi... 100%",
		},
		{
			name: "fresh install in Spanish (Scenario B)",
			inv:  invocation{args: []string{"-l", "es"}, goos: "windows", terminal: true, stdin: "sí\n"},
			stdout: `Consultando las versiones oficiales de Go...
No se encontró una instalación previa de Go en este sistema.
Última versión: go1.27.5 (windows/amd64)
Modo:           instalador (go1.27.5.windows-amd64.msi, 0.0 MiB)

Verificando suma SHA-256... Correcto
Ejecutando el instalador de Go go1.27.5.windows-amd64.msi...
` + "Verificado: \n" + `Eliminando archivos temporales...
Go go1.27.5 se instaló correctamente en C:\Program Files\Go.
`,
			stderr:   "¿Desea instalar Go go1.27.5? [s/N]: ",
			progress: "Descargando go1.27.5.windows-amd64.msi... 100%",
		},
		{
			name: "fresh archive install with --yes",
			inv:  invocation{args: []string{"-y", "--goroot", "/opt/go"}, goos: "linux"},
			stdout: `Checking official Go releases...
No Go installation was found in /opt/go.
Latest Go: go1.27.5 (linux/amd64)
Mode:      archive (go1.27.5.linux-amd64.tar.gz, 0.0 MiB)

Verifying SHA-256 checksum... OK
Installing go1.27.5 in /opt/go...
` + "Verified: \n" + `Cleaning up temporary files...
Go go1.27.5 installed successfully in /opt/go.
`,
			progress: "Downloading go1.27.5.linux-amd64.tar.gz... 100%",
		},
		{
			name: "up to date",
			inv:  invocation{goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive), preflight: noPreflight(t)},
			stdout: `Checking official Go releases...
Installed Go: go1.27.5 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)

Go is up to date.
`,
		},
		{
			name: "declined",
			inv:  merge(upgrade, invocation{stdin: "n\n", feed: untouched(t)}),
			stdout: `Checking official Go releases...
Installed Go: go1.27.0 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)
Artifact:     go1.27.5.linux-amd64.tar.gz (0.0 MiB)

Cancelled; nothing was changed.
`,
			stderr: "Update Go from go1.27.0 to go1.27.5? [y/N]: ",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			if inv.feed == nil {
				inv.feed = downloads
			}
			code, stdout, stderr := inv.run(t)
			if code != ExitOK || stdout != tc.stdout {
				t.Fatalf("exit code = %d, stdout:\n%s\nwant 0 and\n%s\n(stderr %q)", code, stdout, tc.stdout, stderr)
			}
			if !strings.HasPrefix(stderr, tc.stderr) || !strings.Contains(stderr, tc.progress) || tc.progress == "" && stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q then the progress %q", stderr, tc.stderr, tc.progress)
			}
		})
	}
}

// progressLine is a line of the progress of a download.
var progressLine = regexp.MustCompile(`(Downloading|Descargando) \S+\.\.\. \d+% \([^)]*\)\n`)

// merge is base with the arguments, input and feed of other.
func merge(base, other invocation) invocation {
	base.args, base.stdin = other.args, other.stdin
	if other.feed != nil {
		base.feed = other.feed
	}
	return base
}

// failingInput fails every read with err.
type failingInput struct{ err error }

func (f failingInput) Read([]byte) (int, error) { return 0, f.err }

// blockingInput cancels the run when the answer is read, as Ctrl+C at the question does, and
// then blocks until done is closed.
type blockingInput struct {
	cancel context.CancelFunc
	done   <-chan struct{}
}

func (b blockingInput) Read([]byte) (int, error) {
	b.cancel()
	<-b.done
	return 0, io.EOF
}

func TestInstallConfirmation(t *testing.T) {
	t.Parallel()

	const (
		question  = "Install Go go1.27.5? [y/N]: "
		installed = "Go go1.27.5 installed successfully in /usr/local/go.\n"
		cancelled = "Cancelled; nothing was changed.\n"
		required  = "Confirmation is required to change Go, but it cannot be asked for with --json or when standard input is not a terminal; run go-up with --yes to proceed.\n"
	)
	tests := []struct {
		name string
		inv  invocation
		// reader, when set, is stdin; inv.stdin is then ignored.
		reader io.Reader
		code   int
		// last is the end of stdout, and stderr the whole of it.
		last, stderr string
	}{
		{name: "yes", inv: invocation{stdin: "y\n", terminal: true}, last: installed, stderr: question},
		{name: "yes in Spanish", inv: invocation{args: []string{"-l", "es"}, stdin: "Sí\n", terminal: true}, last: "Go go1.27.5 se instaló correctamente en /usr/local/go.\n", stderr: "¿Desea instalar Go go1.27.5? [s/N]: "},
		{name: "an invalid answer, then yes", inv: invocation{stdin: "maybe\nyes\n", terminal: true}, last: installed, stderr: question + "Please answer yes (y) or no (n).\n" + question},
		{name: "no", inv: invocation{stdin: "n\n", terminal: true, feed: untouched(t)}, last: cancelled, stderr: question},
		{name: "Enter", inv: invocation{stdin: "\n", terminal: true, feed: untouched(t)}, last: cancelled, stderr: question},
		{name: "end of the input", inv: invocation{terminal: true, feed: untouched(t)}, last: cancelled, stderr: question + "\n"},
		{name: "end of the input after an answer without a newline", inv: invocation{stdin: "y", terminal: true}, last: installed, stderr: question},
		{name: "--yes", inv: invocation{args: []string{"--yes"}}, last: installed},
		{
			name: "no terminal", inv: invocation{feed: untouched(t)},
			code: ExitError, last: "Mode:      archive (go1.27.5.linux-amd64.tar.gz, 0.0 MiB)\n\n", stderr: required,
		},
		{
			name: "unreadable input", inv: invocation{terminal: true, feed: untouched(t)},
			reader: failingInput{&fs.PathError{Op: "read", Path: "/dev/stdin", Err: errors.New("input/output error")}},
			code:   ExitError, last: "\n", stderr: question + "\nA local file operation failed: read /dev/stdin: input/output error\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.goos, inv.input = "linux", tc.reader
			if inv.feed == nil {
				inv.feed = downloads
			}
			code, stdout, stderr := inv.run(t)
			stderr = progressLine.ReplaceAllString(stderr, "")
			if code != tc.code || !strings.HasSuffix(stdout, tc.last) || stderr != tc.stderr {
				t.Errorf("exit code = %d, stdout = %q, stderr = %q; want %d, %q at the end and %q", code, stdout, stderr, tc.code, tc.last, tc.stderr)
			}
		})
	}

	t.Run("--json", func(t *testing.T) {
		t.Parallel()
		code, stdout, stderr := invocation{args: []string{"--json"}, goos: "linux", terminal: true, stdin: "y\n", feed: untouched(t)}.run(t)
		var doc errorDoc
		decodeOne(t, stdout, &doc)
		if code != ExitError || doc != (errorDoc{Status: "error", Code: "confirmation_required", Message: strings.TrimSuffix(required, "\n")}) || stderr != "" {
			t.Errorf("exit code = %d, document = %+v, stderr = %q; want confirmation_required", code, doc, stderr)
		}
	})

	t.Run("signal at the question", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		done := make(chan struct{})
		t.Cleanup(func() { close(done) })
		inv := invocation{goos: "linux", terminal: true, feed: untouched(t), input: blockingInput{cancel: cancel, done: done}}
		code, _, stderr := inv.runContext(t, ctx)
		if code != ExitError || stderr != question+"\nInterrupted.\n" {
			t.Errorf("exit code = %d, stderr = %q; want interrupted on a line of its own", code, stderr)
		}
	})
}

func TestInstallPrompts(t *testing.T) {
	t.Parallel()

	archive := func(version string) detect.Result {
		return installed("linux", "/usr/local/go", version, detect.ModeArchive)
	}
	tests := []struct {
		name string
		inv  invocation
		// en and es are the questions in English and Spanish.
		en, es string
	}{
		{name: "install", en: "Install Go go1.27.5?", es: "¿Desea instalar Go go1.27.5?"},
		{name: "upgrade", inv: invocation{local: archive("go1.27.0")}, en: "Update Go from go1.27.0 to go1.27.5?", es: "¿Desea actualizar Go de go1.27.0 a go1.27.5?"},
		{
			name: "downgrade (Scenario E)", inv: invocation{args: []string{"--go-version", "1.27.5"}, local: archive("go1.28rc1")},
			en: "Downgrade Go from go1.28rc1 to go1.27.5?", es: "¿Desea cambiar Go de go1.28rc1 a la versión anterior go1.27.5?",
		},
		{
			name: "replace (Scenario F)", inv: invocation{args: []string{"--go-version", "1.27.5"}, local: archive("devel go1.28-abc1234")},
			en: "Replace unrecognized Go (devel go1.28-abc1234) with go1.27.5?", es: "¿Desea reemplazar Go no reconocido (devel go1.28-abc1234) por go1.27.5?",
		},
		{
			name: "replace a Go whose version cannot be read", inv: invocation{args: []string{"--go-version", "1.27.5"}, local: archive("")},
			en: "Replace unrecognized Go (unknown version) with go1.27.5?", es: "¿Desea reemplazar Go no reconocido (versión desconocida) por go1.27.5?",
		},
		{name: "reinstall", inv: invocation{args: []string{"-f"}, local: archive("go1.27.5")}, en: "Reinstall Go go1.27.5?", es: "¿Desea reinstalar Go go1.27.5?"},
	}

	for _, tc := range tests {
		for _, lang := range []string{"en", "es"} {
			t.Run(tc.name+"/"+lang, func(t *testing.T) {
				t.Parallel()
				inv := tc.inv
				inv.args = append([]string{"--lang", lang}, inv.args...)
				inv.goos, inv.terminal, inv.feed = "linux", true, untouched(t)
				want := tc.en + " [y/N]: \n"
				if lang == "es" {
					want = tc.es + " [s/N]: \n"
				}
				// The input ends without an answer, which is no.
				if code, _, stderr := inv.run(t); code != ExitOK || stderr != want {
					t.Errorf("exit code = %d, stderr = %q; want 0 and %q", code, stderr, want)
				}
			})
		}
	}
}

func TestInstallManaged(t *testing.T) {
	t.Parallel()

	brew := managed("darwin", brewDir, "go1.26.0", "brew")
	brew.GoBinary = "/opt/homebrew/bin/go"
	asdf := managed("linux", asdfDir, "go1.27.0", "asdf")
	const asdfCommand = "asdf install golang <version> && asdf set --home golang <version>"
	tests := []struct {
		name string
		inv  invocation
		want string
	}{
		{
			name: "package manager (Scenario C)",
			inv:  invocation{local: brew, command: "brew upgrade go"},
			want: `Detected Go installed via brew (/opt/homebrew/bin/go).
go-up does not modify an installation that another tool manages. To update Go, run:
  brew upgrade go

To manage Go with go-up instead, first remove the Go that brew installed.`,
		},
		{
			name: "package manager in Spanish (Scenario C)",
			inv:  invocation{args: []string{"--lang=es-419"}, local: brew, command: "brew upgrade go"},
			want: `Se detectó que Go fue instalado mediante brew (/opt/homebrew/bin/go).
go-up no modifica instalaciones que administra otra herramienta. Para actualizar Go, ejecute:
  brew upgrade go

Si prefiere administrar Go con go-up, primero elimine el Go que instaló brew.`,
		},
		{
			name: "no flag overrides the guard",
			inv:  invocation{args: []string{"--force", "--yes", "--no-elevate", "--mode=installer", "--silent"}, local: brew, command: "brew upgrade go", terminal: true, stdin: "y\n"},
			want: `Detected Go installed via brew (/opt/homebrew/bin/go).
go-up does not modify an installation that another tool manages. To update Go, run:
  brew upgrade go

To manage Go with go-up instead, first remove the Go that brew installed.`,
		},
		{
			name: "package manager and a requested version",
			inv:  invocation{args: []string{"--go-version", "1.27.5"}, local: brew, command: "brew upgrade go"},
			want: `Detected Go installed via brew (/opt/homebrew/bin/go).
go-up does not modify an installation that another tool manages; use brew to change it.

To manage Go with go-up instead, first remove the Go that brew installed.`,
		},
		{
			name: "version manager and a requested downgrade",
			inv:  invocation{args: []string{"--go-version", "1.26.9"}, goos: "linux", local: asdf, command: asdfCommand},
			want: `Detected Go installed via asdf (/home/u/.asdf/installs/golang/1.26.0/go/bin/go).
go-up does not modify an installation that another tool manages. To get Go go1.26.9, run:
  asdf install golang 1.26.9 && asdf set --home golang 1.26.9

To manage Go with go-up instead, first remove the Go that asdf installed.`,
		},
		{
			name: "--goroot while a manager owns the active Go",
			inv:  invocation{args: []string{"--goroot", "/opt/go"}, goos: "linux", local: asdf, command: asdfCommand},
			want: `Detected Go installed via asdf (/home/u/.asdf/installs/golang/1.26.0/go/bin/go).
go-up does not modify an installation that another tool manages. To update Go, run:
  asdf install golang 1.27.5 && asdf set --home golang 1.27.5

To manage Go with go-up instead, first remove the Go that asdf installed.`,
		},
	}

	for _, tc := range tests {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%v", tc.name, asJSON), func(t *testing.T) {
				t.Parallel()
				inv := tc.inv
				inv.feed, inv.preflight = untouched(t), noPreflight(t)
				if asJSON {
					inv.args = append(inv.args, "--json")
				}
				code, stdout, stderr := inv.run(t)
				if code != ExitError {
					t.Fatalf("exit code = %d, want 1 (stdout %q, stderr %q)", code, stdout, stderr)
				}
				if !asJSON {
					if !strings.HasSuffix(stderr, tc.want+"\n") {
						t.Errorf("stderr = %q, want it to end with %q", stderr, tc.want)
					}
					return
				}
				var doc errorDoc
				decodeOne(t, stdout, &doc)
				if doc.Code != "package_manager_managed" || doc.Message != tc.want || stderr != "" {
					t.Errorf("document = %+v, stderr = %q; want package_manager_managed with %q", doc, stderr, tc.want)
				}
			})
		}
	}
}

func TestInstallElevation(t *testing.T) {
	t.Parallel()

	linuxGo := installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive)
	// expect stands for a preflight that must be asked about want, and answers el and err.
	expect := func(t *testing.T, want install.PreflightOptions, el install.Elevation, err error) func(install.PreflightOptions) (install.Elevation, error) {
		return func(got install.PreflightOptions) (install.Elevation, error) {
			if got != want {
				t.Errorf("preflight options = %+v, want %+v", got, want)
			}
			return el, err
		}
	}
	archiveAt := func(goroot string, noElevate, terminal bool) install.PreflightOptions {
		return install.PreflightOptions{Kind: install.KindArchive, GOROOT: goroot, NoElevate: noElevate, Terminal: terminal}
	}
	notWritable := func(path string) error {
		return &install.ElevationError{Reason: install.ElevationGOROOTNotWritable, Path: path, Err: fs.ErrPermission}
	}
	sudoFailed := &install.ElevationError{Reason: install.ElevationSudoFailed, Err: &install.InstallerExitError{Program: "sudo", Code: 1}}

	refused := []struct {
		name string
		inv  invocation
		// preflight is what the preflight is asked and answers.
		preflight func(t *testing.T) func(install.PreflightOptions) (install.Elevation, error)
		code      string
		want      string
	}{
		{
			name: "--no-elevate",
			inv:  invocation{args: []string{"--no-elevate"}, goos: "linux", local: linuxGo},
			preflight: func(t *testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return expect(t, archiveAt("/usr/local/go", true, false), install.ElevationNone, notWritable("/usr/local"))
			},
			code: "elevation_required",
			want: "Administrator privileges are required to change /usr/local, and --no-elevate does not allow sudo. Run go-up without --no-elevate, or choose a GOROOT you can change with --goroot.",
		},
		{
			name: "default archive target on Windows",
			inv:  invocation{args: []string{"--mode=archive"}, goos: "windows", env: map[string]string{"LOCALAPPDATA": `C:\Users\Ana María\AppData\Local`}},
			preflight: func(t *testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return expect(t, archiveAt(`C:\Program Files\Go`, false, false), install.ElevationNone, notWritable(`C:\Program Files`))
			},
			code: "elevation_required",
			want: `Administrator privileges are required to change C:\Program Files, and go-up does not elevate itself on Windows. Run go-up from a terminal opened as administrator, or install Go into a folder you can change with --goroot (for example, --goroot "C:\Users\Ana María\AppData\Local\Programs\Go").`,
		},
		{
			name: "default archive target on Windows without LOCALAPPDATA",
			inv:  invocation{args: []string{"--mode=archive"}, goos: "windows"},
			preflight: func(t *testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return expect(t, archiveAt(`C:\Program Files\Go`, false, false), install.ElevationNone, notWritable(`C:\Program Files`))
			},
			code: "elevation_required",
			want: `Administrator privileges are required to change C:\Program Files, and go-up does not elevate itself on Windows. Run go-up from a terminal opened as administrator, or install Go into a folder you can change with --goroot (for example, --goroot %LOCALAPPDATA%\Programs\Go).`,
		},
		{
			name: "silent .msi without administrator privileges",
			inv:  invocation{args: []string{"--silent"}, goos: "windows"},
			preflight: func(t *testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return expect(t, install.PreflightOptions{Kind: install.KindMSI, Silent: true}, install.ElevationNone, &install.ElevationError{Reason: install.ElevationSilentMSI})
			},
			code: "elevation_required",
			want: "A silent installation of the .msi requires administrator privileges. Run go-up from a terminal opened as administrator, or without --silent so that the installer asks for consent.",
		},
		{
			name: "silent .pkg with --no-elevate",
			inv:  invocation{args: []string{"--unattended", "--no-elevate"}},
			preflight: func(t *testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return expect(t, install.PreflightOptions{Kind: install.KindPkg, Silent: true, NoElevate: true}, install.ElevationNone, &install.ElevationError{Reason: install.ElevationSilentPkg})
			},
			code: "elevation_required",
			want: "A silent installation of the .pkg requires administrator privileges, and --no-elevate does not allow sudo. Run go-up without --no-elevate, or without --silent to use the Installer app.",
		},
		{
			name: "another reason",
			inv:  invocation{goos: "linux"},
			preflight: func(*testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return func(install.PreflightOptions) (install.Elevation, error) {
					return install.ElevationNone, &install.ElevationError{Reason: "new_reason"}
				}
			},
			code: "elevation_required",
			want: "Administrator privileges are required: new_reason",
		},
		{
			name: "parent that root refuses",
			inv:  invocation{goos: "linux", local: linuxGo},
			preflight: func(*testing.T) func(install.PreflightOptions) (install.Elevation, error) {
				return func(install.PreflightOptions) (install.Elevation, error) {
					return install.ElevationNone, fmt.Errorf("%w: /usr is writable by others", install.ErrUnsafeGOROOT)
				}
			},
			code: "unsafe_goroot",
			want: "The target directory must be absent, empty or a Go installation: /usr is writable by others",
		},
	}
	for _, tc := range refused {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.args = append(inv.args, "--yes", "--json")
			inv.feed, inv.preflight = untouched(t), tc.preflight(t)
			code, stdout, stderr := inv.run(t)
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != tc.want || stderr != "" {
				t.Errorf("exit code = %d, document = %+v, stderr = %q; want %s with %q", code, doc, stderr, tc.code, tc.want)
			}
		})
	}

	sudoNotice := "Administrator privileges are required to write to /usr/local. Running the install step with sudo.\n"
	elevated := []struct {
		name string
		inv  invocation
		// preflight answers el to the options it must be asked about.
		want install.PreflightOptions
		el   install.Elevation
		// code is the error, if any, and stderr what the run writes there.
		code, message, stderr string
	}{
		{
			name: "sudo on a terminal",
			inv: invocation{goos: "linux", local: linuxGo, terminal: true, sudo: func(_ context.Context, opts install.ArchiveOptions, el install.ElevateOptions) (install.ArchiveResult, error) {
				if el.Elevation != install.ElevationSudo || el.SHA256 != digest("go1.27.5.linux-amd64.tar.gz") {
					return install.ArchiveResult{}, fmt.Errorf("elevation %+v", el)
				}
				return install.ArchiveResult{GOROOT: opts.GOROOT}, nil
			}},
			want: archiveAt("/usr/local/go", false, true), el: install.ElevationSudo, stderr: sudoNotice,
		},
		{
			name: "sudo -n without a terminal",
			inv: invocation{goos: "linux", local: linuxGo, sudo: func(_ context.Context, opts install.ArchiveOptions, el install.ElevateOptions) (install.ArchiveResult, error) {
				if el.Elevation != install.ElevationSudoNonInteractive {
					return install.ArchiveResult{}, fmt.Errorf("elevation %+v", el)
				}
				return install.ArchiveResult{GOROOT: opts.GOROOT}, nil
			}},
			want: archiveAt("/usr/local/go", false, false), el: install.ElevationSudoNonInteractive, stderr: sudoNotice,
		},
		{
			name: "sudo that did not run the step",
			inv: invocation{goos: "linux", local: linuxGo, sudo: func(context.Context, install.ArchiveOptions, install.ElevateOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{}, sudoFailed
			}},
			want: archiveAt("/usr/local/go", false, false), el: install.ElevationSudoNonInteractive, stderr: sudoNotice,
			code: "elevation_required", message: "Administrator privileges are required, but sudo did not run the install step; its own message above says why: sudo exited with status 1",
		},
		{
			name: "silent .pkg through sudo",
			inv: invocation{args: []string{"--silent"}, native: func(_ context.Context, opts install.NativeOptions) (install.NativeResult, error) {
				if opts.Elevation != install.ElevationSudo || !opts.Silent || opts.SHA256 != digest("go1.27.5.darwin-amd64.pkg") {
					return install.NativeResult{}, fmt.Errorf("native options %+v", opts)
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			}},
			want: install.PreflightOptions{Kind: install.KindPkg, Silent: true}, el: install.ElevationSudo,
			stderr: "Administrator privileges are required to run the installer silently. Running the install step with sudo.\n",
		},
		{
			name: "--silent ignored in the archive mode",
			inv:  invocation{args: []string{"--silent"}, goos: "linux"},
			want: archiveAt("/usr/local/go", false, false),
		},
		{
			name: "--unattended ignored with --goroot",
			inv:  invocation{args: []string{"--unattended", "--goroot", "/opt/go"}},
			want: archiveAt("/opt/go", false, false),
		},
	}
	for _, tc := range elevated {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.args = append(inv.args, "--yes", "--json")
			inv.feed, inv.preflight = downloads, expect(t, tc.want, tc.el, nil)
			code, stdout, stderr := inv.run(t)
			if stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.stderr)
			}
			if tc.code == "" {
				var doc installDoc
				decodeOne(t, stdout, &doc)
				if code != ExitOK || doc.Status != "installed" && doc.Status != "updated" {
					t.Errorf("exit code = %d, document = %+v; want an installation", code, doc)
				}
				return
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != tc.message {
				t.Errorf("exit code = %d, document = %+v; want %s with %q", code, doc, tc.code, tc.message)
			}
		})
	}
}

// TestInstallMSILocation checks that the .msi is verified, and reported, where Windows
// Installer says that it installed Go: the user can choose another folder in the installer.
func TestInstallMSILocation(t *testing.T) {
	t.Parallel()

	const expected = `C:\Program Files\Go`
	cancelled := func(context.Context, install.NativeOptions) (install.NativeResult, error) {
		return install.NativeResult{Status: install.NativeCancelled}, nil
	}
	tests := []struct {
		name string
		inv  invocation
		// location stands for the query; it must not be made when it is nil.
		location func(arch string) (string, error)
		// goroot is where Go is reported and verified; stderr is what the run writes there.
		goroot, status, stderr string
		code, message          string
	}{
		{
			name: "folder chosen in the installer", goroot: `D:\Tools\Go`, status: "installed",
			location: func(arch string) (string, error) {
				if arch != "amd64" {
					return "", fmt.Errorf("asked for %s", arch)
				}
				return `D:\Tools\Go`, nil
			},
		},
		{
			name: "installer of another architecture", inv: invocation{goarch: "arm64"}, goroot: `C:\Go`, status: "installed",
			location: func(arch string) (string, error) {
				if arch != "arm64" {
					return "", fmt.Errorf("asked for %s", arch)
				}
				return `C:\Go`, nil
			},
		},
		{
			name: "upgrade of a Go installed elsewhere", goroot: `E:\Go`, status: "updated",
			inv:      invocation{local: installed("windows", `E:\Go`, "go1.27.0", detect.ModeInstaller)},
			location: func(string) (string, error) { return `E:\Go`, nil },
		},
		{
			name: "no location recorded", goroot: expected, status: "installed",
			location: func(string) (string, error) { return "", nil },
			stderr:   "Warning: Windows Installer does not say where it installed Go, so go-up checks C:\\Program Files\\Go, where Go was expected.\n",
		},
		{
			name: "query that fails", goroot: expected, status: "installed",
			location: func(string) (string, error) { return "", errors.New("access denied") },
			stderr:   "Warning: Could not ask Windows Installer where it installed Go, so go-up checks C:\\Program Files\\Go, where Go was expected: access denied\n",
		},
		{
			name: "restart required", goroot: `D:\Go`, status: "installed",
			inv: invocation{native: func(context.Context, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{Status: install.NativeInstalled, RebootRequired: true}, nil
			}},
			location: func(string) (string, error) { return `D:\Go`, nil },
		},
		{name: "cancelled installer (1602)", inv: invocation{native: cancelled}, goroot: expected, status: "cancelled"},
		{
			name: "failed installer",
			inv: invocation{native: func(context.Context, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{}, fmt.Errorf("%w: %w", install.ErrInstallFailed, &install.InstallerExitError{Program: "msiexec", Code: 1603})
			}},
			code: "install_failed", message: "The installation failed: msiexec exited with status 1603",
		},
		{
			name: "interrupted once installed",
			inv: invocation{native: func(context.Context, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{Status: install.NativeInstalled, Signal: os.Interrupt}, nil
			}},
			location: func(string) (string, error) { return `D:\Go`, nil },
			code:     "interrupted", message: "Interrupted after Go go1.27.5 was installed in D:\\Go; the check of PATH was skipped. Run 'go version' to see which Go your PATH finds.",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.args, inv.goos, inv.feed = []string{"--yes", "--json"}, "windows", downloads
			inv.msiLocation = tc.location
			if tc.location == nil {
				inv.msiLocation = func(string) (string, error) {
					t.Error("Windows Installer was asked where Go is")
					return "", nil
				}
			}
			var verified string
			inv.verify = func(_ context.Context, target verify.Target) (verify.Result, error) {
				verified = target.GOROOT
				return verify.Result{Status: verify.StatusOK}, nil
			}
			code, stdout, stderr := inv.run(t)
			if stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.stderr)
			}
			if tc.code != "" {
				var doc errorDoc
				decodeOne(t, stdout, &doc)
				if code != ExitError || doc.Code != tc.code || doc.Message != tc.message {
					t.Errorf("exit code = %d, document = %+v; want %s with %q", code, doc, tc.code, tc.message)
				}
				return
			}
			var doc installDoc
			decodeOne(t, stdout, &doc)
			if code != ExitOK || doc.Status != tc.status || doc.GOROOT != tc.goroot || tc.status != "cancelled" && verified != tc.goroot {
				t.Errorf("exit code = %d, document = %+v, verified %q; want %s in %s", code, doc, verified, tc.status, tc.goroot)
			}
		})
	}

	// The line of the outcome names the folder too.
	inv := invocation{args: []string{"--yes"}, goos: "windows", feed: downloads, msiLocation: func(string) (string, error) { return `D:\Tools\Go`, nil }}
	if code, stdout, _ := inv.run(t); code != ExitOK || !strings.HasSuffix(stdout, "Go go1.27.5 installed successfully in D:\\Tools\\Go.\n") {
		t.Errorf("exit code = %d, stdout = %q; want the folder chosen in the installer", code, stdout)
	}
}

// TestInstallerElsewhere checks --mode=installer over an archive installation in another
// location: it stays, and what go-up does depends on the Go in the installer's location.
func TestInstallerElsewhere(t *testing.T) {
	t.Parallel()

	const (
		programFiles = `C:\Program Files\Go`
		warning      = "Warning: The archive installation in C:\\go stays: the official installer puts Go in C:\\Program Files\\Go, and the Go in C:\\go may come first on your PATH.\n"
	)
	archive := installed("windows", `C:\go`, "go1.27.0", detect.ModeArchive)
	unresolved := installed("windows", "", "go1.27.0", detect.ModeArchive)
	unresolved.GoBinary = `C:\tools\go\bin\go.exe`
	noVersion := notInstalled("windows")
	noVersion.GOROOT, noVersion.Warnings = programFiles, []detect.Warning{{Code: detect.WarnNoVersionFile, Detail: programFiles}}
	msi := func(version string) map[string]detect.Result {
		return map[string]detect.Result{programFiles: installed("windows", programFiles, version, detect.ModeInstaller)}
	}
	tests := []struct {
		name    string
		inv     invocation
		want    installDoc
		check   checkDoc
		warning string
	}{
		{
			name:    "nothing in the installer's location",
			inv:     invocation{local: archive},
			want:    installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: programFiles, PathVerified: true},
			check:   checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, DetectedMode: "not_installed", GOROOT: programFiles},
			warning: warning,
		},
		{
			name:    "older Go in the installer's location",
			inv:     invocation{local: archive, targets: msi("go1.26.0")},
			want:    installDoc{Status: "updated", PreviousVersion: "go1.26.0", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: programFiles, PathVerified: true},
			check:   checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, DetectedMode: "installer", GOROOT: programFiles, GoBinary: programFiles + `\bin\go.exe`},
			warning: warning,
		},
		{
			name:    "the target in the installer's location, reinstalled",
			inv:     invocation{args: []string{"--force"}, local: archive, targets: msi("go1.27.5")},
			want:    installDoc{Status: "reinstalled", PreviousVersion: "go1.27.5", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: programFiles, PathVerified: true},
			check:   checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "reinstall", DetectedMode: "installer", GOROOT: programFiles, GoBinary: programFiles + `\bin\go.exe`},
			warning: warning,
		},
		{
			// An archive whose GOROOT is unknown is named by its go.
			name:    "archive whose GOROOT is unknown",
			inv:     invocation{local: unresolved},
			want:    installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: programFiles, PathVerified: true},
			check:   checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, DetectedMode: "not_installed", GOROOT: programFiles},
			warning: "Warning: The archive installation in C:\\tools\\go\\bin\\go.exe stays: the official installer puts Go in C:\\Program Files\\Go, and the Go in C:\\tools\\go\\bin\\go.exe may come first on your PATH.\n",
		},
		{
			// What the inspection of the installer's location finds is reported too.
			name:    "folder without a Go in the installer's location",
			inv:     invocation{local: archive, targets: map[string]detect.Result{programFiles: noVersion}},
			want:    installDoc{Status: "installed", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: programFiles, PathVerified: true},
			check:   checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, DetectedMode: "not_installed", GOROOT: programFiles},
			warning: warning + "Warning: C:\\Program Files\\Go has no VERSION file, so it may not be a Go installation.\n",
		},
		{
			// The archive is where the installer puts Go: the installer replaces it.
			name:  "archive in the installer's location",
			inv:   invocation{local: installed("windows", programFiles, "go1.27.0", detect.ModeArchive)},
			want:  installDoc{Status: "updated", PreviousVersion: "go1.27.0", InstalledVersion: "go1.27.5", Mode: "installer", GOROOT: programFiles, PathVerified: true},
			check: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, DetectedMode: "archive", GOROOT: programFiles, GoBinary: programFiles + `\bin\go.exe`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.goos, inv.feed = "windows", downloads
			inv.args = append([]string{"--yes", "--json", "--mode=installer"}, tc.inv.args...)
			code, stdout, stderr := inv.run(t)
			var doc installDoc
			decodeOne(t, stdout, &doc)
			if code != ExitOK || doc != tc.want || stderr != tc.warning {
				t.Errorf("exit code = %d, document = %+v, stderr = %q\nwant %+v and %q", code, doc, stderr, tc.want, tc.warning)
			}

			inv.feed = nil
			inv.args = append([]string{"check", "--json", "--mode=installer"}, tc.inv.args...)
			if slices.Contains(tc.inv.args, "--force") {
				// --force is an install flag; check reports the reinstallation without it.
				inv.args = []string{"check", "--json", "--mode=installer", "--go-version", "1.27.5"}
				tc.check.Action, tc.check.UpdateAvailable = "none", false
			}
			code, stdout, stderr = inv.run(t)
			var report checkDoc
			decodeOne(t, stdout, &report)
			want := tc.check
			want.OS, want.Arch = "windows", "amd64"
			if want.Action != "none" {
				want.Artifact = file("go1.27.5.windows-amd64.msi", "installer", msiSize)
			}
			if code != ExitOK || !equalCheck(report, want) || stderr != tc.warning {
				t.Errorf("check: exit code = %d, document = %+v, stderr = %q\nwant %+v and %q", code, report, stderr, want, tc.warning)
			}
		})
	}

	t.Run("text", func(t *testing.T) {
		t.Parallel()
		inv := invocation{args: []string{"check", "--mode=installer"}, goos: "windows", local: archive}
		code, stdout, stderr := inv.run(t)
		if want := "No Go installation was found in C:\\Program Files\\Go.\n"; code != ExitOK || !strings.Contains(stdout, want) || stderr != warning {
			t.Errorf("exit code = %d, stdout = %q, stderr = %q; want %q", code, stdout, stderr, want)
		}
	})

	t.Run("interrupted while the installer's location is inspected", func(t *testing.T) {
		t.Parallel()
		inv := invocation{args: []string{"--yes", "--json", "--mode=installer"}, goos: "windows", local: archive, inspectErr: context.Canceled, feed: untouched(t), preflight: noPreflight(t)}
		code, stdout, stderr := inv.run(t)
		var doc errorDoc
		decodeOne(t, stdout, &doc)
		if code != ExitError || doc.Code != "interrupted" || stderr != warning {
			t.Errorf("exit code = %d, document = %+v, stderr = %q; want interrupted after the warning", code, doc, stderr)
		}
	})

	t.Run("managed Go in the installer's location", func(t *testing.T) {
		t.Parallel()
		inv := invocation{args: []string{"--yes", "--json", "--mode=installer"}, goos: "windows", local: archive, command: "scoop update go",
			targets: map[string]detect.Result{programFiles: managed("windows", programFiles, "go1.26.0", "scoop")}, feed: untouched(t), preflight: noPreflight(t)}
		code, stdout, _ := inv.run(t)
		var doc errorDoc
		decodeOne(t, stdout, &doc)
		if code != ExitError || doc.Code != "package_manager_managed" {
			t.Errorf("exit code = %d, document = %+v; want package_manager_managed", code, doc)
		}
	})
}

func TestUserHome(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		goos     string
		elevated bool
		env      map[string]string
		want     string
	}{
		{name: "root through sudo", goos: "linux", elevated: true, env: map[string]string{"SUDO_USER": "ana"}, want: "/home/ana"},
		{name: "root through sudo on macOS", goos: "darwin", elevated: true, env: map[string]string{"SUDO_USER": "ana"}, want: "/home/ana"},
		{name: "not root", goos: "linux", env: map[string]string{"SUDO_USER": "ana"}},
		{name: "root without sudo", goos: "linux", elevated: true},
		{name: "user that does not exist", goos: "linux", elevated: true, env: map[string]string{"SUDO_USER": "nobody-here"}},
		{name: "administrator on Windows", goos: "windows", elevated: true, env: map[string]string{"SUDO_USER": "ana"}},
	}
	for _, tc := range tests {
		inv := invocation{goos: tc.goos, elevated: tc.elevated, env: tc.env, homes: map[string]string{"ana": "/home/ana"}}
		a := &app{sys: inv.system(t, io.Discard, io.Discard)}
		if got := a.userHome(); got != tc.want {
			t.Errorf("%s: userHome = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestInstallNative(t *testing.T) {
	t.Parallel()

	installerGo := installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller)
	tests := []struct {
		name string
		inv  invocation
		// native stands for install.InstallNative, which may cancel the run.
		native func(ctx context.Context, cancel context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error)
		// kept says that the workspace must still exist after the run.
		kept bool
		// code is the error, if any, and stderr what the run writes there.
		code, message, stderr string
	}{
		{
			name: "interrupted .pkg",
			native: func(ctx context.Context, cancel context.CancelFunc, _ install.NativeOptions) (install.NativeResult, error) {
				cancel()
				return install.NativeResult{KeepArtifact: true, Notes: []install.NativeNote{install.NotePkgQuitInstaller}}, ctx.Err()
			},
			kept: true, code: "interrupted", message: "Interrupted.",
			stderr: quitNote + "Warning: The installer may still be reading its file, so the temporary folder was kept: {{.Dir}}. Delete it once the installer has finished.\n",
		},
		{
			name: "interrupted .msi",
			inv:  invocation{goos: "windows"},
			native: func(ctx context.Context, cancel context.CancelFunc, _ install.NativeOptions) (install.NativeResult, error) {
				cancel()
				return install.NativeResult{KeepArtifact: true}, ctx.Err()
			},
			kept: true, code: "interrupted", message: "Interrupted.",
			stderr: "Warning: The installer may still be reading its file, so the temporary folder was kept: {{.Dir}}. Delete it once the installer has finished.\n",
		},
		{
			name: "interrupted .msi on a private copy",
			inv:  invocation{goos: "windows"},
			native: func(ctx context.Context, cancel context.CancelFunc, _ install.NativeOptions) (install.NativeResult, error) {
				cancel()
				warning := install.ArchiveWarning{Code: install.ArchiveWarnPrivilegedTemp, Detail: `C:\Windows\Temp\go-up-msi-1`}
				return install.NativeResult{Warnings: []install.ArchiveWarning{warning}}, ctx.Err()
			},
			code: "interrupted", message: "Interrupted.",
			stderr: `Warning: A private folder with a copy of the installer could not be deleted: C:\Windows\Temp\go-up-msi-1. Only an administrator can delete it.` + "\n",
		},
		{
			name: "installed version before and after the .pkg",
			inv:  invocation{local: installerGo, goVersions: map[string]string{"/usr/local/go/bin/go": "go1.27.0"}},
			native: func(ctx context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if v, err := opts.InstalledVersion(ctx); v != "go1.27.0" || err != nil || opts.Reinstall || opts.Version != "go1.27.5" || opts.Kind != install.KindPkg {
					return install.NativeResult{}, fmt.Errorf("native options %+v, installed version %q, %v", opts, v, err)
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			stderr: removeNote + quitNote,
		},
		{
			name: "no Go where the .pkg installs",
			native: func(ctx context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if v, err := opts.InstalledVersion(ctx); v != "" || err != nil {
					return install.NativeResult{}, fmt.Errorf("installed version %q, %v", v, err)
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			stderr: quitNote,
		},
		{
			// A go built for another architecture, for example, still has its VERSION file.
			name: "Go that cannot run where the .pkg installs",
			inv: invocation{local: installerGo, goVersions: map[string]string{"/usr/local/go/bin/go": ""},
				files: map[string]string{"/usr/local/go/VERSION": "go1.27.0\ntime 2026-11-01T00:00:00Z\n"}},
			native: func(ctx context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if v, err := opts.InstalledVersion(ctx); v != "go1.27.0" || err != nil {
					return install.NativeResult{}, fmt.Errorf("installed version %q, %v", v, err)
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			stderr: removeNote + quitNote,
		},
		{
			name: "Go that cannot run and has no version where the .pkg installs",
			inv:  invocation{local: installerGo, goVersions: map[string]string{"/usr/local/go/bin/go": ""}, files: map[string]string{"/usr/local/go/VERSION": " \n"}},
			native: func(ctx context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if v, err := opts.InstalledVersion(ctx); v != "" || err == nil || err.Error() != "exit status 2" {
					return install.NativeResult{}, fmt.Errorf("installed version %q, %v", v, err)
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			stderr: removeNote + quitNote,
		},
		{
			// The error is go's: the VERSION file only stands in for a go that cannot run.
			name: "Go whose VERSION cannot be read where the .pkg installs",
			inv:  invocation{readErr: fs.ErrPermission},
			native: func(ctx context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if v, err := opts.InstalledVersion(ctx); v != "" || !errors.Is(err, fs.ErrNotExist) {
					return install.NativeResult{}, fmt.Errorf("installed version %q, %v", v, err)
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			stderr: quitNote,
		},
		{
			// Silent and unattended are the same.
			name: "unattended .pkg",
			inv:  invocation{args: []string{"--unattended"}},
			native: func(_ context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if !opts.Silent {
					return install.NativeResult{}, errors.New("the .pkg runs through Installer")
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
		},
		{
			name: "reinstall with the .pkg",
			inv:  invocation{args: []string{"-f"}, local: installed("darwin", "/usr/local/go", "go1.27.5", detect.ModeInstaller), goVersions: map[string]string{"/usr/local/go/bin/go": "go1.27.5"}},
			native: func(_ context.Context, _ context.CancelFunc, opts install.NativeOptions) (install.NativeResult, error) {
				if !opts.Reinstall {
					return install.NativeResult{}, errors.New("not a reinstall")
				}
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			stderr: removeNote + quitNote + "Note: Installer does not report whether a reinstallation was cancelled, so go-up reports it as reinstalled.\n",
		},
		{
			name: "installer that ended as the run was interrupted",
			inv:  invocation{goos: "windows"},
			native: func(_ context.Context, cancel context.CancelFunc, _ install.NativeOptions) (install.NativeResult, error) {
				cancel()
				return install.NativeResult{Status: install.NativeInstalled}, nil
			},
			code: "interrupted", message: `Interrupted after Go go1.27.5 was installed in C:\Program Files\Go; the check of PATH was skipped. Run 'go version' to see which Go your PATH finds.`,
		},
		{
			name: "installer that failed as the run was interrupted",
			inv:  invocation{goos: "windows"},
			native: func(_ context.Context, cancel context.CancelFunc, _ install.NativeOptions) (install.NativeResult, error) {
				cancel()
				return install.NativeResult{}, fmt.Errorf("%w: %w", install.ErrInstallFailed, &install.InstallerExitError{Program: "msiexec", Code: 1603})
			},
			code: "interrupted", message: "Interrupted while Go was being installed: msiexec exited with status 1603",
		},
		{
			name: "signal held by a silent .pkg",
			inv:  invocation{args: []string{"--silent"}},
			native: func(context.Context, context.CancelFunc, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{Status: install.NativeInstalled, Signal: syscall.SIGINT}, nil
			},
			code: "interrupted", message: "Interrupted after Go go1.27.5 was installed in /usr/local/go; the check of PATH was skipped. Run 'go version' to see which Go your PATH finds.",
		},
		{
			name: "failed installer",
			inv:  invocation{goos: "windows"},
			native: func(context.Context, context.CancelFunc, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{}, fmt.Errorf("%w: %w", install.ErrInstallFailed, &install.InstallerExitError{Program: "msiexec", Code: 1603})
			},
			code: "install_failed", message: "The installation failed: msiexec exited with status 1603",
		},
		{
			name: "silent .msi refused by the installer",
			inv:  invocation{args: []string{"--silent"}, goos: "windows"},
			native: func(context.Context, context.CancelFunc, install.NativeOptions) (install.NativeResult, error) {
				return install.NativeResult{}, &install.ElevationError{Reason: install.ElevationSilentMSI}
			},
			code: "elevation_required", message: "A silent installation of the .msi requires administrator privileges. Run go-up from a terminal opened as administrator, or without --silent so that the installer asks for consent.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var dir string
			inv := tc.inv
			inv.args = append(inv.args, "--yes", "--json")
			inv.feed = downloads
			inv.native = func(ctx context.Context, opts install.NativeOptions) (install.NativeResult, error) {
				dir = filepath.Dir(opts.Artifact)
				if err := downloaded(opts.Artifact); err != nil {
					return install.NativeResult{}, err
				}
				return tc.native(ctx, cancel, opts)
			}
			code, stdout, stderr := inv.runContext(t, ctx)
			if _, err := os.Stat(dir); tc.kept != (err == nil) {
				t.Errorf("the workspace %s: %v; want it kept: %v", dir, err, tc.kept)
			}
			// Whatever the run did, the test leaves no workspace behind.
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			if want := strings.ReplaceAll(tc.stderr, "{{.Dir}}", dir); stderr != want {
				t.Errorf("stderr = %q, want %q", stderr, want)
			}
			if tc.code == "" {
				var doc installDoc
				decodeOne(t, stdout, &doc)
				if code != ExitOK || doc.Status == "" {
					t.Errorf("exit code = %d, document = %+v; want an installation", code, doc)
				}
				return
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != tc.message {
				t.Errorf("exit code = %d, document = %+v; want %s with %q", code, doc, tc.code, tc.message)
			}
		})
	}
}

func TestInstallArchive(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	goroot := filepath.Join(dir, "go")
	if err := os.Mkdir(goroot, 0o755); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, ".go-up-backup-go+123")
	restore, occupied := install.RestoreCommand(backup, goroot)
	restoreLine := "The previous installation is kept in " + backup + ". To restore it, run:\n  " + restore
	if occupied {
		t.Fatalf("RestoreCommand(%q, %q) finds %s occupied", backup, goroot, goroot)
	}
	// A partly removed tree is in the way of the backup.
	partial := filepath.Join(dir, "partial", "go")
	if err := os.MkdirAll(filepath.Join(partial, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	partialRestore, occupied := install.RestoreCommand(backup, partial)
	if !occupied {
		t.Fatalf("RestoreCommand(%q, %q) does not find %s occupied", backup, partial, partial)
	}
	target := installed("linux", goroot, "go1.27.0", detect.ModeArchive)
	// Run as root through sudo, go-up installs for the user who ran sudo, whose home directory
	// the guard refuses too.
	guardForAna := func(path, home string) (string, install.GOROOTState, error) {
		if home != "/home/ana" {
			return "", 0, fmt.Errorf("%w: guarded without the home directory of ana", install.ErrUnsafeGOROOT)
		}
		return path, install.GOROOTRecognized, nil
	}
	archiveForAna := func(_ context.Context, _ context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
		if opts.Home != "/home/ana" {
			return install.ArchiveResult{}, fmt.Errorf("archive options %+v", opts)
		}
		return install.ArchiveResult{GOROOT: opts.GOROOT}, nil
	}
	rollbackFailed := fmt.Errorf("%w: move %s back to %s: permission denied; the previous installation is kept at %s; the reason was: %w: it reports \"go1.26.0\", want \"go1.27.5\"",
		install.ErrRollbackFailed, backup, goroot, backup, install.ErrVerificationFailed)

	tests := []struct {
		name string
		inv  invocation
		// archive stands for install.InstallArchive, which may cancel the run.
		archive func(ctx context.Context, cancel context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error)
		// code is the error, if any, and stderr what the run writes there.
		code, message, stderr string
	}{
		{
			name: "options of the installation",
			inv:  invocation{local: target},
			archive: func(_ context.Context, _ context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				// The home directory of the process is the guard's own concern.
				if opts.Format != install.ArchiveFormatTarGz || opts.GOROOT != goroot || opts.Home != "" || opts.Version != "go1.27.5" || opts.RunGoVersion == nil {
					return install.ArchiveResult{}, fmt.Errorf("archive options %+v", opts)
				}
				return install.ArchiveResult{GOROOT: goroot}, nil
			},
		},
		{
			name:    "home directory of the user of sudo",
			inv:     invocation{local: target, elevated: true, env: map[string]string{"SUDO_USER": "ana"}, homes: map[string]string{"ana": "/home/ana"}, guard: guardForAna},
			archive: archiveForAna,
			stderr:  sudoWarning,
		},
		{
			name: "home directory of the user of sudo, with --goroot",
			inv: invocation{args: []string{"--goroot", goroot}, targets: map[string]detect.Result{goroot: target},
				elevated: true, env: map[string]string{"SUDO_USER": "ana"}, homes: map[string]string{"ana": "/home/ana"}, guard: guardForAna},
			archive: archiveForAna,
			stderr:  sudoWarning,
		},
		{
			name: "zip on Windows",
			inv:  invocation{args: []string{"--goroot", `C:\go`}, goos: "windows"},
			archive: func(_ context.Context, _ context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				if opts.Format != install.ArchiveFormatZip || opts.GOROOT != `C:\go` {
					return install.ArchiveResult{}, fmt.Errorf("archive options %+v", opts)
				}
				return install.ArchiveResult{GOROOT: opts.GOROOT}, nil
			},
		},
		{
			// The installation resolves a GOROOT that is a link: the backups are next to the
			// directory it leads to.
			name: "warnings",
			inv:  invocation{local: installed("linux", filepath.Join(dir, "link"), "go1.27.0", detect.ModeArchive)},
			archive: func(context.Context, context.CancelFunc, install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{GOROOT: goroot, Warnings: []install.ArchiveWarning{
					{Code: install.ArchiveWarnLeftoverBackup, Detail: backup},
					{Code: install.ArchiveWarnLeftoverStaging, Detail: "/usr/local/.go-up-staging-go+1"},
					{Code: install.ArchiveWarnStagingNotRemoved, Detail: "/usr/local/.go-up-staging-go+2"},
					{Code: install.ArchiveWarnBackupNotRemoved, Detail: "/usr/local/.go-up-backup-go+3"},
				}}, nil
			},
			stderr: "Warning: A backup from an interrupted run of go-up was found: " + backup + ". It may hold an earlier Go installation and is never deleted automatically. Delete it when you no longer need it, or, to put it back, move " + goroot + " away and run:\n  " + restore + "\n" +
				"Warning: A temporary folder from an interrupted run of go-up was found: /usr/local/.go-up-staging-go+1. It holds nothing of value and can be deleted.\n" +
				"Warning: A temporary folder of the installation could not be deleted: /usr/local/.go-up-staging-go+2. It can be deleted.\n" +
				"Warning: Go was installed, but the backup of the previous installation could not be deleted: /usr/local/.go-up-backup-go+3. Delete it when you no longer need it.\n",
		},
		{
			name: "failed installation",
			inv:  invocation{local: target},
			archive: func(context.Context, context.CancelFunc, install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{}, fmt.Errorf("%w: %w: extract go/../x: invalid name", install.ErrInstallFailed, install.ErrInvalidArchive)
			},
			code: "install_failed", message: "The installation failed: archive is malformed, unsafe or too large: extract go/../x: invalid name",
		},
		{
			name: "failed verification, rolled back",
			inv:  invocation{local: target},
			archive: func(context.Context, context.CancelFunc, install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{GOROOT: goroot}, fmt.Errorf("%w: it reports \"go1.26.0\", want \"go1.27.5\"", install.ErrVerificationFailed)
			},
			code: "verification_failed", message: `The installed Go does not report the target version: it reports "go1.26.0", want "go1.27.5"`,
		},
		{
			name: "failed rollback",
			inv:  invocation{local: target},
			archive: func(context.Context, context.CancelFunc, install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{GOROOT: goroot, BackupPath: backup}, rollbackFailed
			},
			code:    "rollback_failed",
			message: "The previous Go installation could not be restored: " + strings.TrimPrefix(rollbackFailed.Error(), install.ErrRollbackFailed.Error()+": ") + "\n" + restoreLine,
		},
		{
			name: "failed rollback over a partly removed tree",
			inv:  invocation{local: installed("linux", partial, "go1.27.0", detect.ModeArchive)},
			archive: func(context.Context, context.CancelFunc, install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{GOROOT: partial, BackupPath: backup}, fmt.Errorf("%w: remove the new tree at %s: busy", install.ErrRollbackFailed, partial)
			},
			code: "rollback_failed",
			message: "The previous Go installation could not be restored: remove the new tree at " + partial + ": busy\n" +
				"The previous installation is kept in " + backup + ". Check what is in " + partial + " and move or delete it, then restore the previous installation with:\n  " + partialRestore,
		},
		{
			name: "failed rollback without a backup",
			inv:  invocation{local: target},
			archive: func(context.Context, context.CancelFunc, install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{GOROOT: goroot}, fmt.Errorf("%w: remove the new tree: busy; the reason was: %w", install.ErrRollbackFailed, install.ErrVerificationFailed)
			},
			code: "rollback_failed", message: "The previous Go installation could not be restored: remove the new tree: busy; the reason was: installed go does not report the target version",
		},
		{
			name: "signal held during the swap",
			inv:  invocation{local: target},
			archive: func(_ context.Context, cancel context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				cancel()
				return install.ArchiveResult{GOROOT: opts.GOROOT, Signal: syscall.SIGTERM}, nil
			},
			code: "interrupted", message: "Interrupted after Go go1.27.5 was installed in " + goroot + "; the check of PATH was skipped. Run 'go version' to see which Go your PATH finds.",
		},
		{
			name: "signal held during the swap, before the context ends",
			inv:  invocation{local: target},
			archive: func(_ context.Context, _ context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				return install.ArchiveResult{GOROOT: opts.GOROOT, Signal: syscall.SIGHUP}, nil
			},
			code: "interrupted", message: "Interrupted after Go go1.27.5 was installed in " + goroot + "; the check of PATH was skipped. Run 'go version' to see which Go your PATH finds.",
		},
		{
			name: "signal that failed the verification",
			inv:  invocation{local: target},
			archive: func(_ context.Context, cancel context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				cancel()
				return install.ArchiveResult{GOROOT: opts.GOROOT, Signal: syscall.SIGINT}, fmt.Errorf("%w: signal: interrupt", install.ErrVerificationFailed)
			},
			code: "interrupted", message: "Interrupted while Go was being installed: signal: interrupt",
		},
		{
			name: "signal and a failed rollback",
			inv:  invocation{local: target},
			archive: func(_ context.Context, cancel context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				cancel()
				return install.ArchiveResult{GOROOT: opts.GOROOT, BackupPath: backup, Signal: syscall.SIGINT}, rollbackFailed
			},
			code:    "rollback_failed",
			message: "The previous Go installation could not be restored: " + strings.TrimPrefix(rollbackFailed.Error(), install.ErrRollbackFailed.Error()+": ") + "\n" + restoreLine,
		},
		{
			name: "signal and a failed rollback without a backup",
			inv:  invocation{local: target},
			archive: func(_ context.Context, cancel context.CancelFunc, opts install.ArchiveOptions) (install.ArchiveResult, error) {
				cancel()
				return install.ArchiveResult{GOROOT: opts.GOROOT, Signal: syscall.SIGINT}, fmt.Errorf("%w: remove the new tree: busy", install.ErrRollbackFailed)
			},
			code: "rollback_failed", message: "The previous Go installation could not be restored: remove the new tree: busy",
		},
		{
			name: "signal before the swap",
			inv:  invocation{local: target},
			archive: func(ctx context.Context, cancel context.CancelFunc, _ install.ArchiveOptions) (install.ArchiveResult, error) {
				cancel()
				return install.ArchiveResult{}, fmt.Errorf("extract: %w", ctx.Err())
			},
			code: "interrupted", message: "Interrupted.",
		},
		{
			name: "leftover backup and no GOROOT",
			inv: invocation{local: target, leftovers: func(string) (install.Leftovers, error) {
				return install.Leftovers{Backups: []string{backup}}, fmt.Errorf("%w: %s", install.ErrLeftoverBackup, backup)
			}, feed: untouched(t), preflight: noPreflight(t)},
			code: "leftover_backup", message: "GOROOT is missing and a backup from an interrupted run exists: " + backup + "\n" + restoreLine,
		},
		{
			name: "leftovers that cannot be read",
			inv: invocation{local: target, leftovers: func(string) (install.Leftovers, error) {
				return install.Leftovers{}, fmt.Errorf("%w: read %s: permission denied", install.ErrInstallFailed, dir)
			}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			inv := tc.inv
			inv.args = append(inv.args, "--yes", "--json")
			inv.goos = cmp.Or(inv.goos, "linux")
			if inv.feed == nil {
				inv.feed = downloads
			}
			if tc.archive != nil {
				inv.archive = func(ctx context.Context, opts install.ArchiveOptions) (install.ArchiveResult, error) {
					if err := downloaded(opts.Artifact); err != nil {
						return install.ArchiveResult{}, err
					}
					return tc.archive(ctx, cancel, opts)
				}
			}
			code, stdout, stderr := inv.runContext(t, ctx)
			if stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.stderr)
			}
			if tc.code == "" {
				var doc installDoc
				decodeOne(t, stdout, &doc)
				if code != ExitOK || doc.Status == "" {
					t.Errorf("exit code = %d, document = %+v; want an installation", code, doc)
				}
				return
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != tc.message {
				t.Errorf("exit code = %d, document = %+v\nwant %s with %q", code, doc, tc.code, tc.message)
			}
		})
	}
}

func TestInstallDownload(t *testing.T) {
	t.Parallel()

	corrupt := downloads
	corrupt.download = func(r *http.Request) (*http.Response, error) {
		name := filepath.Base(r.URL.Path)
		return respond(r, http.StatusOK, strings.Repeat("x", len(name))), nil
	}
	offline := downloads
	offline.download = func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused")
	}
	tests := []struct {
		name string
		feed feed
		// code is the error and message what it starts with.
		code, message string
	}{
		{name: "checksum mismatch", feed: corrupt, code: "checksum_mismatch", message: "The downloaded file does not match the size or SHA-256 checksum published on go.dev: "},
		{name: "network", feed: offline, code: "network", message: "Could not reach go.dev or download the file: "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: []string{"--yes", "--json"}, goos: "linux", feed: tc.feed}.run(t)
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || !strings.HasPrefix(doc.Message, tc.message) || stderr != "" {
				t.Errorf("exit code = %d, document = %+v, stderr = %q; want %s", code, doc, stderr, tc.code)
			}
		})
	}
}

// useTempDir makes dir the temporary directory of the process for the rest of the test, which
// therefore cannot run in parallel.
func useTempDir(t *testing.T, dir string) {
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	t.Setenv("TEMP", dir)
}

// TestInstallWorkspace checks that the temporary directory of the download is removed whatever
// happens to the run. It is not parallel: it changes the temporary directory of the process.
func TestInstallWorkspace(t *testing.T) {
	tests := []struct {
		name string
		inv  invocation
		// cancel cancels the run when the file is requested, as a signal does.
		cancel bool
		code   int
	}{
		{name: "installed", inv: invocation{}},
		{name: "interrupted during the download", inv: invocation{}, cancel: true, code: ExitError},
		{name: "failed installation", inv: invocation{archive: func(context.Context, install.ArchiveOptions) (install.ArchiveResult, error) {
			return install.ArchiveResult{}, install.ErrInstallFailed
		}}, code: ExitError},
		{name: "failed verification", inv: invocation{verify: func(context.Context, verify.Target) (verify.Result, error) {
			return verify.Result{}, verify.ErrVerificationFailed
		}}, code: ExitError},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			useTempDir(t, tmp)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f := downloads
			if tc.cancel {
				f.download = func(r *http.Request) (*http.Response, error) {
					cancel()
					return nil, r.Context().Err()
				}
			}
			inv := tc.inv
			inv.args, inv.goos, inv.feed = []string{"--yes", "--json"}, "linux", f
			code, stdout, _ := inv.runContext(t, ctx)
			if code != tc.code {
				t.Errorf("exit code = %d, want %d (stdout %q)", code, tc.code, stdout)
			}
			if tc.cancel {
				var doc errorDoc
				decodeOne(t, stdout, &doc)
				if doc.Code != "interrupted" {
					t.Errorf("document = %+v, want interrupted", doc)
				}
			}
			if entries, err := os.ReadDir(tmp); err != nil || len(entries) != 0 {
				t.Errorf("the temporary directory holds %v (%v), want nothing", entries, err)
			}
		})
	}

	t.Run("no temporary directory", func(t *testing.T) {
		useTempDir(t, filepath.Join(t.TempDir(), "missing"))
		code, stdout, _ := invocation{args: []string{"--yes", "--json"}, goos: "linux", feed: untouched(t)}.run(t)
		var doc errorDoc
		decodeOne(t, stdout, &doc)
		if code != ExitError || doc.Code != "filesystem_error" {
			t.Errorf("exit code = %d, document = %+v; want filesystem_error", code, doc)
		}
	})
}

func TestInstallVerification(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// goos is linux unless it is set.
		goos   string
		verify func(ctx context.Context, cancel context.CancelFunc, target verify.Target) (verify.Result, error)
		// code is the error, if any, with its message, and stderr what the run writes there.
		code, message, stderr string
	}{
		{
			name: "target of the verification of the installer",
			goos: "windows",
			verify: func(_ context.Context, _ context.CancelFunc, target verify.Target) (verify.Result, error) {
				if target != (verify.Target{GOROOT: `C:\Program Files\Go`, Version: "go1.27.5", Installer: true}) {
					return verify.Result{}, fmt.Errorf("target %+v", target)
				}
				return verify.Result{Status: verify.StatusOK}, nil
			},
		},
		{
			name: "target of the verification",
			verify: func(_ context.Context, _ context.CancelFunc, target verify.Target) (verify.Result, error) {
				if target != (verify.Target{GOROOT: "/usr/local/go", Version: "go1.27.5"}) {
					return verify.Result{}, fmt.Errorf("target %+v", target)
				}
				return verify.Result{Status: verify.StatusOK}, nil
			},
		},
		{
			name: "warnings",
			verify: func(context.Context, context.CancelFunc, verify.Target) (verify.Result, error) {
				return verify.Result{Status: verify.StatusShadowed, GoBinary: "/usr/local/go/bin/go", PathBinary: "./go", Warnings: []verify.Warning{
					{Code: verify.WarnLookPathFailed, Detail: "PATH is too long"},
					{Code: verify.WarnShadowVersionUnreadable, Detail: "exit status 2"},
					{Code: verify.WarnRelativePathEntry, Detail: "./go"},
				}}, nil
			},
			stderr: "Warning: Could not look up 'go' on your PATH, so the result of the check may be wrong: PATH is too long\n" +
				"Warning: The version of the 'go' on your PATH could not be read: exit status 2\n" +
				"Warning: Go was installed to /usr/local/go/bin/go, but 'go' on your PATH resolves to ./go, whose version could not be read.\nEnsure  appears before  in your PATH.\n",
		},
		{
			name: "failed verification",
			verify: func(context.Context, context.CancelFunc, verify.Target) (verify.Result, error) {
				return verify.Result{}, fmt.Errorf("%w: it reports go1.26.0", verify.ErrVerificationFailed)
			},
			code: "verification_failed", message: "The installed Go does not report the target version: it reports go1.26.0",
		},
		{
			name: "signal during the verification",
			verify: func(ctx context.Context, cancel context.CancelFunc, _ verify.Target) (verify.Result, error) {
				cancel()
				return verify.Result{}, ctx.Err()
			},
			code: "interrupted", message: "Interrupted after Go go1.27.5 was installed in /usr/local/go; the check of PATH was skipped. Run 'go version' to see which Go your PATH finds.",
		},
		{
			name: "status without guidance",
			verify: func(context.Context, context.CancelFunc, verify.Target) (verify.Result, error) {
				return verify.Result{Status: "unknown"}, nil
			},
			code: "internal_error", message: `An unexpected error occurred: verify: no guidance for status "unknown"`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			inv := invocation{args: []string{"--yes", "--json"}, goos: cmp.Or(tc.goos, "linux"), feed: downloads}
			inv.verify = func(ctx context.Context, target verify.Target) (verify.Result, error) {
				return tc.verify(ctx, cancel, target)
			}
			code, stdout, stderr := inv.runContext(t, ctx)
			if stderr != tc.stderr {
				t.Errorf("stderr = %q, want %q", stderr, tc.stderr)
			}
			if tc.code == "" {
				var doc installDoc
				decodeOne(t, stdout, &doc)
				if code != ExitOK || doc.Status != "installed" {
					t.Errorf("exit code = %d, document = %+v; want installed", code, doc)
				}
				return
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != tc.message {
				t.Errorf("exit code = %d, document = %+v; want %s with %q", code, doc, tc.code, tc.message)
			}
		})
	}
}

// TestInstallGuard checks that the GOROOT an archive replaces is guarded before go.dev is
// queried, as the one given with --goroot is.
func TestInstallGuard(t *testing.T) {
	t.Parallel()

	refuse := func(path, _ string) (string, install.GOROOTState, error) {
		return "", 0, fmt.Errorf("%w: %s: it is a source checkout", install.ErrUnsafeGOROOT, path)
	}
	unresolved := installed("linux", "", "go1.27.0", detect.ModeArchive)
	unresolved.GoBinary = "/home/u/bin/go"
	tests := []struct {
		name          string
		inv           invocation
		code, message string
	}{
		{
			name: "detected archive", inv: invocation{goos: "linux", local: installed("linux", "/home/u/go", "go1.27.0", detect.ModeArchive), guard: refuse},
			code: "unsafe_goroot", message: "The target directory must be absent, empty or a Go installation: /home/u/go: it is a source checkout",
		},
		{
			name: "fresh archive install", inv: invocation{goos: "linux", guard: refuse},
			code: "unsafe_goroot", message: "The target directory must be absent, empty or a Go installation: /usr/local/go: it is a source checkout",
		},
		{
			name: "archive whose GOROOT is unknown", inv: invocation{goos: "linux", local: unresolved},
			code: "unsafe_goroot", message: "The GOROOT of the installed Go could not be determined, so go-up cannot install over it; choose the target with --goroot.",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.args, inv.feed = []string{"--yes", "--json"}, feed{err: errors.New("offline")}
			code, stdout, stderr := inv.run(t)
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != tc.message || stderr != "" {
				t.Errorf("exit code = %d, document = %+v, stderr = %q; want %s with %q", code, doc, stderr, tc.code, tc.message)
			}
		})
	}

	// The .pkg deletes /usr/local/go, so the check guards it too. The .msi keeps its own
	// records of its files, in a location of its own, which is not guarded.
	installers := []struct {
		name string
		inv  invocation
		code string
	}{
		{name: ".pkg", inv: invocation{args: []string{"--yes", "--json"}}, code: "unsafe_goroot"},
		{name: ".pkg checked", inv: invocation{args: []string{"check", "--json"}}, code: "unsafe_goroot"},
		{name: ".pkg over an archive in /usr/local/go", inv: invocation{args: []string{"--yes", "--json", "--mode=installer"}, local: installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeArchive)}, code: "unsafe_goroot"},
		{name: ".msi", inv: invocation{args: []string{"--yes", "--json"}, goos: "windows"}},
	}
	for _, tc := range installers {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.guard, inv.feed = refuse, downloads
			if tc.code != "" {
				inv.feed = feed{err: errors.New("offline")}
			}
			code, stdout, stderr := inv.run(t)
			if tc.code == "" {
				var doc installDoc
				decodeOne(t, stdout, &doc)
				if code != ExitOK || doc.Status != "installed" {
					t.Errorf("exit code = %d, document = %+v, stderr = %q; want an installation", code, doc, stderr)
				}
				return
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != tc.code || doc.Message != "The target directory must be absent, empty or a Go installation: /usr/local/go: it is a source checkout" {
				t.Errorf("exit code = %d, document = %+v, stderr = %q; want %q", code, doc, stderr, tc.code)
			}
		})
	}
}

// failingWriter fails a write that holds text, as a full disk does.
type failingWriter struct{ text string }

func (w failingWriter) Write(p []byte) (int, error) {
	if strings.Contains(string(p), w.text) {
		return 0, &fs.PathError{Op: "write", Path: "/dev/stdout", Err: errors.New("no space left on device")}
	}
	return len(p), nil
}

// TestInstallBrokenStdout checks that a line of the installation that cannot be written stops it,
// as with go-up >/dev/full.
func TestInstallBrokenStdout(t *testing.T) {
	t.Parallel()

	needsSudo := func(install.PreflightOptions) (install.Elevation, error) { return install.ElevationSudo, nil }
	archived := func(_ context.Context, opts install.ArchiveOptions, _ install.ElevateOptions) (install.ArchiveResult, error) {
		return install.ArchiveResult{GOROOT: opts.GOROOT}, nil
	}
	linuxGo := installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive)
	tests := []struct {
		name string
		inv  invocation
		// line is in the write that fails.
		line string
	}{
		{name: "summary", inv: invocation{goos: "linux"}, line: "Latest Go:"},
		{name: "checksum", inv: invocation{goos: "linux"}, line: "Verifying SHA-256"},
		{name: "sudo", inv: invocation{goos: "linux", local: linuxGo, preflight: needsSudo, sudo: archived}, line: "Running the install step with sudo"},
		{name: "backup", inv: invocation{goos: "linux", local: linuxGo}, line: "Backing up"},
		{name: "silent .pkg through sudo", inv: invocation{args: []string{"--silent"}, preflight: needsSudo}, line: "Running the install step with sudo"},
		{name: "installer", inv: invocation{goos: "windows"}, line: "Running the Go installer"},
		{name: "verification", inv: invocation{goos: "linux"}, line: "Verified:"},
		{name: "clean-up", inv: invocation{goos: "linux"}, line: "Cleaning up"},
		{name: "outcome", inv: invocation{goos: "linux"}, line: "installed successfully"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			inv.args, inv.feed = append(inv.args, "--yes"), downloads
			var stderr strings.Builder
			a := &app{loc: localizer("en"), sys: inv.system(t, failingWriter{tc.line}, &stderr)}
			if code := a.execute(t.Context(), inv.args); code != ExitError {
				t.Fatalf("exit code = %d, want 1 (stderr %q)", code, stderr.String())
			}
			if want := "A local file operation failed: write /dev/stdout: no space left on device\n"; !strings.HasSuffix(stderr.String(), want) {
				t.Errorf("stderr = %q, want it to end with %q", stderr.String(), want)
			}
		})
	}
}

func TestInstallTextProgress(t *testing.T) {
	t.Parallel()

	// The progress of the download is on stderr in text, and nowhere with --json.
	inv := invocation{args: []string{"--yes"}, goos: "linux", feed: downloads}
	if code, _, stderr := inv.run(t); code != ExitOK || !strings.HasPrefix(stderr, "Downloading go1.27.5.linux-amd64.tar.gz... 0% (") {
		t.Errorf("exit code = %d, stderr = %q; want the progress", code, stderr)
	}
	inv.args = append(inv.args, "--json")
	if code, _, stderr := inv.run(t); code != ExitOK || stderr != "" {
		t.Errorf("exit code = %d, stderr = %q; want nothing with --json", code, stderr)
	}
}

func TestContextReader(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	r := contextReader{ctx: ctx, r: strings.NewReader("y\n")}
	buf := make([]byte, 8)
	if n, err := r.Read(buf); err != nil || string(buf[:n]) != "y\n" {
		t.Fatalf("Read = %q, %v; want the input", buf[:n], err)
	}
	cancel()
	if n, err := r.Read(buf); n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("Read after the end of the context = %d, %v; want its error", n, err)
	}
}

func TestIsTerminal(t *testing.T) {
	t.Parallel()

	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	for _, r := range []io.Reader{f, strings.NewReader("")} {
		if isTerminal(r) {
			t.Errorf("isTerminal(%T) = true, want false", r)
		}
	}
}

func TestCappedBuffer(t *testing.T) {
	t.Parallel()

	ended := 0
	b := cappedBuffer{full: func() { ended++ }}
	if n, err := b.Write(make([]byte, maxGoVersionOutput-1)); n != maxGoVersionOutput-1 || err != nil {
		t.Fatalf("Write = %d, %v; want every byte taken", n, err)
	}
	if n, err := b.Write([]byte("x")); n != 1 || err != nil {
		t.Fatalf("Write up to the limit = %d, %v; want it taken", n, err)
	}
	for range 2 {
		if n, err := b.Write([]byte("x")); n != 0 || !errors.Is(err, errGoVersionOutput) {
			t.Fatalf("Write past the limit = %d, %v; want it refused", n, err)
		}
	}
	if b.buf.Len() != maxGoVersionOutput || !b.over || ended != 1 {
		t.Errorf("Len = %d, over = %v, go ended %d times; want %d, true and once", b.buf.Len(), b.over, ended, maxGoVersionOutput)
	}
	// io.Copy, which exec uses, goes through Write.
	if _, ok := any(&b).(io.ReaderFrom); ok {
		t.Error("cappedBuffer has a ReadFrom that bypasses its limit")
	}
}

func TestGoEnviron(t *testing.T) {
	t.Parallel()

	env := []string{"GOROOT=/old", "GOTOOLCHAIN=go1.99.0", "HOME=/home/u", "PATH=/usr/bin"}
	user := []string{"HOME=/home/u", "PATH=/usr/bin", "GOTOOLCHAIN=local"}
	tests := []struct {
		goos string
		root bool
		want []string
	}{
		{goos: "linux", want: user},
		{goos: "darwin", want: user},
		// As root, go gets the privileged step's environment: nothing of the user's.
		{goos: "linux", root: true, want: install.GoVersionEnv()},
		{goos: "darwin", root: true, want: install.GoVersionEnv()},
		// An administrator on Windows keeps the environment that Windows programs need.
		{goos: "windows", root: true, want: []string{"HOME=/home/u", "PATH=/usr/bin", "GOTOOLCHAIN=local"}},
	}
	for _, tc := range tests {
		if got := goEnviron(tc.goos, tc.root, env); !slices.Equal(got, tc.want) {
			t.Errorf("goEnviron(%s, root %v) = %q, want %q", tc.goos, tc.root, got, tc.want)
		}
	}
}

// TestGoRunnerHelper runs this test binary as go, on every system: on Windows, in a process
// group of its own.
func TestGoRunnerHelper(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	if err != nil {
		t.Skip(err)
	}
	g := goRunner{env: goEnviron(runtime.GOOS, false, append(os.Environ(), helperEnv+"=version")), timeout: time.Minute, stderr: io.Discard}
	if version, err := g.version(t.Context(), exe); version != "go1.27.5" || err != nil {
		t.Errorf("version = %q, %v; want go1.27.5", version, err)
	}
}

// helperEnv makes this test binary act as go version.
const helperEnv = "GO_UP_CLI_TEST_GO"

func init() {
	if os.Getenv(helperEnv) == "version" {
		fmt.Println("go version go1.27.5 " + runtime.GOOS + "/" + runtime.GOARCH)
		os.Exit(0)
	}
}

func TestCygwinPTYName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want bool
	}{
		{name: `\msys-1888ae32e00d56aa-pty0-from-master`, want: true},
		{name: `\msys-1888ae32e00d56aa-pty0-to-master`, want: true},
		{name: `\cygwin-e022582115c10879-pty12-from-master`, want: true},
		{name: `\cygwin-E022582115C10879-pty3-to-master`, want: true},
		{name: `msys-1888ae32e00d56aa-pty0-from-master`},
		{name: `\msys-1888ae32e00d56aa-pty0-from-master-x`},
		{name: `\msys-1888ae32e00d56aa-pty0-from-slave`},
		{name: `\msys-1888ae32e00d56aa-pty0-in-master`},
		{name: `\msys-1888ae32e00d56aa-ptyX-from-master`},
		{name: `\msys-1888ae32e00d56aa-pty-from-master`},
		{name: `\other\msys-1888ae32e00d56aa-pty0-from-master`},
		{name: `\msys--pty0-from-master`},
		{name: `\msys-xyz-pty0-from-master`},
		{name: `\mingw-1888ae32e00d56aa-pty0-from-master`},
		{name: `\Device\NamedPipe\other-pipe`},
		{name: ""},
	}
	for _, tc := range tests {
		if got := cygwinPTYName.MatchString(tc.name); got != tc.want {
			t.Errorf("cygwinPTYName matches %q: %v, want %v", tc.name, got, tc.want)
		}
	}
}
