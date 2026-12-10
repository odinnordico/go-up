//go:build unix

package install

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCanWrite(t *testing.T) {
	needsPermissions(t)
	dir := t.TempDir()
	readOnly := filepath.Join(dir, "read-only")
	noSearch := filepath.Join(dir, "no-search")
	for _, d := range []string{readOnly, noSearch} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	chmod(t, readOnly, 0o555)
	chmod(t, noSearch, 0o600)
	tests := []struct {
		dir      string
		wantErr  bool
		wantPerm bool
	}{
		{dir: dir},
		{dir: readOnly, wantErr: true, wantPerm: true},
		{dir: noSearch, wantErr: true, wantPerm: true},
		{dir: filepath.Join(dir, "missing"), wantErr: true},
	}
	for _, tt := range tests {
		for _, need := range []dirAccess{accessCreate, accessRemove} {
			err := canWrite(tt.dir, need)
			if (err != nil) != tt.wantErr || errors.Is(err, fs.ErrPermission) != tt.wantPerm {
				t.Errorf("canWrite(%q, %v) = %v, want error %v, permission %v", tt.dir, need, err, tt.wantErr, tt.wantPerm)
			}
		}
	}
}

// TestPreflightWithTheSystem checks the decisions on real directories, with the real access
// checks; the directories are taken to be root's, as root requires (see
// TestPreflightRefusesWhatRootRefuses).
func TestPreflightWithTheSystem(t *testing.T) {
	needsPermissions(t)
	tests := []struct {
		name     string
		prepare  func(t *testing.T, parent, goroot string)
		wantPath func(parent, goroot string) string
	}{
		{name: "writable", prepare: func(*testing.T, string, string) {}},
		{name: "parent read-only", prepare: func(t *testing.T, parent, _ string) { chmod(t, parent, 0o555) },
			wantPath: func(parent, _ string) string { return parent }},
		{name: "GOROOT read-only", prepare: func(t *testing.T, _, goroot string) {
			archiveWrite(t, filepath.Join(goroot, "VERSION"), "go1.27.0", 0o644)
			chmod(t, goroot, 0o555)
		}, wantPath: func(_, goroot string) string { return goroot }},
		{name: "a directory in GOROOT read-only", prepare: func(t *testing.T, _, goroot string) {
			archiveWrite(t, filepath.Join(goroot, "pkg", "tool", "x"), "x", 0o644)
			chmod(t, filepath.Join(goroot, "pkg", "tool"), 0o555)
		}, wantPath: func(_, goroot string) string { return filepath.Join(goroot, "pkg", "tool") }},
		{name: "a directory in GOROOT that cannot be read", prepare: func(t *testing.T, _, goroot string) {
			archiveWrite(t, filepath.Join(goroot, "src", "x"), "x", 0o644)
			chmod(t, filepath.Join(goroot, "src"), 0o300)
		}, wantPath: func(_, goroot string) string { return filepath.Join(goroot, "src") }},
		{name: "a read-only file in GOROOT", prepare: func(t *testing.T, _, goroot string) {
			archiveWrite(t, filepath.Join(goroot, "VERSION"), "go1.27.0", 0o444)
		}},
		{name: "a link in GOROOT to a read-only directory", prepare: func(t *testing.T, parent, goroot string) {
			outside := filepath.Join(filepath.Dir(parent), "outside")
			archiveWrite(t, filepath.Join(outside, "x"), "x", 0o644)
			chmod(t, outside, 0o555)
			archiveWrite(t, filepath.Join(goroot, "VERSION"), "go1.27.0", 0o644)
			archiveMakeLink(t, outside, filepath.Join(goroot, "lnk"))
		}},
		{name: "GOROOT behind a directory that cannot be entered", prepare: func(t *testing.T, parent, _ string) { chmod(t, parent, 0o000) },
			wantPath: func(_, goroot string) string { return goroot }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(base, "work")
			goroot := filepath.Join(parent, "go")
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			tt.prepare(t, parent, goroot)
			n := newNativeInstaller()
			n.ownerOf = func(fs.FileInfo) (int, bool) { return 0, true }
			n.lstat = lstatTrustingAbove(parent)
			got, err := n.preflight(PreflightOptions{Kind: KindArchive, GOROOT: goroot, Terminal: true})
			if tt.wantPath == nil {
				if got != ElevationNone || err != nil {
					t.Errorf("preflight() = %v, %v; want no elevation", got, err)
				}
				return
			}
			if got != ElevationSudo || err != nil {
				t.Errorf("preflight() = %v, %v; want sudo", got, err)
			}
			_, err = n.preflight(PreflightOptions{Kind: KindArchive, GOROOT: goroot, NoElevate: true})
			if e, ok := errors.AsType[*ElevationError](err); !ok || e.Path != tt.wantPath(parent, goroot) || !errors.Is(err, fs.ErrPermission) {
				t.Errorf("preflight(no-elevate) error = %v, want %q not writable", err, tt.wantPath(parent, goroot))
			}
		})
	}
}

