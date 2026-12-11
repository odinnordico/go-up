package cli

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/odinnordico/go-up/internal/download"
	"github.com/odinnordico/go-up/internal/i18n"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
	"github.com/odinnordico/go-up/internal/verify"
)

func TestArgumentErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		inv  invocation
		code string
		want string
		// json also runs the arguments with --json in front, which must give the same error.
		json bool
	}{
		// --check and check reject the flags of an installation.
		{name: "--check with --yes", inv: invocation{args: []string{"--check", "--yes"}}, code: "invalid_arguments", want: "--yes cannot be used with --check.", json: true},
		{name: "-c with -y", inv: invocation{args: []string{"-cy"}}, code: "invalid_arguments", want: "--yes cannot be used with --check.", json: true},
		{name: "--check with --silent", inv: invocation{args: []string{"--check", "--silent"}}, code: "invalid_arguments", want: "--silent cannot be used with --check."},
		{name: "--check with --unattended", inv: invocation{args: []string{"--unattended", "--check"}}, code: "invalid_arguments", want: "--unattended cannot be used with --check."},
		{name: "--check with --force", inv: invocation{args: []string{"--check", "-f"}}, code: "invalid_arguments", want: "--force cannot be used with --check."},
		{name: "--check with --no-elevate", inv: invocation{args: []string{"--check", "--no-elevate"}}, code: "invalid_arguments", want: "--no-elevate cannot be used with --check."},
		{name: "--check with --version", inv: invocation{args: []string{"--check", "--version"}}, code: "invalid_arguments", want: "--check cannot be used with --version."},
		{name: "--check with --version=false", inv: invocation{args: []string{"--check", "--version=false"}}, code: "invalid_arguments", want: "--version cannot be used with --check.", json: true},
		{name: "a given flag conflicts even when false", inv: invocation{args: []string{"--check", "--yes=false"}}, code: "invalid_arguments", want: "--yes cannot be used with --check."},
		{name: "check with --yes", inv: invocation{args: []string{"check", "--yes"}}, code: "invalid_arguments", want: "--yes cannot be used with check.", json: true},
		{name: "check with -y", inv: invocation{args: []string{"check", "-y"}}, code: "invalid_arguments", want: "-y cannot be used with check."},
		{name: "check with --version", inv: invocation{args: []string{"check", "--version"}}, code: "invalid_arguments", want: "--version cannot be used with check."},
		{name: "check with --no-elevate", inv: invocation{args: []string{"check", "--no-elevate"}}, code: "invalid_arguments", want: "--no-elevate cannot be used with check."},
		// --version rejects the flags of an installation and of a check.
		{name: "--version with --check", inv: invocation{args: []string{"--version", "--check"}}, code: "invalid_arguments", want: "--check cannot be used with --version.", json: true},
		{name: "--version with --yes", inv: invocation{args: []string{"--version", "-y"}}, code: "invalid_arguments", want: "--yes cannot be used with --version."},
		{name: "--version with --go-version", inv: invocation{args: []string{"--version", "--go-version=1.27.5"}}, code: "invalid_arguments", want: "--go-version cannot be used with --version."},
		{name: "--version with --mode", inv: invocation{args: []string{"--version", "--mode=auto"}}, code: "invalid_arguments", want: "--mode cannot be used with --version."},
		{name: "--version with --silent", inv: invocation{args: []string{"--version", "--silent"}}, code: "invalid_arguments", want: "--silent cannot be used with --version."},
		{name: "--version with --unattended", inv: invocation{args: []string{"--version", "--unattended"}}, code: "invalid_arguments", want: "--unattended cannot be used with --version."},
		{name: "--version with --force", inv: invocation{args: []string{"--version", "--force"}}, code: "invalid_arguments", want: "--force cannot be used with --version."},
		{name: "--version with --goroot", inv: invocation{args: []string{"--version", "--goroot", "/usr/local/go"}}, code: "invalid_arguments", want: "--goroot cannot be used with --version."},
		{name: "--version with --exit-code", inv: invocation{args: []string{"--version", "--exit-code"}}, code: "invalid_arguments", want: "--exit-code cannot be used with --version."},
		{name: "--version with --no-elevate", inv: invocation{args: []string{"--version", "--no-elevate"}}, code: "invalid_arguments", want: "--no-elevate cannot be used with --version."},
		{name: "version with --yes", inv: invocation{args: []string{"version", "--yes"}}, code: "invalid_arguments", want: "--yes cannot be used with version."},
		{name: "completion with --mode", inv: invocation{args: []string{"completion", "bash", "--mode=auto"}}, code: "invalid_arguments", want: "--mode cannot be used with completion."},
		// --exit-code needs a check.
		{name: "--exit-code without --check", inv: invocation{args: []string{"--exit-code"}}, code: "invalid_arguments", want: "--exit-code can only be used with check or --check.", json: true},
		{name: "--exit-code with --check=false", inv: invocation{args: []string{"--check=false", "--exit-code"}}, code: "invalid_arguments", want: "--exit-code can only be used with check or --check."},
		{name: "--exit-code=false without --check", inv: invocation{args: []string{"--exit-code=false"}}, code: "invalid_arguments", want: "--exit-code can only be used with check or --check."},
		// Modes.
		{name: "unknown mode", inv: invocation{args: []string{"--mode=fast"}}, code: "invalid_arguments", want: `Invalid mode "fast"; use auto, archive or installer.`, json: true},
		{name: "unknown mode of check", inv: invocation{args: []string{"check", "-m", "Archive"}}, code: "invalid_arguments", want: `Invalid mode "Archive"`},
		{name: "empty mode", inv: invocation{args: []string{"--mode="}}, code: "invalid_arguments", want: `Invalid mode ""; use auto, archive or installer.`},
		{name: "installer mode on Linux", inv: invocation{args: []string{"--mode=installer"}, goos: "linux"}, code: "unsupported_mode", want: "The installer mode is not available on Linux", json: true},
		{name: "installer mode of check on Linux", inv: invocation{args: []string{"check", "-m", "installer"}, goos: "linux"}, code: "unsupported_mode", want: "The installer mode is not available on Linux"},
		{name: "installer mode on Linux before --goroot", inv: invocation{args: []string{"--mode=installer", "--goroot=/opt/go"}, goos: "linux"}, code: "unsupported_mode", want: "The installer mode is not available on Linux"},
		{name: "--goroot with the installer mode", inv: invocation{args: []string{"--goroot", "/opt/go", "--mode", "installer"}, goos: "windows"}, code: "invalid_arguments", want: "--goroot selects the archive mode and cannot be used with --mode=installer.", json: true},
		{name: "--goroot of check with the installer mode", inv: invocation{args: []string{"check", "--mode=installer", "--goroot=/opt/go"}}, code: "invalid_arguments", want: "--goroot selects the archive mode"},
		{name: "empty --goroot", inv: invocation{args: []string{"--goroot="}}, code: "invalid_arguments", want: "--goroot needs a non-empty value.", json: true},
		// Versions.
		{name: "invalid --go-version", inv: invocation{args: []string{"--go-version", "latest"}}, code: "invalid_arguments", want: `Invalid Go version "latest"; use a form such as 1.27.5, go1.27.5 or 1.28rc1.`, json: true},
		{name: "empty --go-version", inv: invocation{args: []string{"check", "--go-version="}}, code: "invalid_arguments", want: `Invalid Go version ""`},
		{name: "development --go-version", inv: invocation{args: []string{"--go-version", "devel"}}, code: "invalid_arguments", want: `Invalid Go version "devel"`},
		// Parse errors.
		{name: "unknown flag", inv: invocation{args: []string{"--frobnicate"}}, code: "invalid_arguments", want: "Unknown flag: --frobnicate", json: true},
		{name: "unknown shorthand", inv: invocation{args: []string{"-yx"}}, code: "invalid_arguments", want: "Unknown flag: -x"},
		{name: "unknown non-ASCII shorthand", inv: invocation{args: []string{"check", "-é"}}, code: "invalid_arguments", want: "Unknown flag: -é"},
		{name: "missing value", inv: invocation{args: []string{"--mode"}}, code: "invalid_arguments", want: "Flag --mode requires an argument.", json: true},
		{name: "missing shorthand value", inv: invocation{args: []string{"check", "-m"}}, code: "invalid_arguments", want: "Flag -m requires an argument."},
		{name: "invalid boolean", inv: invocation{args: []string{"--force=maybe"}}, code: "invalid_arguments", want: `Invalid value "maybe" for --force.`, json: true},
		{name: "bad syntax", inv: invocation{args: []string{"---check"}}, code: "invalid_arguments", want: "Invalid flag syntax: ---check", json: true},
		// Arguments.
		{name: "typo of a command", inv: invocation{args: []string{"chek"}}, code: "invalid_arguments", want: `Unknown command "chek". Did you mean check?`, json: true},
		{name: "unknown command", inv: invocation{args: []string{"upgrade"}}, code: "invalid_arguments", want: `Unknown command "upgrade".`},
		// A group that ends in a flag taking a value takes the next word, and the command after it
		// is left as an argument.
		{name: "command after a group that took a value", inv: invocation{args: []string{"-ym", "archive", "check"}}, code: "invalid_arguments", want: `The command "check" must come before the flags: go-up check [flags].`, json: true},
		{name: "command after a group that took the language", inv: invocation{args: []string{"-yl", "es", "version"}}, code: "invalid_arguments", want: `El comando "version" debe ir antes de las opciones: go-up version [opciones].`},
		{name: "help command after a group", inv: invocation{args: []string{"-fm", "auto", "help"}}, code: "invalid_arguments", want: `The command "help" must come before the flags: go-up help [flags].`},
		{name: "help flag in a group that took the language", inv: invocation{args: []string{"-hl", "es", "check"}}, code: "invalid_arguments", want: `El comando "check" debe ir antes de las opciones`},
		{name: "help flag with an unknown command", inv: invocation{args: []string{"-h", "upgrade"}}, code: "invalid_arguments", want: `Unknown command "upgrade".`},
		// pflag skips flags that start with -test., as go test does.
		{name: "test flag", inv: invocation{args: []string{"-test.v"}}, code: "invalid_arguments", want: "Unknown flag: -test.v", json: true},
		{name: "test flag of a command", inv: invocation{args: []string{"check", "-test.run=x"}}, code: "invalid_arguments", want: "Unknown flag: -test.run=x"},
		{name: "test flag after another flag", inv: invocation{args: []string{"-y", "-test.count=2"}, env: map[string]string{"LANG": "es_MX.UTF-8"}}, code: "invalid_arguments", want: "Opción desconocida: -test.count=2"},
		{name: "first of two test flags", inv: invocation{args: []string{"-test.v", "-test.count=2"}}, code: "invalid_arguments", want: "Unknown flag: -test.v\n"},
		{name: "shorthands that spell test", inv: invocation{args: []string{"-test"}}, code: "invalid_arguments", want: "Unknown flag: -t\n"},
		{name: "arguments of check", inv: invocation{args: []string{"check", "1.27.5"}}, code: "invalid_arguments", want: "go-up check does not take arguments: 1.27.5", json: true},
		{name: "arguments of version", inv: invocation{args: []string{"version", "a", "b"}}, code: "invalid_arguments", want: "go-up version does not take arguments: a b"},
		{name: "completion without a shell", inv: invocation{args: []string{"completion"}}, code: "invalid_arguments", want: "Specify one shell: bash, zsh, fish or powershell."},
		{name: "completion with two shells", inv: invocation{args: []string{"completion", "bash", "zsh"}}, code: "invalid_arguments", want: "Specify one shell"},
		{name: "unsupported shell", inv: invocation{args: []string{"completion", "tcsh"}}, code: "invalid_arguments", want: `Unsupported shell "tcsh"; use bash, zsh, fish or powershell.`},
		{name: "unknown help topic", inv: invocation{args: []string{"help", "upgrade"}}, code: "invalid_arguments", want: `Unknown help topic "upgrade".`},
		{name: "help topic with extra words", inv: invocation{args: []string{"help", "check", "now"}}, code: "invalid_arguments", want: `Unknown help topic "check now".`},
		// Spanish.
		{name: "conflict in Spanish", inv: invocation{args: []string{"--check", "--yes", "-l", "es"}}, code: "invalid_arguments", want: "--yes no se puede usar con --check.", json: true},
		{name: "unsupported mode in Spanish", inv: invocation{args: []string{"--mode=installer"}, goos: "linux", env: map[string]string{"LANG": "es_AR.UTF-8"}}, code: "unsupported_mode", want: "El modo installer no está disponible en Linux"},
		{name: "unknown command in Spanish", inv: invocation{args: []string{"verison", "-l", "es"}}, code: "invalid_arguments", want: `Comando desconocido: "verison". ¿Quiso decir version?`},
		{name: "invalid language as JSON", inv: invocation{args: []string{"--lang=fr"}}, code: "invalid_arguments", want: `Unsupported language "fr"`, json: true},
		{name: "missing language as JSON", inv: invocation{args: []string{"-l"}}, code: "invalid_arguments", want: "Flag -l requires an argument.", json: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := tc.inv.run(t)
			if code != ExitError || stdout != "" {
				t.Fatalf("exit code = %d, stdout = %q; want 1 and nothing", code, stdout)
			}
			if !strings.Contains(stderr, tc.want) || strings.Count(stderr, "\n") != 1 {
				t.Fatalf("stderr = %q, want one line with %q", stderr, tc.want)
			}
			if !tc.json {
				return
			}
			inv := tc.inv
			inv.args = append([]string{"--json"}, inv.args...)
			code, stdout, jsonStderr := inv.run(t)
			if code != ExitError || jsonStderr != "" {
				t.Fatalf("with --json: exit code = %d, stderr = %q; want 1 and nothing", code, jsonStderr)
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			want := errorDoc{Status: "error", Code: tc.code, Message: strings.TrimSuffix(stderr, "\n")}
			if doc != want {
				t.Fatalf("with --json: %+v, want %+v", doc, want)
			}
		})
	}
}

