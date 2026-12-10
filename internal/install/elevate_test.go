package install

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/odinnordico/go-up/internal/download"
)

func TestPreflight(t *testing.T) {
	denied := &fs.PathError{Op: "access", Path: "dir", Err: syscall.EACCES}
	readOnly := &fs.PathError{Op: "access", Path: "dir", Err: syscall.EROFS}
	immutable := &fs.PathError{Op: "access", Path: "dir", Err: syscall.EPERM}
	tests := []struct {
		name     string
		goos     string
		root     bool
		elevated bool
		kind     Kind
		silent   bool
		layout   string // what GOROOT is: absent, dir, tree (with directories and a link), file, link, orphan (no parent) or empty
		deny     string // which directory cannot be changed: parent, goroot, sub (in the tree) or outside (where its link leads)
		denyErr  error  // the error for it, denied by default
		owner    int    // the owner of the parent of GOROOT, root by default
		noLstat  bool   // the parent of GOROOT cannot be inspected for its owner
		maxWalk  int
		noElev   bool
		terminal bool

		want       Elevation
		wantReason ElevationReason
		wantPath   string // parent, goroot or sub
		wantPlain  bool
		wantUnsafe bool
	}{
		{name: "archive, writable", goos: "linux", kind: KindArchive, layout: "absent", terminal: true, want: ElevationNone},
		{name: "archive, parent denied, terminal", goos: "linux", kind: KindArchive, layout: "absent", deny: "parent", terminal: true, want: ElevationSudo},
		{name: "archive, parent denied, no terminal", goos: "linux", kind: KindArchive, layout: "absent", deny: "parent", want: ElevationSudoNonInteractive},
		{name: "archive, parent denied, no-elevate", goos: "linux", kind: KindArchive, layout: "absent", deny: "parent", noElev: true, terminal: true,
			wantReason: ElevationGOROOTNotWritable, wantPath: "parent"},
		{name: "archive, GOROOT denied", goos: "darwin", kind: KindArchive, layout: "dir", deny: "goroot", terminal: true, want: ElevationSudo},
		{name: "archive, GOROOT denied, no-elevate", goos: "linux", kind: KindArchive, layout: "dir", deny: "goroot", noElev: true,
			wantReason: ElevationGOROOTNotWritable, wantPath: "goroot"},
		{name: "archive, a directory in GOROOT denied", goos: "linux", kind: KindArchive, layout: "tree", deny: "sub", terminal: true, want: ElevationSudo},
		{name: "archive, a directory in GOROOT denied, no-elevate", goos: "darwin", kind: KindArchive, layout: "tree", deny: "sub", noElev: true,
			wantReason: ElevationGOROOTNotWritable, wantPath: "sub"},
		{name: "archive, a link in GOROOT is not followed", goos: "linux", kind: KindArchive, layout: "tree", deny: "outside", want: ElevationNone},
		{name: "archive, the walk ends before the denied directory", goos: "linux", kind: KindArchive, layout: "tree", deny: "sub", maxWalk: 4, want: ElevationNone},
		{name: "archive, the walk ends at the denied directory", goos: "linux", kind: KindArchive, layout: "tree", deny: "sub", maxWalk: 5, terminal: true, want: ElevationSudo},
		{name: "archive, GOROOT denied, the walk stops there", goos: "linux", kind: KindArchive, layout: "tree", deny: "goroot", terminal: true, want: ElevationSudo},
		{name: "archive, link to a denied parent", goos: "linux", kind: KindArchive, layout: "link", deny: "parent", noElev: true,
			wantReason: ElevationGOROOTNotWritable, wantPath: "parent"},
		{name: "archive, a file is not checked", goos: "linux", kind: KindArchive, layout: "file", deny: "goroot", want: ElevationNone},
		{name: "archive, read-only file system", goos: "linux", kind: KindArchive, layout: "absent", deny: "parent", denyErr: readOnly, want: ElevationNone},
		{name: "archive, immutable parent", goos: "linux", kind: KindArchive, layout: "absent", deny: "parent", denyErr: immutable, want: ElevationNone},
		{name: "archive, immutable directory in GOROOT", goos: "darwin", kind: KindArchive, layout: "tree", deny: "sub", denyErr: immutable, want: ElevationNone},
		{name: "archive, no parent", goos: "linux", kind: KindArchive, layout: "orphan", want: ElevationNone},
		{name: "archive, no GOROOT", goos: "linux", kind: KindArchive, layout: "empty", want: ElevationNone},
		{name: "archive, parent of a user, denied", goos: "linux", kind: KindArchive, layout: "dir", deny: "goroot", owner: 1000, terminal: true, wantUnsafe: true},
		{name: "archive, parent of a user, denied, no-elevate", goos: "darwin", kind: KindArchive, layout: "absent", deny: "parent", owner: 1000, noElev: true, wantUnsafe: true},
		{name: "archive, parent of a user, writable", goos: "linux", kind: KindArchive, layout: "dir", owner: 1000, want: ElevationNone},
		{name: "archive, parent that cannot be inspected, left to root", goos: "linux", kind: KindArchive, layout: "absent", deny: "parent", noLstat: true, terminal: true, want: ElevationSudo},
		{name: "archive as root", goos: "linux", root: true, kind: KindArchive, layout: "absent", deny: "parent", noElev: true, want: ElevationNone},
		{name: "archive as root, parent of a user", goos: "linux", root: true, kind: KindArchive, layout: "absent", deny: "parent", owner: 1000, want: ElevationNone},
		{name: "pkg GUI", goos: "darwin", kind: KindPkg, noElev: true, want: ElevationNone},
		{name: "silent pkg, terminal", goos: "darwin", kind: KindPkg, silent: true, terminal: true, want: ElevationSudo},
		{name: "silent pkg, no terminal", goos: "darwin", kind: KindPkg, silent: true, want: ElevationSudoNonInteractive},
		{name: "silent pkg, no-elevate", goos: "darwin", kind: KindPkg, silent: true, noElev: true, wantReason: ElevationSilentPkg},
		{name: "silent pkg as root", goos: "darwin", root: true, kind: KindPkg, silent: true, noElev: true, want: ElevationNone},
		{name: "Windows archive denied", goos: "windows", kind: KindArchive, layout: "absent", deny: "parent", terminal: true,
			wantReason: ElevationGOROOTNotWritable, wantPath: "parent"},
		{name: "Windows archive, a directory in GOROOT denied", goos: "windows", kind: KindArchive, layout: "tree", deny: "sub", terminal: true,
			wantReason: ElevationGOROOTNotWritable, wantPath: "sub"},
		{name: "Windows archive, writable", goos: "windows", kind: KindArchive, layout: "dir", want: ElevationNone},
		{name: "Windows msi", goos: "windows", kind: KindMSI, want: ElevationNone},
		{name: "Windows silent msi, not elevated", goos: "windows", kind: KindMSI, silent: true, terminal: true, wantReason: ElevationSilentMSI},
		{name: "Windows silent msi, elevated", goos: "windows", elevated: true, kind: KindMSI, silent: true, want: ElevationNone},
		{name: "pkg on Linux", goos: "linux", kind: KindPkg, wantPlain: true},
		{name: "pkg on Windows", goos: "windows", kind: KindPkg, wantPlain: true},
		{name: "msi on macOS", goos: "darwin", kind: KindMSI, wantPlain: true},
		{name: "unknown kind", goos: "linux", kind: "deb", wantPlain: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(base, "work")
			goroot := filepath.Join(parent, "go")
			resolved := goroot
			if err := os.Mkdir(parent, 0o755); err != nil {
				t.Fatal(err)
			}
			outside := filepath.Join(base, "outside")
			switch tt.layout {
			case "dir":
				archiveWrite(t, filepath.Join(goroot, "VERSION"), "go1.27.0", 0o644)
			case "tree":
				archiveWrite(t, filepath.Join(goroot, "VERSION"), "go1.27.0", 0o644)
				archiveWrite(t, filepath.Join(goroot, "src", "pkg", "a.go"), "package a", 0o644)
				archiveWrite(t, filepath.Join(outside, "sub", "x"), "x", 0o644)
				archiveMakeLink(t, outside, filepath.Join(goroot, "lnk"))
			case "file":
				archiveWrite(t, goroot, "go", 0o644)
			case "link":
				resolved = filepath.Join(base, "real", "go")
				archiveWrite(t, filepath.Join(resolved, "VERSION"), "go1.27.0", 0o644)
				archiveMakeLink(t, resolved, goroot)
			case "orphan":
				goroot = filepath.Join(base, "missing", "go")
			case "empty":
				goroot = ""
			}
			paths := map[string]string{"parent": filepath.Dir(resolved), "goroot": resolved, "sub": filepath.Join(resolved, "src", "pkg"), "outside": outside}
			denyErr := tt.denyErr
			if denyErr == nil {
				denyErr = denied
			}
			type check struct {
				dir  string
				need dirAccess
			}
			var checked []check
			n := testNative(t, tt.goos)
			n.euid = func() int { return map[bool]int{true: 0, false: 1000}[tt.root] }
			n.elevated = func() bool { return tt.elevated }
			n.canWrite = func(dir string, need dirAccess) error {
				checked = append(checked, check{dir, need})
				if tt.deny != "" && dir == paths[tt.deny] {
					return denyErr
				}
				return nil
			}
			// Only the parent's owner is in question; everything above it is root's.
			n.ownerOf = statOwner
			n.lstat = func(name string) (fs.FileInfo, error) {
				owner := 0
				if name == paths["parent"] {
					if tt.noLstat {
						return nil, &fs.PathError{Op: "lstat", Path: name, Err: syscall.EIO}
					}
					owner = tt.owner
				}
				return statInfo{name: filepath.Base(name), mode: fs.ModeDir | 0o755, uid: owner}, nil
			}
			if tt.goos == "windows" {
				n.ownerOf = func(fs.FileInfo) (int, bool) { return 0, false }
			}
			if tt.maxWalk != 0 {
				n.maxWalk = tt.maxWalk
			}
			got, err := n.preflight(PreflightOptions{Kind: tt.kind, Silent: tt.silent, GOROOT: goroot, NoElevate: tt.noElev, Terminal: tt.terminal})

			switch {
			case tt.wantPlain:
				if err == nil || errors.Is(err, ErrElevationRequired) {
					t.Errorf("preflight() = %v, %v; want a plain error", got, err)
				}
			case tt.wantUnsafe:
				if !errors.Is(err, ErrUnsafeGOROOT) || errors.Is(err, ErrElevationRequired) || !strings.Contains(err.Error(), paths["parent"]+" is owned by user 1000") {
					t.Errorf("preflight() = %v, %v; want ErrUnsafeGOROOT for the parent of another user", got, err)
				}
			case tt.wantReason != "":
				e, ok := errors.AsType[*ElevationError](err)
				if !ok || e.Reason != tt.wantReason || e.Path != paths[tt.wantPath] || !errors.Is(err, ErrElevationRequired) {
					t.Errorf("preflight() error = %v, want %s for %q", err, tt.wantReason, paths[tt.wantPath])
				}
				if tt.wantPath != "" && !errors.Is(err, fs.ErrPermission) {
					t.Errorf("preflight() error = %v, want it to wrap the permission error", err)
				}
			case err != nil || got != tt.want:
				t.Errorf("preflight() = %v, %v; want %v", got, err, tt.want)
			}
			for _, c := range checked {
				if want := map[bool]dirAccess{true: accessCreate, false: accessRemove}[c.dir == paths["parent"]]; c.need != want {
					t.Errorf("checked %q for %v, want %v", c.dir, c.need, want)
				}
				// A directory reached through a link resolves elsewhere.
				if real, err := filepath.EvalSymlinks(c.dir); err != nil || real != c.dir {
					t.Errorf("checked %q, which is not a directory of the installation (%q, %v)", c.dir, real, err)
				}
				if tt.layout == "absent" && c.dir == goroot {
					t.Errorf("checked %q, which does not exist", goroot)
				}
			}
			// The first directory that needs root ends the walk.
			if got != ElevationNone || err != nil {
				if denied := paths[tt.deny]; tt.deny != "" && len(checked) > 0 && checked[len(checked)-1].dir != denied && tt.denyErr == nil {
					t.Errorf("checked %q after %q, which needs root", checked[len(checked)-1].dir, denied)
				}
			}
		})
	}
}