// TestPreflightRefusesWhatRootRefuses checks, with the system's owners, that a target that needs
// root under a parent of the user is refused before a password is asked for: root, which
// would install there, refuses a parent that someone else could change.
func TestPreflightRefusesWhatRootRefuses(t *testing.T) {
	needsPermissions(t)
	parent := filepath.Join(t.TempDir(), "work")
	if err := os.Mkdir(parent, 0o755); err != nil {
		t.Fatal(err)
	}
	chmod(t, parent, 0o555)
	got, err := Preflight(PreflightOptions{Kind: KindArchive, GOROOT: filepath.Join(parent, "go"), Terminal: true})
	if !errors.Is(err, ErrUnsafeGOROOT) || !strings.Contains(err.Error(), "is owned by user "+strconv.Itoa(os.Geteuid())) || got != ElevationNone {
		t.Errorf("Preflight() = %v, %v; want ErrUnsafeGOROOT for a parent of this user", got, err)
	}
}

// TestRunGoVersion runs a stand-in for go and checks how it is run: in a directory and a
// process group of its own, with goVersionEnv as its whole environment, whatever go-up's is.
func TestRunGoVersion(t *testing.T) {
	tests := []struct {
		name    string
		script  string
		want    string
		wantErr string
	}{
		{name: "version", script: `echo "go version go1.27.5 $(uname -s)/x"`, want: "go1.27.5"},
		{name: "not go version", script: `echo "hello"`, wantErr: "unexpected output"},
		{name: "too much output", script: `echo "go version go1.27.5 x"; head -c 70000 /dev/zero`, wantErr: "unexpected output"},
		{name: "fails", script: `echo broken >&2; exit 3`, wantErr: "exit status 3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "go")
			report := filepath.Join(t.TempDir(), "report")
			// The environment the process received, before the shell adds to it, where the system
			// tells (/proc); env otherwise, without what the shell adds.
			script := "#!/bin/sh\n{ pwd; cut -d' ' -f5 /proc/$$/stat 2>/dev/null || echo none; " +
				"if [ -r /proc/$$/environ ]; then tr '\\0' '\\n' < /proc/$$/environ; else env | grep -v -e '^PWD=' -e '^SHLVL=' -e '^_='; fi; } > '" +
				report + "'\n" + tt.script + "\n"
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			for _, kv := range []string{"GOROOT=/somewhere/else", "GOTOOLCHAIN=go1.30.0", "GOENV=/home/gopher/env", "HOME=/home/gopher",
				"XDG_CONFIG_HOME=/home/gopher/.config", "GOFLAGS=-mod=mod", "PATH=/home/gopher/bin:/usr/bin"} {
				name, value, _ := strings.Cut(kv, "=")
				t.Setenv(name, value)
			}
			var stderr bytes.Buffer
			got, err := runGoVersion(t.Context(), dir, bin, &stderr)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("runGoVersion() = %q, %v; want an error about %q", got, err, tt.wantErr)
				}
			} else if got != tt.want || err != nil {
				t.Errorf("runGoVersion() = %q, %v; want %q", got, err, tt.want)
			}
			data, err := os.ReadFile(report)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) < 2 || lines[0] != dir {
				t.Fatalf("go ran with %q, want it in %s", lines, dir)
			}
			env := slices.Sorted(slices.Values(lines[2:]))
			if want := []string{"GOENV=off", "GOTOOLCHAIN=local", "PATH=/usr/bin:/bin"}; !slices.Equal(env, want) {
				t.Errorf("go ran with the environment %q, want exactly %q", env, want)
			}
			if runtime.GOOS == "linux" && lines[1] == strconv.Itoa(syscall.Getpgrp()) {
				t.Errorf("go ran in the process group of go-up (%s), want one of its own", lines[1])
			}
		})
	}
}

// TestRunGoVersionTimesOut checks that a go that does not answer is stopped with the context.
func TestRunGoVersionTimesOut(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "go")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexec sleep 30\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := runGoVersion(ctx, t.TempDir(), bin, io.Discard); err == nil {
		t.Error("runGoVersion() = nil with an ended context, want an error")
	}
}

func TestRunPrivilegedRefusesAFIFO(t *testing.T) {
	f := newPrivFixture(t)
	fifo := filepath.Join(t.TempDir(), "go.tar.gz")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("cannot create a FIFO: %v", err)
	}
	f.artifact = fifo
	_, err := runPrivileged(t, f.installer(t), t.Context(), f.request(KindArchive).args())
	if !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("runPrivileged() error = %v, want a FIFO refused", err)
	}
	f.assertClean(t)
}