func TestJSONAfterAFailedParse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		args     []string
		wantJSON bool
	}{
		{name: "--json after the bad flag", args: []string{"--frobnicate", "--json"}, wantJSON: true},
		{name: "--json=true", args: []string{"--json=true", "--frobnicate"}, wantJSON: true},
		{name: "--json of a command that does not take it", args: []string{"completion", "bash", "--json"}, wantJSON: true},
		{name: "last --json wins", args: []string{"--json", "--json=false", "--frobnicate"}},
		{name: "invalid --json value", args: []string{"--json=maybe"}},
		{name: "--json taken as a value", args: []string{"--goroot", "--json", "--frobnicate"}},
		{name: "--json after --", args: []string{"--frobnicate", "--", "--json"}},
		{name: "--jsonx is another flag", args: []string{"--jsonx"}},
		{name: "invalid UTF-8 in the message", args: []string{"--json", "--mode=\xff"}, wantJSON: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: tc.args}.run(t)
			if code != ExitError {
				t.Fatalf("exit code = %d, want 1", code)
			}
			if tc.wantJSON {
				var doc errorDoc
				decodeOne(t, stdout, &doc)
				if stderr != "" || doc.Code != "invalid_arguments" {
					t.Fatalf("document %+v, stderr %q; want invalid_arguments and nothing", doc, stderr)
				}
				return
			}
			if stdout != "" || stderr == "" {
				t.Fatalf("stdout = %q, stderr = %q; want a message on stderr only", stdout, stderr)
			}
		})
	}
}