func TestSudoArgs(t *testing.T) {
	self := `/home/Jane Doe/go/bin/go-up`
	sum := strings.Repeat("c", 64)
	pkg := privilegedRequest{Kind: KindPkg, Artifact: "/var/folders/T/go-up 1/go.pkg", SHA256: sum}
	tests := []struct {
		el   Elevation
		want []string
	}{
		{ElevationSudo, []string{"sudo", "--", self, "__install", "--kind=pkg", "--artifact=/var/folders/T/go-up 1/go.pkg", "--sha256=" + sum}},
		{ElevationSudoNonInteractive, []string{"sudo", "-n", "--", self, "__install", "--kind=pkg", "--artifact=/var/folders/T/go-up 1/go.pkg", "--sha256=" + sum}},
	}
	for _, tt := range tests {
		if got := sudoArgs(self, tt.el, pkg); !slices.Equal(got, tt.want) {
			t.Errorf("sudoArgs(%v) = %q, want %q", tt.el, got, tt.want)
		}
	}
}

// sudoRun returns a run function that checks the sudo command and answers with out, code and err.
func sudoRun(t *testing.T, out string, code int, err error) func(context.Context, *exec.Cmd) (int, error) {
	return func(ctx context.Context, cmd *exec.Cmd) (int, error) {
		if cmd.Args[0] != "sudo" || !slices.Contains(cmd.Args, PrivilegedCommand) {
			t.Errorf("ran %q, want sudo with the privileged step", cmd.Args)
		}
		if ctx.Done() != nil {
			t.Error("sudo runs with a context that can end, which would abandon the privileged step")
		}
		if _, ok := cmd.Stdout.(*boundedBuffer); !ok || cmd.Stderr != os.Stderr || cmd.WaitDelay != time.Second {
			t.Error("sudo does not write its result to a bounded buffer and the rest to stderr")
		}
		if _, werr := io.WriteString(cmd.Stdout, out); werr != nil {
			t.Fatal(werr)
		}
		return code, err
	}
}

