//go:build unix

package cli

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/v2"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
	"github.com/odinnordico/go-up/internal/verify"
)

// script writes an executable shell script with body to dir/name and returns its path.
func script(t *testing.T, dir, name, body string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestGoRunner(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	tests := []struct {
		name, body string
		// timeout is a minute unless it is set.
		timeout time.Duration
		// version is the answer, err what the error says, and stderr what go wrote there.
		version, err, stderr string
		// needs is a program the script runs.
		needs string
	}{
		{
			// go runs with the environment of the runner, and its stderr is kept.
			name:    "release",
			body:    `[ "$GO_UP_TEST" = runner ] && echo "go version go1.27.5 linux/amd64"; echo note >&2`,
			version: "go1.27.5", stderr: "note\n",
		},
		{
			// go leads a process group of its own, which the terminal's Ctrl+C does not reach.
			name:    "own process group",
			body:    `[ "$(ps -o pgid= -p $$ | tr -d ' ')" = "$$" ] && echo "go version go1.27.5 linux/amd64"`,
			version: "go1.27.5", needs: "ps",
		},
		{
			// A child that keeps the output open does not keep go-up waiting.
			name: "child holding the output",
			body: `echo $$ > "$0.pid"; sleep 3 & echo "go version go1.27.5 linux/amd64"`,
			err:  exec.ErrWaitDelay.Error(),
		},
		{
			name: "go that does not answer", body: "exec sleep 5", timeout: 200 * time.Millisecond,
			err: "version did not answer within 200ms",
		},
		{
			// The output is refused past the limit, and go is ended.
			name: "go that does not stop writing", body: "dd if=/dev/zero bs=1000 count=70 2>/dev/null; exec sleep 5",
			err: "version wrote more than 65536 bytes",
		},
		{name: "output that is not go version", body: "echo hello", err: `unexpected output of `},
		{name: "failure", body: "exit 3", err: "exit status 3"},
	}
	// The scripts are written before any runs: running a file that a process started meanwhile
	// still holds open for writing fails with ETXTBSY.
	scripts := make([]string, len(tests))
	for i, tc := range tests {
		scripts[i] = script(t, dir, strings.ReplaceAll(tc.name, " ", "-"), tc.body+"\n")
	}
	for i, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := exec.LookPath(cmp.Or(tc.needs, "sh")); err != nil {
				t.Skip(err)
			}
			goBinary := scripts[i]
			// go leads its own process group, so ending it ends what it left behind.
			t.Cleanup(func() {
				if data, err := os.ReadFile(goBinary + ".pid"); err == nil {
					if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
						_ = syscall.Kill(-pid, syscall.SIGKILL)
					}
				}
			})
			var stderr bytes.Buffer
			g := goRunner{env: append(os.Environ(), "GO_UP_TEST=runner"), timeout: cmp.Or(tc.timeout, time.Minute), stderr: &stderr}
			start := time.Now()
			version, err := g.version(t.Context(), goBinary)
			if version != tc.version || tc.err == "" && err != nil || tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) || stderr.String() != tc.stderr {
				t.Errorf("version = %q, %v, stderr %q; want %q, %q, %q", version, err, stderr.String(), tc.version, tc.err, tc.stderr)
			}
			if elapsed := time.Since(start); elapsed > 4*time.Second {
				t.Errorf("version took %v: go was not ended", elapsed)
			}
		})
	}

	g := goRunner{timeout: time.Minute, stderr: io.Discard}
	if _, err := g.version(t.Context(), filepath.Join(dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("version of a missing go = %v, want fs.ErrNotExist", err)
	}
}

// TestNewSystem checks what the system of the process takes from its streams.
func TestNewSystem(t *testing.T) {
	t.Parallel()

	var stderr bytes.Buffer
	sys := newSystem(strings.NewReader(""), io.Discard, &stderr)
	if sys.terminal {
		t.Error("a reader that is not a file is a terminal")
	}
	// What go writes on stderr reaches the process's.
	goBinary := script(t, t.TempDir(), "go", "echo \"go version go1.27.5 linux/amd64\"; echo note >&2\n")
	if version, err := sys.goVersion(t.Context(), goBinary); version != "go1.27.5" || err != nil || stderr.String() != "note\n" {
		t.Errorf("goVersion = %q, %v, stderr %q; want go1.27.5 and the note", version, err, stderr.String())
	}
	u, err := user.Current()
	if err != nil {
		t.Skip(err)
	}
	if home, err := sys.lookupHome(u.Username); home != u.HomeDir || err != nil {
		t.Errorf("lookupHome(%q) = %q, %v; want %q", u.Username, home, err, u.HomeDir)
	}
	if _, err := sys.lookupHome("go-up-no-such-user"); err == nil {
		t.Error("lookupHome found a user that does not exist")
	}
}