// TestHelpWithJSON checks that help, which is text, is refused with --json, as on stdout it
// would not be the one JSON document.
func TestHelpWithJSON(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "root", args: []string{"--json", "--help"}, want: "--help cannot be used with --json."},
		{name: "root with the shorthand", args: []string{"-h", "--json"}, want: "--help cannot be used with --json."},
		{name: "check", args: []string{"check", "--help", "--json"}, want: "--help cannot be used with --json."},
		{name: "--check", args: []string{"--check", "-h", "--json=true"}, want: "--help cannot be used with --json."},
		{name: "version", args: []string{"version", "-h", "--json"}, want: "--help cannot be used with --json."},
		{name: "completion", args: []string{"--json", "completion", "bash", "-h"}, want: "--json cannot be used with completion."},
		{name: "help flag of the help command", args: []string{"help", "--json", "-h"}, want: "--json cannot be used with help."},
		{name: "help command", args: []string{"--json", "help", "check"}, want: "--json cannot be used with help."},
		{name: "Spanish", args: []string{"-h", "--json", "-l", "es"}, want: "--help no se puede usar con --json."},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := invocation{args: tc.args}.run(t)
			if code != ExitError || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want 1 and nothing", code, stderr)
			}
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if want := (errorDoc{Status: "error", Code: "invalid_arguments", Message: tc.want}); doc != want {
				t.Fatalf("document = %+v, want %+v", doc, want)
			}
		})
	}
}