func TestElevateOutcomes(t *testing.T) {
	notFound := &exec.Error{Name: "sudo", Err: exec.ErrNotFound}
	tests := []struct {
		name       string
		out        string
		code       int
		runErr     error
		want       ArchiveResult
		wantErr    []error
		notErr     error
		wantReason ElevationReason
		wantMsg    string
	}{
		{name: "installed", out: `{"status":"ok","goroot":"/usr/local/go"}` + "\n", want: ArchiveResult{GOROOT: "/usr/local/go"}},
		{name: "failed", out: `{"status":"error","error":{"codes":["unsafe_goroot"],"message":"m"}}`, wantErr: []error{ErrUnsafeGOROOT}},
		{name: "a report is trusted whatever the status", out: `{"status":"ok","signal":"SIGINT"}`, code: 1, want: ArchiveResult{Signal: syscall.SIGINT}},
		{name: "a report is trusted whatever the error", out: `{"status":"ok"}`, code: -1, runErr: errors.New("signal: killed")},
		{name: "sudo refused", code: 1, wantErr: []error{ErrElevationRequired}, wantReason: ElevationSudoFailed, wantMsg: "sudo exited with status 1"},
		{name: "sudo missing", code: -1, runErr: notFound, wantErr: []error{ErrElevationRequired, exec.ErrNotFound}, wantReason: ElevationSudoFailed},
		{name: "step crashed", code: 2, wantErr: []error{ErrInstallFailed}, notErr: ErrElevationRequired, wantMsg: "status 2 and no result"},
		{name: "step could not write its result", code: PrivilegedNoResultStatus, wantErr: []error{ErrInstallFailed}, notErr: ErrElevationRequired,
			wantMsg: "the privileged step: it could not write its result"},
		{name: "step said nothing", code: 0, wantErr: []error{ErrInstallFailed}, notErr: ErrElevationRequired, wantMsg: "status 0 and no result"},
		{name: "sudo killed", code: -1, runErr: errors.New("signal: killed"), wantErr: []error{ErrInstallFailed}, notErr: ErrElevationRequired, wantMsg: "killed"},
		{name: "a result of 1 MiB", out: strings.Repeat(" ", 1<<20-len(`{"status":"ok"}`)) + `{"status":"ok"}`},
		{name: "too much output", out: strings.Repeat(" ", 1<<20) + `{"status":"ok"}`, wantErr: []error{ErrInstallFailed}, wantMsg: "larger than"},
		{name: "invalid report", out: `{"status":"ok"}{"status":"ok"}`, wantErr: []error{ErrInstallFailed}, wantMsg: "read the result"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "linux")
			n.run = sudoRun(t, tt.out, tt.code, tt.runErr)
			f := newPrivFixture(t)
			rep, err := n.elevate(t.Context(), ElevationSudo, f.request(KindArchive))
			if tt.wantErr == nil && err != nil {
				t.Fatalf("elevate() error = %v", err)
			}
			for _, w := range tt.wantErr {
				if !errors.Is(err, w) {
					t.Errorf("elevate() error = %v, want %v", err, w)
				}
			}
			if tt.notErr != nil && errors.Is(err, tt.notErr) {
				t.Errorf("elevate() error = %v, want it not to be %v", err, tt.notErr)
			}
			if e, ok := errors.AsType[*ElevationError](err); tt.wantReason != "" && (!ok || e.Reason != tt.wantReason) {
				t.Errorf("elevate() error = %v, want %s", err, tt.wantReason)
			}
			if tt.wantMsg != "" && !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("elevate() error = %v, want it to say %q", err, tt.wantMsg)
			}
			if rep.GOROOT != tt.want.GOROOT || rep.Signal != tt.want.Signal {
				t.Errorf("elevate() = %+v, want %+v", rep, tt.want)
			}
		})
	}
}