// goArchive is a .tar.gz of a Go root whose go reports version.
func goArchive(t *testing.T, version string) []byte {
	t.Helper()
	var b bytes.Buffer
	gz := gzip.NewWriter(&b)
	tw := tar.NewWriter(gz)
	files := []struct {
		name, body string
		mode       int64
	}{
		{name: "go/", mode: 0o755},
		{name: "go/bin/", mode: 0o755},
		{name: "go/VERSION", body: version + "\ntime 2026-12-01T00:00:00Z\n", mode: 0o644},
		{name: "go/bin/go", body: "#!/bin/sh\necho 'go version " + version + " " + runtime.GOOS + "/" + runtime.GOARCH + "'\n", mode: 0o755},
	}
	for _, f := range files {
		h := &tar.Header{Name: f.name, Mode: f.mode, Size: int64(len(f.body)), Typeflag: tar.TypeReg}
		if strings.HasSuffix(f.name, "/") {
			h.Typeflag = tar.TypeDir
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, f.body); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestInstallRealArchive installs an archive with the real download, installation and
// verification, from a server that stands for go.dev, into a GOROOT that PATH leads to. It is
// not parallel: it changes PATH and the temporary directory of the process.
func TestInstallRealArchive(t *testing.T) {
	dir, tmp := t.TempDir(), t.TempDir()
	goroot := filepath.Join(dir, "go")
	archive := goArchive(t, "go1.27.5")
	sum := sha256.Sum256(archive)
	name := "go1.27.5." + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	feed := []upstream.Release{{Version: "go1.27.5", Stable: true, Files: []upstream.File{{
		Filename: name, OS: runtime.GOOS, Arch: runtime.GOARCH, Version: "go1.27.5",
		SHA256: hex.EncodeToString(sum[:]), Size: int64(len(archive)), Kind: upstream.KindArchive,
	}}}}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/dl/":
			_ = json.MarshalWrite(w, feed)
		case "/dl/" + name:
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	useTempDir(t, tmp)
	t.Setenv("PATH", filepath.Join(goroot, "bin"))

	var stdout, stderr bytes.Buffer
	inv := invocation{args: []string{"--yes", "--goroot", goroot}, goos: runtime.GOOS, goarch: runtime.GOARCH}
	sys := inv.system(t, &stdout, &stderr)
	sys.releases = &upstream.Client{BaseURL: srv.URL, HTTPClient: srv.Client()}
	sys.guardGOROOT, sys.findLeftovers, sys.preflight = install.GuardGOROOT, install.FindLeftovers, install.Preflight
	goEnv := goEnviron(runtime.GOOS, false, os.Environ())
	sys.installArchive, sys.verify = install.InstallArchive, verify.New(goEnv).Verify
	sys.goVersion = goRunner{env: goEnv, timeout: time.Minute, stderr: &stderr}.version
	if code := run(t.Context(), inv.args, sys); code != ExitOK {
		t.Fatalf("exit code = %d, want 0 (stdout %q, stderr %q)", code, stdout.String(), stderr.String())
	}

	want := "Installing go1.27.5 in " + goroot + "...\n" +
		"Verified: go version go1.27.5 " + runtime.GOOS + "/" + runtime.GOARCH + "\n" +
		"Cleaning up temporary files...\n" +
		"Go go1.27.5 installed successfully in " + goroot + ".\n"
	if !strings.HasSuffix(stdout.String(), want) {
		t.Errorf("stdout = %q, want it to end with %q", stdout.String(), want)
	}
	if version, err := os.ReadFile(filepath.Join(goroot, "VERSION")); err != nil || !strings.HasPrefix(string(version), "go1.27.5\n") {
		t.Errorf("VERSION = %q, %v; want go1.27.5", version, err)
	}
	// Neither the workspace nor the staging directory is left behind.
	for _, d := range []string{tmp, dir} {
		entries, err := os.ReadDir(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() != "go" {
				t.Errorf("%s holds %s", d, e.Name())
			}
		}
	}
}

// TestRollbackFailedThroughPrivilegedStep checks that a failed rollback reported by the
// privileged step, through sudo, names the backup, as one in this process does. The real
// install.InstallArchiveElevated runs a sudo that answers as the privileged step would. It is not
// parallel: it changes PATH.
func TestRollbackFailedThroughPrivilegedStep(t *testing.T) {
	dir := t.TempDir()
	goroot := filepath.Join(dir, "go")
	backup := filepath.Join(dir, ".go-up-backup-go+123")
	message := "the previous installation could not be restored: move " + backup + " back to " + goroot + ": permission denied; " +
		"the previous installation is kept at " + backup + "; the reason was: installed go does not report the target version: it reports \"go1.26.0\", want \"go1.27.5\""
	report, err := json.Marshal(map[string]any{
		"status": "error", "goroot": goroot, "backup_path": backup,
		"error": map[string]any{"codes": []string{"rollback_failed", "verification_failed"}, "message": message},
	})
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script(t, bin, "sudo", "cat <<'EOF'\n"+string(report)+"\nEOF\n")
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	inv := invocation{
		args: []string{"--yes", "--json", "--goroot", goroot}, goos: "linux", feed: downloads,
		preflight: func(install.PreflightOptions) (install.Elevation, error) { return install.ElevationSudo, nil },
		sudo:      install.InstallArchiveElevated,
	}
	code, stdout, stderr := inv.run(t)
	var doc errorDoc
	decodeOne(t, stdout, &doc)
	restore, _ := install.RestoreCommand(backup, goroot)
	want := "The previous Go installation could not be restored: " + strings.TrimPrefix(message, "the previous installation could not be restored: ") +
		"\nThe previous installation is kept in " + backup + ". To restore it, run:\n  " + restore
	if code != ExitError || doc.Code != "rollback_failed" || doc.Message != want {
		t.Errorf("exit code = %d, document = %+v (stderr %q)\nwant rollback_failed with %q", code, doc, stderr, want)
	}
}

func TestWorkspaceNotRemoved(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root can remove a directory it cannot write")
	}

	// The installation leaves in the workspace a directory whose contents cannot be removed.
	var locked string
	t.Cleanup(func() {
		if locked != "" {
			_ = os.Chmod(locked, 0o700)
			_ = os.RemoveAll(filepath.Dir(locked))
		}
	})
	inv := invocation{args: []string{"--yes", "--json"}, goos: "linux", feed: downloads}
	inv.archive = func(_ context.Context, opts install.ArchiveOptions) (install.ArchiveResult, error) {
		locked = filepath.Join(filepath.Dir(opts.Artifact), "locked")
		if err := os.MkdirAll(filepath.Join(locked, "file"), 0o700); err != nil {
			return install.ArchiveResult{}, err
		}
		return install.ArchiveResult{GOROOT: opts.GOROOT}, os.Chmod(locked, 0o500)
	}
	code, stdout, stderr := inv.run(t)
	var doc installDoc
	decodeOne(t, stdout, &doc)
	if want := "Warning: The temporary folder of the download could not be deleted: "; code != ExitOK || doc.Status != "installed" || !strings.HasPrefix(stderr, want) {
		t.Errorf("exit code = %d, document = %+v, stderr = %q; want an installation and %q", code, doc, stderr, want)
	}
}

// TestLeftoverBackupThroughLink checks that a backup left next to the directory that a link at
// GOROOT leads to is restored there, not over the link.
func TestLeftoverBackupThroughLink(t *testing.T) {
	t.Parallel()

	// The restore command names the directory with its links resolved, as /var is on macOS.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resolved, link := filepath.Join(dir, "go1.27"), filepath.Join(dir, "go")
	backup := filepath.Join(dir, ".go-up-backup-go1.27+123")
	for _, d := range []string{resolved, filepath.Join(backup, "bin")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(resolved, link); err != nil {
		t.Fatal(err)
	}
	inv := invocation{
		args: []string{"--yes", "--json", "--goroot", link}, goos: runtime.GOOS, feed: untouched(t), preflight: noPreflight(t),
		guard: install.GuardGOROOT, leftovers: install.FindLeftovers,
	}
	code, stdout, stderr := inv.run(t)
	var doc errorDoc
	decodeOne(t, stdout, &doc)
	restore, _ := install.RestoreCommand(backup, resolved)
	if code != ExitError || doc.Code != "leftover_backup" || !strings.HasSuffix(doc.Message, "\n  "+restore) || strings.Contains(doc.Message, link+" ") {
		t.Errorf("exit code = %d, document = %+v, stderr = %q; want leftover_backup restored with %q", code, doc, stderr, restore)
	}
}