func TestErrorMapping(t *testing.T) {
	t.Parallel()

	pathErr := &fs.PathError{Op: "write", Path: "/tmp/go-up-1/go.tar.gz", Err: errors.New("no space left on device")}
	tests := []struct {
		name string
		err  error
		code string
		want string
	}{
		{name: "upstream network", err: fmt.Errorf("%w: GET https://go.dev/dl/: 502 Bad Gateway", upstream.ErrNetwork), code: "network", want: "Could not reach go.dev or download the file: GET https://go.dev/dl/: 502 Bad Gateway"},
		{name: "download network", err: fmt.Errorf("%w: stalled", download.ErrNetwork), code: "network", want: "Could not reach go.dev or download the file: stalled"},
		{name: "network failure whose cleanup failed too", err: errors.Join(fmt.Errorf("%w: reset", download.ErrNetwork), pathErr), code: "network", want: "Could not reach go.dev or download the file: reset\nwrite /tmp/go-up-1/go.tar.gz: no space left on device"},
		{name: "version not found", err: fmt.Errorf("%w: go1.99.0", upstream.ErrVersionNotFound), code: "version_not_found", want: "The requested Go version is not published on go.dev: go1.99.0"},
		{name: "artifact not found", err: fmt.Errorf("%w: no installer", upstream.ErrArtifactNotFound), code: "artifact_not_found", want: "No official Go file is available for this system and installation mode: no installer"},
		{name: "unusable artifact", err: fmt.Errorf("%w: bad name", download.ErrInvalidArtifact), code: "artifact_not_found", want: "No official Go file is available for this system and installation mode: bad name"},
		{name: "invalid version", err: fmt.Errorf("%w: %q", upstream.ErrInvalidVersion, "x"), code: "invalid_arguments", want: `Invalid arguments: "x"`},
		{name: "checksum mismatch", err: fmt.Errorf("%w: SHA-256", download.ErrChecksumMismatch), code: "checksum_mismatch", want: "The downloaded file does not match the size or SHA-256 checksum published on go.dev: SHA-256"},
		{name: "private copy mismatch", err: fmt.Errorf("%w: %w: SHA-256 of the copy is aa, want bb", install.ErrInstallFailed, download.ErrChecksumMismatch), code: "checksum_mismatch", want: "The downloaded file does not match the size or SHA-256 checksum published on go.dev: SHA-256 of the copy is aa, want bb"},
		{name: "unsafe GOROOT", err: fmt.Errorf("%w: /home/u", install.ErrUnsafeGOROOT), code: "unsafe_goroot", want: "The target directory must be absent, empty or a Go installation: /home/u"},
		{name: "leftover backup", err: fmt.Errorf("%w: /usr/local/.go-up-backup-x", install.ErrLeftoverBackup), code: "leftover_backup", want: "GOROOT is missing and a backup from an interrupted run exists: /usr/local/.go-up-backup-x"},
		{name: "elevation", err: &install.ElevationError{Reason: install.ElevationSilentMSI}, code: "elevation_required", want: "Administrator privileges are required: silent_msi"},
		{name: "install failure", err: fmt.Errorf("%w: extract: %w", install.ErrInstallFailed, pathErr), code: "install_failed", want: "The installation failed: extract: write /tmp/go-up-1/go.tar.gz: no space left on device"},
		{name: "invalid archive", err: fmt.Errorf("%w: %w: no go/VERSION", install.ErrInstallFailed, install.ErrInvalidArchive), code: "install_failed", want: "The installation failed: archive is malformed, unsafe or too large: no go/VERSION"},
		{name: "installer exit status", err: fmt.Errorf("%w: %w", install.ErrInstallFailed, &install.InstallerExitError{Program: "msiexec", Code: 1603}), code: "install_failed", want: "The installation failed: msiexec exited with status 1603"},
		{name: "installer busy", err: fmt.Errorf("%w: %w: %w", install.ErrInstallFailed, install.ErrInstallerBusy, &install.InstallerExitError{Program: "msiexec", Code: 1618}), code: "install_failed", want: "Another installation is in progress; try again when it finishes: msiexec exited with status 1618"},
		{name: "verification by install", err: fmt.Errorf("%w: go1.27.4", install.ErrVerificationFailed), code: "verification_failed", want: "The installed Go does not report the target version: go1.27.4"},
		{name: "verification by verify", err: fmt.Errorf("%w: go1.27.4", verify.ErrVerificationFailed), code: "verification_failed", want: "The installed Go does not report the target version: go1.27.4"},
		{name: "verification that rolled back", err: fmt.Errorf("%w: %w: go1.27.4", install.ErrInstallFailed, install.ErrVerificationFailed), code: "verification_failed", want: "The installed Go does not report the target version: go1.27.4"},
		{name: "rollback failure", err: fmt.Errorf("%w: %w: move /usr/local/.go-up-backup-x back", install.ErrVerificationFailed, install.ErrRollbackFailed), code: "rollback_failed", want: "The previous Go installation could not be restored: move /usr/local/.go-up-backup-x back"},
		{name: "rollback failure after a signal", err: errors.Join(context.Canceled, install.ErrRollbackFailed), code: "rollback_failed", want: "The previous Go installation could not be restored: context canceled\nthe previous installation could not be restored"},
		{name: "interrupted", err: fmt.Errorf("download go.tar.gz: %w", context.Canceled), code: "interrupted", want: "Interrupted."},
		{name: "interrupted at the password prompt", err: &install.ElevationError{Reason: install.ElevationSudoFailed, Err: context.Canceled}, code: "interrupted", want: "Interrupted."},
		{name: "interrupted installation", err: fmt.Errorf("%w: %w", install.ErrInstallFailed, context.Canceled), code: "interrupted", want: "Interrupted."},
		// Local file errors, and nothing else, are filesystem_error.
		{name: "path error", err: fmt.Errorf("download: write go.tar.gz: %w", pathErr), code: "filesystem_error", want: "A local file operation failed: download: write go.tar.gz: write /tmp/go-up-1/go.tar.gz: no space left on device"},
		{name: "link error", err: &os.LinkError{Op: "rename", Old: "/usr/local/go", New: "/usr/local/.go-up-backup-x", Err: errors.New("invalid cross-device link")}, code: "filesystem_error", want: "A local file operation failed: rename /usr/local/go /usr/local/.go-up-backup-x: invalid cross-device link"},
		{name: "syscall error", err: os.NewSyscallError("fsync", errors.New("input/output error")), code: "filesystem_error", want: "A local file operation failed: fsync: input/output error"},
		{name: "permission denied by the privileged step", err: fmt.Errorf("install: create /usr/local/go: %w", fs.ErrPermission), code: "filesystem_error", want: "A local file operation failed: install: create /usr/local/go: permission denied"},
		{name: "unknown error", err: errors.New("unexpected state"), code: "internal_error", want: "An unexpected error occurred: unexpected state"},
		{name: "wrapped unknown error", err: fmt.Errorf("check: %w", errors.New("unexpected state")), code: "internal_error", want: "An unexpected error occurred: check: unexpected state"},
		{name: "text that only looks like a sentinel's", err: errors.New("download failed: not wrapped"), code: "internal_error", want: "An unexpected error occurred: download failed: not wrapped"},
		{name: "deadline", err: fmt.Errorf("query: %w", context.DeadlineExceeded), code: "internal_error", want: "An unexpected error occurred: query: context deadline exceeded"},
		{name: "an error of go-up itself", err: &codedError{code: "unsupported_mode", message: "as is"}, code: "unsupported_mode", want: "as is"},
	}

	a := &app{loc: localizer(i18n.LocaleEN)}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if code, msg := a.describe(tc.err); code != tc.code || msg != tc.want {
				t.Fatalf("describe = (%q, %q), want (%q, %q)", code, msg, tc.code, tc.want)
			}
		})
	}
}