// TestElevateInterrupted checks that an interruption is reported as such, before sudo or when
// sudo stopped without a result, rather than as a failure of sudo.
func TestElevateInterrupted(t *testing.T) {
	f := newPrivFixture(t)
	t.Run("before sudo", func(t *testing.T) {
		n := testNative(t, "linux")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := n.elevate(ctx, ElevationSudo, f.request(KindArchive)); !errors.Is(err, context.Canceled) {
			t.Errorf("elevate() error = %v, want context.Canceled without running sudo", err)
		}
	})
	t.Run("at the password prompt", func(t *testing.T) {
		n := testNative(t, "linux")
		ctx, cancel := context.WithCancel(t.Context())
		n.run = func(context.Context, *exec.Cmd) (int, error) { cancel(); return 1, nil }
		_, err := n.elevate(ctx, ElevationSudo, f.request(KindArchive))
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrElevationRequired) {
			t.Errorf("elevate() error = %v, want context.Canceled", err)
		}
	})
	t.Run("a report wins", func(t *testing.T) {
		n := testNative(t, "linux")
		ctx, cancel := context.WithCancel(t.Context())
		n.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
			cancel()
			_, _ = io.WriteString(cmd.Stdout, `{"status":"ok","goroot":"/usr/local/go","signal":"SIGINT"}`)
			return 0, nil
		}
		rep, err := n.elevate(ctx, ElevationSudo, f.request(KindArchive))
		if err != nil || rep.Signal != syscall.SIGINT || rep.GOROOT != "/usr/local/go" {
			t.Errorf("elevate() = %+v, %v; want the step's report", rep, err)
		}
	})
}