// TestRunPrivilegedReportsTheTemporaryDirectory checks that a private directory that cannot be
// removed is reported, with the outcome of the installation.
func TestRunPrivilegedReportsTheTemporaryDirectory(t *testing.T) {
	needsPermissions(t)
	f := newPrivFixture(t)
	n := f.installer(t)
	var private string
	n.installArchive = func(_ context.Context, opts ArchiveOptions) (ArchiveResult, error) {
		private = filepath.Dir(opts.Artifact)
		chmod(t, f.base, 0o500)
		return ArchiveResult{GOROOT: opts.GOROOT}, nil
	}
	rep, err := runPrivileged(t, n, t.Context(), f.request(KindArchive).args())
	want := []ArchiveWarning{{Code: ArchiveWarnPrivilegedTemp, Detail: private}}
	if err != nil || rep.GOROOT != "/usr/local/go" || len(rep.Warnings) != 1 || rep.Warnings[0] != want[0] {
		t.Errorf("runPrivileged() = %+v, %v; want success with the warning %v", rep, err, want)
	}
}

func TestRunPrivilegedSystemFailures(t *testing.T) {
	needsPermissions(t)
	tests := []struct {
		name    string
		prepare func(t *testing.T, f *privFixture)
		wantMsg string
	}{
		{name: "temporary directory not writable", prepare: func(t *testing.T, f *privFixture) { chmod(t, f.base, 0o500) },
			wantMsg: "create a temporary directory"},
		{name: "artifact not readable", prepare: func(t *testing.T, f *privFixture) { chmod(t, f.artifact, 0o200) },
			wantMsg: "open " + "ARTIFACT"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPrivFixture(t)
			tt.prepare(t, f)
			_, err := runPrivileged(t, f.installer(t), t.Context(), f.request(KindPkg).args())
			want := strings.ReplaceAll(tt.wantMsg, "ARTIFACT", f.artifact)
			if !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), want) {
				t.Errorf("runPrivileged() error = %v, want ErrInstallFailed about %q", err, want)
			}
			f.assertClean(t)
		})
	}
}

// TestOpenArtifactFlags checks what the flags the artifact is opened with guard against when it
// is replaced between the inspection and the opening: a symbolic link is not followed, and a
// FIFO without a writer does not block.
func TestOpenArtifactFlags(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	archiveWrite(t, target, "data", 0o644)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if f, err := os.OpenFile(link, openArtifactFlags, 0); err == nil {
		_ = f.Close()
		t.Error("a symbolic link was followed")
	}
	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("cannot create a FIFO: %v", err)
	}
	opened := make(chan error, 1)
	go func() {
		f, err := os.OpenFile(fifo, openArtifactFlags, 0)
		if err == nil {
			_ = f.Close()
		}
		opened <- err
	}()
	select {
	case err := <-opened:
		if err != nil && !errors.Is(err, syscall.ENXIO) {
			t.Errorf("opening a FIFO without a writer = %v, want it opened or refused with ENXIO", err)
		}
	case <-time.After(5 * time.Second):
		// Unblock the opening so that the goroutine ends.
		if w, err := os.OpenFile(fifo, os.O_WRONLY, 0); err == nil {
			_ = w.Close()
		}
		t.Error("opening a FIFO without a writer blocked")
	}
}

// TestRunGoVersionDoesNotWaitForDescendants checks that a process that go leaves behind with its
// output open does not keep the installation waiting.
func TestRunGoVersionDoesNotWaitForDescendants(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "go")
	pidFile := filepath.Join(dir, "pid")
	script := "#!/bin/sh\necho $$ > '" + pidFile + "'\nsleep 20 &\necho 'go version go1.27.5 x'\n"
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// go runs in a process group of its own, with the same number as its process.
		if data, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
				_ = syscall.Kill(-pid, syscall.SIGKILL)
			}
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := runGoVersion(t.Context(), dir, bin, io.Discard)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Error("runGoVersion() = nil, want the output that was not closed reported")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runGoVersion() waited for a process that go left behind")
	}
}

// TestInstallMSIPrivateReportsTheDirectory checks that a private copy of an .msi that cannot be
// removed is reported, with the outcome of the installation.
func TestInstallMSIPrivateReportsTheDirectory(t *testing.T) {
	needsPermissions(t)
	f, n, _ := msiFixture(t)
	var private string
	n.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
		path, _, _ := strings.Cut(strings.TrimPrefix(msiCmdLine(cmd), `"`+testMSIExec+`" /i "`), `"`)
		private = filepath.Dir(path)
		chmod(t, f.base, 0o500)
		return 0, nil
	}
	res, err := n.installMSI(t.Context(), f.msiOptions(true), NativeResult{})
	want := NativeResult{Status: NativeInstalled, Warnings: []ArchiveWarning{{Code: ArchiveWarnPrivilegedTemp, Detail: private}}}
	if err != nil || !reflect.DeepEqual(res, want) {
		t.Errorf("installMSI() = %+v, %v; want %+v", res, err, want)
	}
}