// TestMessagesOfRealErrors checks that a message does not repeat the text of the error it
// describes, with errors that the other packages return.
func TestMessagesOfRealErrors(t *testing.T) {
	t.Parallel()

	// The installer names the target with its links resolved: /private/var for the /var of a
	// macOS temporary directory, and the long form of an 8.3 name on Windows.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	artifact := filepath.Join(dir, "go.tar.gz")
	runGo := func(context.Context, string) (string, error) { return "", nil }
	_, missingArchive := install.InstallArchive(context.Background(), install.ArchiveOptions{GOROOT: filepath.Join(dir, "go"), Artifact: artifact, Format: install.ArchiveFormatTarGz, Version: "go1.27.5", RunGoVersion: runGo})
	_, unsafeGOROOT := install.InstallArchive(context.Background(), install.ArchiveOptions{GOROOT: dir, Artifact: artifact, Format: install.ArchiveFormatTarGz, Version: "go1.27.5", RunGoVersion: runGo})
	_, noDirectory := (&download.Downloader{}).Download(context.Background(), "", upstream.Artifact{})

	tests := []struct {
		name string
		err  error
		code string
		// want is the start of the message; the rest is the operating system's text.
		want string
	}{
		{name: "missing archive", err: missingArchive, code: "install_failed", want: "The installation failed: open the archive: open " + artifact + ": "},
		{name: "unsafe GOROOT", err: unsafeGOROOT, code: "unsafe_goroot", want: "The target directory must be absent, empty or a Go installation: " + dir + ": "},
		{name: "no download directory", err: noDirectory, code: "artifact_not_found", want: "No official Go file is available for this system and installation mode: no destination directory"},
	}

	a := &app{loc: localizer(i18n.LocaleEN)}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if code, msg := a.describe(tc.err); code != tc.code || !strings.HasPrefix(msg, tc.want) {
				t.Fatalf("describe(%q) = (%q, %q), want (%q, starting with %q)", tc.err, code, msg, tc.code, tc.want)
			}
		})
	}
}