func TestElevateRefusesBeforeSudo(t *testing.T) {
	f := newPrivFixture(t)
	valid := f.request(KindArchive)
	broken := valid
	broken.SHA256 = "ABC"
	located := errors.New("no /proc")
	tests := []struct {
		name       string
		el         Elevation
		req        privilegedRequest
		executable func() (string, error)
		wantErr    error
	}{
		{name: "no elevation", el: ElevationNone, req: valid},
		{name: "unknown elevation", el: 7, req: valid},
		{name: "invalid request", el: ElevationSudo, req: broken},
		{name: "go-up not located", el: ElevationSudo, req: valid, executable: func() (string, error) { return "", located }, wantErr: located},
		{name: "go-up gone", el: ElevationSudo, req: valid, executable: func() (string, error) { return "/nonexistent/go-up", nil }, wantErr: fs.ErrNotExist},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "linux")
			if tt.executable != nil {
				n.executable = tt.executable
			}
			_, err := n.elevate(t.Context(), tt.el, tt.req)
			if err == nil || tt.wantErr != nil && (!errors.Is(err, tt.wantErr) || !errors.Is(err, ErrInstallFailed)) {
				t.Errorf("elevate() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

// TestElevateRunsTheResolvedExecutable checks that sudo runs go-up by the path its links lead
// to.
func TestElevateRunsTheResolvedExecutable(t *testing.T) {
	n := testNative(t, "linux")
	target, err := n.executable()
	if err != nil {
		t.Fatal(err)
	}
	target, err = filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "go-up-link")
	archiveMakeLink(t, target, link)
	n.executable = func() (string, error) { return link, nil }
	var args []string
	n.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
		args = cmd.Args
		_, _ = io.WriteString(cmd.Stdout, `{"status":"ok"}`)
		return 0, nil
	}
	f := newPrivFixture(t)
	if _, err := n.elevate(t.Context(), ElevationSudoNonInteractive, f.request(KindPkg)); err != nil {
		t.Fatal(err)
	}
	want := append([]string{"sudo", "-n", "--", target, "__install"}, f.request(KindPkg).args()...)
	if !slices.Equal(args, want) {
		t.Errorf("ran %q, want %q", args, want)
	}
}

// childStep returns a privileged step that installs with the archive fixture f, and a run
// function that runs it in this process in place of sudo, checking the sudo command.
func childStep(t *testing.T, f *archiveFixture, self string) (*nativeInstaller, func(context.Context, *exec.Cmd) (int, error)) {
	child := testNative(t, "linux")
	child.euid = os.Geteuid // the owner of the temporary directory, whoever runs the tests
	base := t.TempDir()
	if err := os.Chmod(base, 0o700); err != nil {
		t.Fatal(err)
	}
	child.tempBase = func() string { return base }
	child.installArchive = f.installer().install
	child.runGoVersion = func(_ context.Context, _, goBinary string, _ io.Writer) (string, error) {
		// The version is the first line of VERSION, as go reports it.
		data, err := os.ReadFile(filepath.Join(filepath.Dir(filepath.Dir(goBinary)), "VERSION"))
		version, _, _ := strings.Cut(string(data), "\n")
		return version, err
	}
	return child, func(ctx context.Context, cmd *exec.Cmd) (int, error) {
		i := slices.Index(cmd.Args, PrivilegedCommand)
		if i < 0 || !slices.Equal(cmd.Args[:i], []string{"sudo", "--", self}) {
			t.Fatalf("ran %q, want sudo -- %s %s", cmd.Args, self, PrivilegedCommand)
		}
		if err := child.runPrivileged(ctx, cmd.Args[i+1:], cmd.Stdout, io.Discard); err != nil {
			t.Fatal(err)
		}
		if entries, _ := os.ReadDir(base); len(entries) != 0 {
			t.Errorf("the privileged step left %v", entries)
		}
		return 0, nil
	}
}

// TestInstallArchiveElevatedEndToEnd runs the unprivileged and the privileged side together,
// with the privileged one in this process instead of under sudo.
func TestInstallArchiveElevatedEndToEnd(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, f *archiveFixture, opts *ArchiveOptions, el *ElevateOptions)
		wantErr error
	}{
		{name: "update", prepare: func(t *testing.T, f *archiveFixture, _ *ArchiveOptions, _ *ElevateOptions) {
			f.writeGoRoot(t, f.goroot, "go1.27.0")
		}},
		{name: "fresh install", prepare: func(*testing.T, *archiveFixture, *ArchiveOptions, *ElevateOptions) {}},
		{name: "the guard applies again", prepare: func(t *testing.T, f *archiveFixture, opts *ArchiveOptions, _ *ElevateOptions) {
			opts.GOROOT = f.home
		}, wantErr: ErrUnsafeGOROOT},
		{name: "the copy is checked", prepare: func(t *testing.T, _ *archiveFixture, _ *ArchiveOptions, el *ElevateOptions) {
			el.SHA256 = strings.Repeat("0", 64)
		}, wantErr: download.ErrChecksumMismatch},
		{name: "the version is checked", prepare: func(t *testing.T, _ *archiveFixture, opts *ArchiveOptions, _ *ElevateOptions) {
			opts.Version = "go1.27.4"
		}, wantErr: ErrVerificationFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			data := archiveTarGz(t, archiveGoEntries("go1.27.5"))
			sum := sha256.Sum256(data)
			opts := ArchiveOptions{Artifact: f.artifact(t, data), Format: ArchiveFormatTarGz, GOROOT: f.goroot, Home: f.home, Version: "go1.27.5"}
			el := ElevateOptions{Elevation: ElevationSudo, SHA256: hex.EncodeToString(sum[:])}
			tt.prepare(t, f, &opts, &el)

			parent := testNative(t, "linux")
			self, _ := parent.executable()
			self, _ = filepath.EvalSymlinks(self)
			_, parent.run = childStep(t, f, self)
			res, err := parent.installArchiveElevated(t.Context(), opts, el)

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("installArchiveElevated() error = %v, want %v", err, tt.wantErr)
				}
				return
			}
			if err != nil || res.GOROOT != f.goroot || res.BackupPath != "" || res.Signal != nil {
				t.Fatalf("installArchiveElevated() = %+v, %v; want %q installed", res, err, f.goroot)
			}
			if got, _ := os.ReadFile(filepath.Join(f.goroot, "VERSION")); !strings.HasPrefix(string(got), "go1.27.5") {
				t.Errorf("VERSION is %q, want go1.27.5", got)
			}
		})
	}
}

func TestInstallArchiveElevatedRequest(t *testing.T) {
	sum := strings.Repeat("d", 64)
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	tgz, zip, goroot, home := testAbs("/tmp/go.tar.gz"), testAbs("/tmp/go.zip"), testAbs("/usr/local/go"), testAbs("/Users/gopher")
	tests := []struct {
		name     string
		opts     ArchiveOptions
		el       Elevation // ElevationSudo by default
		homeDir  func() (string, error)
		wantArgs []string
	}{
		{
			name: "relative paths are made absolute",
			opts: ArchiveOptions{Artifact: filepath.FromSlash("dl/go.tar.gz"), Format: ArchiveFormatTarGz, GOROOT: "sdk", Home: home, Version: "go1.27.5"},
			wantArgs: []string{"--kind=archive", "--artifact=" + filepath.Join(wd, "dl", "go.tar.gz"), "--sha256=" + sum, "--format=tar.gz",
				"--goroot=" + filepath.Join(wd, "sdk"), "--version=go1.27.5", "--home=" + home},
		},
		{
			name:    "the home of this user by default",
			opts:    ArchiveOptions{Artifact: tgz, Format: ArchiveFormatTarGz, GOROOT: goroot, Version: "go1.27.5"},
			homeDir: func() (string, error) { return home + string(filepath.Separator), nil },
			wantArgs: []string{"--kind=archive", "--artifact=" + tgz, "--sha256=" + sum, "--format=tar.gz",
				"--goroot=" + goroot, "--version=go1.27.5", "--home=" + home},
		},
		{
			name:    "no home",
			opts:    ArchiveOptions{Artifact: tgz, Format: ArchiveFormatTarGz, GOROOT: goroot, Version: "go1.27.5"},
			homeDir: func() (string, error) { return "", errors.New("$HOME is not defined") },
			wantArgs: []string{"--kind=archive", "--artifact=" + tgz, "--sha256=" + sum, "--format=tar.gz",
				"--goroot=" + goroot, "--version=go1.27.5"},
		},
		{
			name: "a zip, without a terminal",
			opts: ArchiveOptions{Artifact: zip, Format: ArchiveFormatZip, GOROOT: goroot, Home: home, Version: "go1.27rc1"},
			el:   ElevationSudoNonInteractive,
			wantArgs: []string{"--kind=archive", "--artifact=" + zip, "--sha256=" + sum, "--format=zip",
				"--goroot=" + goroot, "--version=go1.27rc1", "--home=" + home},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "linux")
			if tt.homeDir != nil {
				n.homeDir = tt.homeDir
			}
			el := cmp.Or(tt.el, ElevationSudo)
			var sudo, args []string
			n.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
				i := slices.Index(cmd.Args, PrivilegedCommand)
				sudo, args = cmd.Args[:i], cmd.Args[i+1:]
				_, _ = io.WriteString(cmd.Stdout, `{"status":"ok"}`)
				return 0, nil
			}
			if _, err := n.installArchiveElevated(t.Context(), tt.opts, ElevateOptions{Elevation: el, SHA256: sum}); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(args, tt.wantArgs) {
				t.Errorf("arguments %q, want %q", args, tt.wantArgs)
			}
			if slices.Contains(sudo, "-n") != (el == ElevationSudoNonInteractive) {
				t.Errorf("sudo ran as %q for elevation %v", sudo, el)
			}
		})
	}

	n := testNative(t, "linux")
	if _, err := n.installArchiveElevated(t.Context(), ArchiveOptions{Artifact: tgz, Format: ArchiveFormatTarGz, Version: "go1.27.5"},
		ElevateOptions{Elevation: ElevationSudo, SHA256: sum}); !errors.Is(err, ErrUnsafeGOROOT) {
		t.Errorf("installArchiveElevated() without GOROOT error = %v, want ErrUnsafeGOROOT before sudo", err)
	}
}