func TestErrorMessagesInSpanish(t *testing.T) {
	t.Parallel()

	a := &app{loc: localizer(i18n.LocaleES419)}
	for _, tc := range []struct {
		err        error
		code, want string
	}{
		{err: fmt.Errorf("%w: reset", download.ErrNetwork), code: "network", want: "No se pudo conectar con go.dev o descargar el archivo: reset"},
		{err: errors.New("unexpected state"), code: "internal_error", want: "Ocurrió un error inesperado: unexpected state"},
	} {
		if code, msg := a.describe(tc.err); code != tc.code || msg != tc.want {
			t.Errorf("describe(%q) = (%q, %q), want (%q, %q)", tc.err, code, msg, tc.code, tc.want)
		}
	}
}

func TestMessageOfAMissingKey(t *testing.T) {
	t.Parallel()

	a := &app{loc: localizer(i18n.LocaleEN)}
	if got := a.text("no.such.key"); !strings.Contains(got, "no.such.key") {
		t.Fatalf("text of a missing key = %q, want the key named", got)
	}
}

func TestFlagErrorOfAnotherKind(t *testing.T) {
	t.Parallel()

	a := &app{loc: localizer(i18n.LocaleEN)}
	err := a.flagError(&cobra.Command{Use: "go-up"}, errors.New("pflag: something new"))
	code, msg := a.describe(err)
	if code != "invalid_arguments" || msg != "Invalid arguments: pflag: something new" || err.Error() != msg {
		t.Fatalf("describe = (%q, %q), Error = %q", code, msg, err.Error())
	}
}