// TestInstallPkgSilentElevated runs a silent .pkg through sudo, with the privileged step in this
// process instead of under sudo.
func TestInstallPkgSilentElevated(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a .pkg needs a macOS path, and the privileged step a path of the system it runs on")
	}
	tests := []struct {
		name       string
		code       int
		signal     os.Signal
		keepTemp   bool      // the private directory of the step cannot be removed
		el         Elevation // ElevationSudo by default
		unclean    bool      // the artifact's path is not clean
		wantStatus NativeStatus
		wantExit   int
	}{
		{name: "installed", wantStatus: NativeInstalled},
		{name: "installed without a terminal", el: ElevationSudoNonInteractive, wantStatus: NativeInstalled},
		{name: "installed from a path that is not clean", unclean: true, wantStatus: NativeInstalled},
		{name: "installed with a held signal", signal: syscall.SIGINT, wantStatus: NativeInstalled},
		{name: "installed, with a directory left", keepTemp: true, wantStatus: NativeInstalled},
		{name: "installer fails", code: 1, wantExit: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.keepTemp {
				needsPermissions(t)
			}
			f := newPrivFixture(t)
			child := f.installer(t)
			child.holdSignals = func() func() os.Signal { return func() os.Signal { return tt.signal } }
			var installed []string
			child.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
				installed = cmd.Args
				if tt.keepTemp {
					chmod(t, f.base, 0o500)
				}
				return tt.code, nil
			}
			el := cmp.Or(tt.el, ElevationSudo)
			parent := testNative(t, "darwin")
			parent.run = func(ctx context.Context, cmd *exec.Cmd) (int, error) {
				i := slices.Index(cmd.Args, PrivilegedCommand)
				if slices.Contains(cmd.Args[:i], "-n") != (el == ElevationSudoNonInteractive) {
					t.Errorf("sudo ran as %q for elevation %v", cmd.Args[:i], el)
				}
				if !slices.Contains(cmd.Args[i+1:], "--artifact="+f.artifact) {
					t.Errorf("the step was asked %q, want the clean path %s", cmd.Args[i+1:], f.artifact)
				}
				if err := child.runPrivileged(ctx, cmd.Args[i+1:], cmd.Stdout, io.Discard); err != nil {
					t.Fatal(err)
				}
				return 0, nil
			}
			artifact := f.artifact
			if tt.unclean {
				sep := string(filepath.Separator)
				artifact = filepath.Dir(f.artifact) + sep + "." + sep + sep + filepath.Base(f.artifact)
			}
			res, err := parent.installNative(t.Context(), NativeOptions{
				Kind: KindPkg, Artifact: artifact, SHA256: f.sum, Silent: true, Elevation: el, InstalledVersion: noGo,
			})
			if len(installed) != 5 || installed[0] != installerPath || filepath.Dir(filepath.Dir(installed[2])) != f.base {
				t.Errorf("installer ran as %q, want it on the private copy", installed)
			}
			if exit, ok := errors.AsType[*InstallerExitError](err); tt.wantExit != 0 && (!ok || exit.Code != tt.wantExit || !errors.Is(err, ErrInstallFailed)) ||
				tt.wantExit == 0 && err != nil {
				t.Errorf("installNative() error = %v, want installer's status %d", err, tt.wantExit)
			}
			if res.Status != tt.wantStatus || res.Signal != tt.signal || res.KeepArtifact || res.Notes != nil {
				t.Errorf("installNative() = %+v, want status %q and signal %v", res, tt.wantStatus, tt.signal)
			}
			if tt.keepTemp {
				if len(res.Warnings) != 1 || res.Warnings[0].Code != ArchiveWarnPrivilegedTemp || filepath.Dir(res.Warnings[0].Detail) != f.base {
					t.Errorf("warnings %v, want the directory of the step that was left", res.Warnings)
				}
				return
			}
			if res.Warnings != nil {
				t.Errorf("warnings %v, want none", res.Warnings)
			}
			f.assertClean(t)
		})
	}
}