func TestFailWhenStdoutIsBroken(t *testing.T) {
	t.Parallel()

	// Nothing can be written to stdout, as with go-up >/dev/full; stderr is the only place left,
	// also for the error document.
	tests := []struct {
		name string
		args []string
		json bool
	}{
		{name: "version", args: []string{"version"}},
		{name: "version as JSON", args: []string{"version", "--json"}, json: true},
		{name: "help flag", args: []string{"--help"}},
		{name: "help flag of a command", args: []string{"check", "-h"}},
		{name: "help command", args: []string{"help", "check"}},
		{name: "help command without a topic", args: []string{"help"}},
		{name: "completion", args: []string{"completion", "zsh"}},
		{name: "check", args: []string{"check"}},
		{name: "check as JSON", args: []string{"--check", "--json"}, json: true},
		{name: "install", args: []string{}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stderr strings.Builder
			a := &app{loc: localizer(i18n.LocaleEN), json: tc.json, sys: invocation{goos: "linux"}.system(t, brokenWriter{}, &stderr)}
			if code := a.execute(context.Background(), tc.args); code != ExitError {
				t.Fatalf("exit code = %d, want 1", code)
			}
			if want := "A local file operation failed: write /dev/stdout: no space left on device\n"; stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
		})
	}
}

// brokenWriter fails as a full disk does.
type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) {
	return 0, &fs.PathError{Op: "write", Path: "/dev/stdout", Err: errors.New("no space left on device")}
}
