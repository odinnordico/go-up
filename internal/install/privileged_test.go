package install

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/odinnordico/go-up/internal/download"
)

// privFixture is an artifact the user downloaded, with its digest, and the directory the
// privileged step makes its private copy in.
type privFixture struct {
	artifact string
	data     []byte
	sum      string
	base     string
}

func newPrivFixture(t *testing.T) *privFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &privFixture{
		artifact: filepath.Join(t.TempDir(), "go1.27.5.linux-amd64.tar.gz"),
		data:     []byte("the verified artifact"),
		base:     base,
	}
	sum := sha256.Sum256(f.data)
	f.sum = hex.EncodeToString(sum[:])
	if err := os.WriteFile(f.artifact, f.data, 0o644); err != nil {
		t.Fatal(err)
	}
	// Whatever the umask, the directory is private, as the step requires.
	if err := os.Chmod(f.base, 0o700); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *privFixture) request(kind Kind) privilegedRequest {
	r := privilegedRequest{Kind: kind, Artifact: f.artifact, SHA256: f.sum}
	if kind == KindArchive {
		r.Format, r.GOROOT, r.Version, r.Home = ArchiveFormatTarGz, testAbs("/usr/local/go"), "go1.27.5", testAbs("/home/gopher")
	}
	return r
}

// installer returns a native installer whose privileged step copies into f.base.
func (f *privFixture) installer(t *testing.T) *nativeInstaller {
	n := testNative(t, runtime.GOOS)
	n.euid = os.Geteuid // the owner of the temporary directory, whoever runs the tests
	n.tempBase = func() string { return f.base }
	n.installArchive = func(context.Context, ArchiveOptions) (ArchiveResult, error) {
		t.Error("unexpected archive installation")
		return ArchiveResult{}, errors.New("unexpected archive installation")
	}
	return n
}

// assertClean fails when the privileged step left anything in f.base.
func (f *privFixture) assertClean(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(f.base)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("the privileged step left %v in its temporary directory", entries)
	}
}

// runPrivileged runs the privileged step with args and returns what it reported, checking that
// it wrote exactly one line to stdout.
func runPrivileged(t *testing.T, n *nativeInstaller, ctx context.Context, args []string) (ArchiveResult, error) {
	t.Helper()
	var stdout bytes.Buffer
	if err := n.runPrivileged(ctx, args, &stdout, io.Discard); err != nil {
		t.Fatalf("runPrivileged() = %v", err)
	}
	if n := strings.Count(stdout.String(), "\n"); n != 1 || !strings.HasSuffix(stdout.String(), "\n") {
		t.Fatalf("stdout %q, want one line", stdout.String())
	}
	rep, err := decodeReport(stdout.Bytes())
	if errors.Is(err, ErrInstallFailed) && strings.Contains(err.Error(), "read the result") {
		t.Fatalf("the privileged step wrote a document that does not decode: %v", err)
	}
	return rep, err
}

// copyOf checks that path is the private copy of f's artifact, in a directory of its own in
// f.base, and returns that directory.
func (f *privFixture) copyOf(t *testing.T, path, name string) string {
	t.Helper()
	dir := filepath.Dir(path)
	if filepath.Dir(dir) != f.base || !strings.HasPrefix(filepath.Base(dir), "go-up-privileged-") || filepath.Base(path) != name {
		t.Errorf("the artifact installed is %q, want %s in a private directory of %q", path, name, f.base)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, f.data) {
		t.Errorf("the copy holds %q, %v; want %q", data, err, f.data)
	}
	if runtime.GOOS != "windows" {
		for p, want := range map[string]fs.FileMode{dir: 0o700, path: 0o600} {
			if info, err := os.Lstat(p); err != nil || info.Mode().Perm() != want {
				t.Errorf("%s has mode %v, %v; want %v", p, info.Mode().Perm(), err, want)
			}
		}
	}
	return dir
}

func TestPrivilegedArgsRoundTrip(t *testing.T) {
	odd := testAbs(`/tmp/a b/it's "x"/--kind=pkg/=/$(id)/ñ`)
	tgz, zip, pkg := testAbs("/tmp/go-up-1/go.tar.gz"), testAbs("/tmp/go.zip"), testAbs("/var/folders/T/go.pkg")
	goroot, optGo, home, oddHome := testAbs("/usr/local/go"), testAbs("/opt/go"), testAbs("/home/gopher"), testAbs("/home/-n --")
	tests := []struct {
		name string
		req  privilegedRequest
		want []string
	}{
		{
			name: "archive",
			req: privilegedRequest{Kind: KindArchive, Artifact: tgz, SHA256: strings.Repeat("ab", 32),
				Format: ArchiveFormatTarGz, GOROOT: goroot, Version: "go1.27.5", Home: home},
			want: []string{"--kind=archive", "--artifact=" + tgz, "--sha256=" + strings.Repeat("ab", 32),
				"--format=tar.gz", "--goroot=" + goroot, "--version=go1.27.5", "--home=" + home},
		},
		{
			name: "archive without a home",
			req: privilegedRequest{Kind: KindArchive, Artifact: zip, SHA256: strings.Repeat("0", 64),
				Format: ArchiveFormatZip, GOROOT: optGo, Version: "go1.27rc1"},
			want: []string{"--kind=archive", "--artifact=" + zip, "--sha256=" + strings.Repeat("0", 64),
				"--format=zip", "--goroot=" + optGo, "--version=go1.27rc1"},
		},
		{
			name: "pkg",
			req:  privilegedRequest{Kind: KindPkg, Artifact: pkg, SHA256: strings.Repeat("f", 64)},
			want: []string{"--kind=pkg", "--artifact=" + pkg, "--sha256=" + strings.Repeat("f", 64)},
		},
		{
			name: "values a shell or a parser could misread",
			req: privilegedRequest{Kind: KindArchive, Artifact: odd + "/go.tar.gz", SHA256: strings.Repeat("9", 64),
				Format: ArchiveFormatTarGz, GOROOT: odd + "\n/go", Version: "go1.27.5", Home: oddHome},
			want: []string{"--kind=archive", "--artifact=" + odd + "/go.tar.gz", "--sha256=" + strings.Repeat("9", 64),
				"--format=tar.gz", "--goroot=" + odd + "\n/go", "--version=go1.27.5", "--home=" + oddHome},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			args := tt.req.args()
			if !slices.Equal(args, tt.want) {
				t.Errorf("args() = %q, want %q", args, tt.want)
			}
			got, err := parsePrivilegedArgs(args)
			if err != nil || got != tt.req {
				t.Errorf("parsePrivilegedArgs() = %+v, %v; want %+v", got, err, tt.req)
			}
			// The order of the arguments does not matter.
			slices.Reverse(args)
			if got, err := parsePrivilegedArgs(args); err != nil || got != tt.req {
				t.Errorf("parsePrivilegedArgs(reversed) = %+v, %v; want %+v", got, err, tt.req)
			}
		})
	}
}

func TestParsePrivilegedArgsRejects(t *testing.T) {
	sum := "--sha256=" + strings.Repeat("a", 64)
	archive := []string{"--kind=archive", "--artifact=" + testAbs("/tmp/go.tar.gz"), sum, "--format=tar.gz", "--goroot=" + testAbs("/usr/local/go"),
		"--version=go1.27.5", "--home=" + testAbs("/home/gopher")}
	pkg := []string{"--kind=pkg", "--artifact=" + testAbs("/tmp/go.pkg"), sum}
	without := func(args []string, name string) []string {
		return slices.DeleteFunc(slices.Clone(args), func(a string) bool { return strings.HasPrefix(a, "--"+name+"=") })
	}
	with := func(args []string, extra ...string) []string { return append(slices.Clone(args), extra...) }
	replace := func(args []string, name, value string) []string {
		return with(without(args, name), "--"+name+"="+value)
	}
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "nothing", args: nil, want: "kind"},
		{name: "missing kind", args: without(archive, "kind"), want: "kind"},
		{name: "missing artifact", args: without(archive, "artifact"), want: "artifact"},
		{name: "missing sha256", args: without(archive, "sha256"), want: "sha256"},
		{name: "missing format", args: without(archive, "format"), want: "format"},
		{name: "missing goroot", args: without(archive, "goroot"), want: "goroot"},
		{name: "missing version", args: without(archive, "version"), want: "version"},
		{name: "duplicated", args: with(archive, "--goroot="+testAbs("/opt/go")), want: "twice"},
		{name: "duplicated with the same value", args: with(pkg, "--kind=pkg"), want: "twice"},
		{name: "a language, which the step does not need", args: with(pkg, "--lang=en"), want: "unknown"},
		{name: "unknown", args: with(pkg, "--force=true"), want: "unknown"},
		{name: "unknown without a value", args: with(pkg, "--yes="), want: "unknown"},
		{name: "no value", args: with(pkg, "--home"), want: "--name=value"},
		{name: "single dash", args: replace(without(pkg, "kind"), "x", "")[:2], want: "kind"},
		{name: "single dash flag", args: with(without(pkg, "kind"), "-kind=pkg"), want: "--name=value"},
		{name: "positional", args: with(pkg, testAbs("/tmp/other.pkg")), want: "--name=value"},
		{name: "separator", args: with(pkg, "--"), want: "--name=value"},
		{name: "empty", args: with(pkg, ""), want: "--name=value"},
		{name: "goroot for a pkg", args: with(pkg, "--goroot="+testAbs("/usr/local/go")), want: "does not apply"},
		{name: "format for a pkg", args: with(pkg, "--format=tar.gz"), want: "does not apply"},
		{name: "home for a pkg", args: with(pkg, "--home="+testAbs("/home/gopher")), want: "does not apply"},
		{name: "empty home", args: replace(archive, "home", ""), want: "home"},
		{name: "kind msi", args: replace(pkg, "kind", "msi"), want: "kind"},
		{name: "kind in capitals", args: replace(pkg, "kind", "PKG"), want: "kind"},
		{name: "relative artifact", args: replace(pkg, "artifact", "go.pkg"), want: "artifact"},
		{name: "empty artifact", args: replace(pkg, "artifact", ""), want: "artifact"},
		{name: "relative goroot", args: replace(archive, "goroot", "go"), want: "goroot"},
		{name: "relative home", args: replace(archive, "home", "~"), want: "home"},
		{name: "upper-case digest", args: replace(pkg, "sha256", strings.Repeat("A", 64)), want: "sha256"},
		{name: "short digest", args: replace(pkg, "sha256", strings.Repeat("a", 63)), want: "sha256"},
		{name: "long digest", args: replace(pkg, "sha256", strings.Repeat("a", 65)), want: "sha256"},
		{name: "digest that is not hex", args: replace(pkg, "sha256", strings.Repeat("g", 64)), want: "sha256"},
		{name: "format tgz", args: replace(archive, "format", "tgz"), want: "format"},
		{name: "version without go", args: replace(archive, "version", "1.27.5"), want: "version"},
		{name: "version go", args: replace(archive, "version", "go"), want: "version"},
		{name: "version not a number", args: replace(archive, "version", "gox"), want: "version"},
		{name: "version with a space", args: replace(archive, "version", "go1.27.5 "), want: "version"},
		{name: "version with a newline", args: replace(archive, "version", "go1.27\n"), want: "version"},
		{name: "version in capitals", args: replace(archive, "version", "go1.27RC1"), want: "version"},
		{name: "artifact not UTF-8", args: replace(pkg, "artifact", "/tmp/\xff.pkg"), want: "UTF-8"},
		{name: "goroot not UTF-8", args: replace(archive, "goroot", "/opt/\xc3"), want: "UTF-8"},
		{name: "home not UTF-8", args: replace(archive, "home", "/home/\xff"), want: "UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parsePrivilegedArgs(tt.args)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("parsePrivilegedArgs(%q) = %+v, %v; want an error about %s", tt.args, got, err, tt.want)
			}
		})
	}
}

func TestRunPrivilegedArchive(t *testing.T) {
	for _, format := range []ArchiveFormat{ArchiveFormatTarGz, ArchiveFormatZip} {
		t.Run(string(format), func(t *testing.T) {
			f := newPrivFixture(t)
			n := f.installer(t)
			n.maxBytes = int64(len(f.data)) // an artifact exactly as large as the limit is accepted
			req := f.request(KindArchive)
			req.Format = format
			want := ArchiveResult{
				GOROOT:     "/usr/local/go",
				BackupPath: "/usr/local/.go-up-backup-go+X",
				Warnings:   []ArchiveWarning{{Code: ArchiveWarnBackupNotRemoved, Detail: "/usr/local/.go-up-backup-go+X"}},
				Signal:     syscall.SIGHUP,
			}
			n.installArchive = func(ctx context.Context, opts ArchiveOptions) (ArchiveResult, error) {
				dir := f.copyOf(t, opts.Artifact, "go."+string(format))
				if opts.Format != req.Format || opts.GOROOT != req.GOROOT || opts.Home != req.Home || opts.Version != req.Version || opts.RunGoVersion == nil {
					t.Errorf("InstallArchive(%+v), want the request %+v", opts, req)
				}
				var gotDir string
				n.runGoVersion = func(_ context.Context, dir, goBinary string, _ io.Writer) (string, error) {
					gotDir = dir
					return "go1.27.5", nil
				}
				if v, err := opts.RunGoVersion(ctx, "/usr/local/go/bin/go"); v != "go1.27.5" || err != nil || gotDir != dir {
					t.Errorf("RunGoVersion() = %q, %v in %q; want go1.27.5 in %q", v, err, gotDir, dir)
				}
				return want, nil
			}
			res, err := runPrivileged(t, n, t.Context(), req.args())
			if err != nil {
				t.Fatalf("runPrivileged() error = %v", err)
			}
			if !reflect.DeepEqual(res, want) {
				t.Errorf("report %+v, want %+v", res, want)
			}
			f.assertClean(t)
		})
	}
}

func TestRunPrivilegedPkg(t *testing.T) {
	tests := []struct {
		name     string
		code     int
		signal   os.Signal
		wantExit int
	}{
		{name: "installed"},
		{name: "installed with a held signal", signal: syscall.SIGTERM},
		{name: "installer fails", code: 1, wantExit: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPrivFixture(t)
			n := f.installer(t)
			n.holdSignals = func() func() os.Signal { return func() os.Signal { return tt.signal } }
			var stderr bytes.Buffer
			var cmds []*exec.Cmd
			n.run = func(ctx context.Context, cmd *exec.Cmd) (int, error) {
				cmds = append(cmds, cmd)
				f.copyOf(t, cmd.Args[2], "go.pkg")
				if cmd.Stdout != &stderr || cmd.Stderr != &stderr {
					t.Error("the output of installer does not go to the step's stderr")
				}
				return tt.code, nil
			}
			var stdout bytes.Buffer
			if err := n.runPrivileged(t.Context(), f.request(KindPkg).args(), &stdout, &stderr); err != nil {
				t.Fatal(err)
			}
			rep, err := decodeReport(stdout.Bytes())
			if len(cmds) != 1 || !slices.Equal(cmds[0].Args[:2], []string{installerPath, "-pkg"}) || !slices.Equal(cmds[0].Args[3:], []string{"-target", "/"}) {
				t.Fatalf("commands %v, want one installer -pkg <copy> -target /", cmds)
			}
			if rep.Signal != tt.signal {
				t.Errorf("signal %v, want %v", rep.Signal, tt.signal)
			}
			exit, ok := errors.AsType[*InstallerExitError](err)
			switch {
			case tt.wantExit == 0 && err != nil:
				t.Errorf("runPrivileged() error = %v", err)
			case tt.wantExit != 0 && (!ok || *exit != InstallerExitError{Program: "installer", Code: tt.wantExit} || !errors.Is(err, ErrInstallFailed)):
				t.Errorf("runPrivileged() error = %v, want installer's status %d", err, tt.wantExit)
			}
			f.assertClean(t)
		})
	}
}

func TestRunPrivilegedChecksTheArtifact(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T, f *privFixture, n *nativeInstaller)
		wantErr error
		wantMsg string
	}{
		{
			name:    "digest mismatch",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) { f.sum = strings.Repeat("0", 64) },
			wantErr: download.ErrChecksumMismatch, wantMsg: "SHA-256",
		},
		{
			name: "changed after the download",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
				if err := os.WriteFile(f.artifact, []byte("the verified artifaCt"), 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantErr: download.ErrChecksumMismatch, wantMsg: "SHA-256",
		},
		{
			name:    "larger than any artifact",
			prepare: func(t *testing.T, f *privFixture, n *nativeInstaller) { n.maxBytes = int64(len(f.data)) - 1 },
			wantErr: download.ErrChecksumMismatch, wantMsg: "larger than",
		},
		{
			name: "replaced while being opened",
			prepare: func(t *testing.T, f *privFixture, n *nativeInstaller) {
				if runtime.GOOS == "windows" {
					// os.SameFile reads the identity of a file found by its path when it compares,
					// so it sees the replacement on both sides. Only the private copy of an .msi
					// is made on Windows, and the digest of the copy is what counts there.
					t.Skip("Windows identifies a file found by its path only when comparing")
				}
				// The same bytes, in another file: only the identity of the file tells.
				other := filepath.Join(t.TempDir(), "other")
				if err := os.WriteFile(other, f.data, 0o644); err != nil {
					t.Fatal(err)
				}
				n.openArtifact = func(name string) (*os.File, error) {
					if err := os.Rename(other, name); err != nil {
						t.Fatal(err)
					}
					return os.Open(name)
				}
			},
			wantErr: ErrInstallFailed, wantMsg: "replaced while being opened",
		},
		{
			name: "cannot be opened",
			prepare: func(t *testing.T, _ *privFixture, n *nativeInstaller) {
				n.openArtifact = func(name string) (*os.File, error) {
					return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
				}
			},
			wantErr: fs.ErrPermission, wantMsg: "open",
		},
		{
			name: "symbolic link",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
				link := filepath.Join(t.TempDir(), "link.tar.gz")
				if err := os.Symlink(f.artifact, link); err != nil {
					t.Skipf("cannot create a symbolic link: %v", err)
				}
				f.artifact = link
			},
			wantErr: ErrInstallFailed, wantMsg: "not a regular file",
		},
		{
			name: "directory",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
				f.artifact = t.TempDir()
			},
			wantErr: ErrInstallFailed, wantMsg: "not a regular file",
		},
		{
			name:    "missing",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) { f.artifact += ".missing" },
			wantErr: ErrInstallFailed, wantMsg: "inspect",
		},
	}
	for _, tt := range tests {
		for _, kind := range []Kind{KindArchive, KindPkg} {
			t.Run(tt.name+"/"+string(kind), func(t *testing.T) {
				f := newPrivFixture(t)
				n := f.installer(t)
				tt.prepare(t, f, n)
				_, err := runPrivileged(t, n, t.Context(), f.request(kind).args())
				if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.wantMsg) {
					t.Errorf("runPrivileged() error = %v, want %v about %q", err, tt.wantErr, tt.wantMsg)
				}
				f.assertClean(t)
			})
		}
	}
}

// TestRunPrivilegedInstallsTheCopy checks that the copy, not the original, is installed: the
// original belongs to the user, who could change it after it was checked.
func TestRunPrivilegedInstallsTheCopy(t *testing.T) {
	f := newPrivFixture(t)
	n := f.installer(t)
	n.installArchive = func(_ context.Context, opts ArchiveOptions) (ArchiveResult, error) {
		if err := os.WriteFile(f.artifact, []byte("a swapped artifact"), 0o644); err != nil {
			t.Fatal(err)
		}
		f.copyOf(t, opts.Artifact, "go.tar.gz")
		return ArchiveResult{GOROOT: opts.GOROOT}, nil
	}
	if _, err := runPrivileged(t, n, t.Context(), f.request(KindArchive).args()); err != nil {
		t.Errorf("runPrivileged() error = %v", err)
	}
	f.assertClean(t)
}

func TestRunPrivilegedTemporaryDirectory(t *testing.T) {
	type test struct {
		name    string
		prepare func(t *testing.T, f *privFixture, n *nativeInstaller)
		wantMsg string
	}
	tests := []test{
		{
			name:    "missing",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) { f.base = filepath.Join(f.base, "missing") },
			wantMsg: "locate the temporary directory",
		},
		{
			name: "not a directory",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
				f.base = filepath.Join(t.TempDir(), "file")
				if err := os.WriteFile(f.base, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			wantMsg: "not a directory",
		},
		{
			name: "owned by another user",
			prepare: func(t *testing.T, _ *privFixture, n *nativeInstaller) {
				n.ownerOf = func(fs.FileInfo) (int, bool) { return 4242, true }
			},
			wantMsg: "owned by user 4242",
		},
		{
			name: "a directory above owned by another user",
			prepare: func(t *testing.T, f *privFixture, n *nativeInstaller) {
				n.ownerOf = statOwner
				n.lstat = func(name string) (fs.FileInfo, error) {
					uid := 0
					if name == filepath.Dir(f.base) {
						uid = 4242
					}
					return statInfo{name: filepath.Base(name), mode: fs.ModeDir | 0o755, uid: uid}, nil
				}
			},
			wantMsg: "{parent} is owned by user 4242",
		},
		{
			name: "a directory above writable by others",
			prepare: func(t *testing.T, f *privFixture, n *nativeInstaller) {
				n.ownerOf = statOwner
				n.lstat = func(name string) (fs.FileInfo, error) {
					mode := fs.FileMode(0o755)
					if name == filepath.Dir(filepath.Dir(f.base)) {
						mode = 0o777
					}
					return statInfo{name: filepath.Base(name), mode: fs.ModeDir | mode}, nil
				}
			},
			wantMsg: "writable by its group or by others",
		},
		{
			name: "a directory above cannot be inspected",
			prepare: func(t *testing.T, f *privFixture, n *nativeInstaller) {
				n.ownerOf = statOwner
				n.lstat = func(name string) (fs.FileInfo, error) {
					if name == filepath.Dir(f.base) {
						return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrPermission}
					}
					return statInfo{name: filepath.Base(name), mode: fs.ModeDir | 0o755}, nil
				}
			},
			wantMsg: "inspect",
		},
	}
	if runtime.GOOS != "windows" {
		tests = append(tests, test{
			name: "writable by others",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
				if err := os.Chmod(f.base, 0o777); err != nil {
					t.Fatal(err)
				}
			},
			wantMsg: "writable by its group or by others",
		}, test{
			name: "writable by its group",
			prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
				if err := os.Chmod(f.base, 0o770); err != nil {
					t.Fatal(err)
				}
			},
			wantMsg: "writable by its group or by others",
		})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPrivFixture(t)
			n := f.installer(t)
			clean := f.base
			tt.prepare(t, f, n)
			_, err := runPrivileged(t, n, t.Context(), f.request(KindPkg).args())
			want := strings.ReplaceAll(tt.wantMsg, "{parent}", filepath.Dir(clean))
			if !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), want) {
				t.Errorf("runPrivileged() error = %v, want ErrInstallFailed about %q", err, want)
			}
			f.base = clean
			f.assertClean(t)
		})
	}
}

// TestRunPrivilegedTrustedTemporaryDirectories checks the directories the private copy may be
// made in: one of root or of this user, private or sticky.
func TestRunPrivilegedTrustedTemporaryDirectories(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no Unix modes, and the privileged step does not run there")
	}
	tests := []struct {
		name  string
		mode  fs.FileMode
		owner int
	}{
		{name: "private, of this user", mode: 0o700, owner: os.Geteuid()},
		{name: "shared and sticky, of root", mode: 0o777 | fs.ModeSticky, owner: 0},
		{name: "readable by others, of root", mode: 0o755, owner: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPrivFixture(t)
			n := f.installer(t)
			if err := os.Chmod(f.base, tt.mode); err != nil {
				t.Fatal(err)
			}
			n.ownerOf = func(fs.FileInfo) (int, bool) { return tt.owner, true }
			n.run = func(context.Context, *exec.Cmd) (int, error) { return 0, nil }
			if _, err := runPrivileged(t, n, t.Context(), f.request(KindPkg).args()); err != nil {
				t.Errorf("runPrivileged() error = %v", err)
			}
			f.assertClean(t)
		})
	}
}

func TestRunPrivilegedReportsInstallErrors(t *testing.T) {
	cause := errors.New("disk full")
	tests := []struct {
		name  string
		err   error
		codes []string
	}{
		{name: "unsafe target", err: unsafeGOROOT("/home/gopher", "it is the home directory"), codes: []string{"unsafe_goroot"}},
		{name: "leftover backup", err: fmt.Errorf("%w: /usr/local/.go-up-backup-go+X", ErrLeftoverBackup), codes: []string{"leftover_backup"}},
		{name: "invalid archive", err: invalidArchive("a link"), codes: []string{"invalid_archive", "install_failed"}},
		{name: "disk failure", err: installFailed("write", cause), codes: []string{"install_failed"}},
		{name: "no permission", err: installFailed("rename", fs.ErrPermission), codes: []string{"install_failed", "permission_denied"}},
		{name: "verification", err: fmt.Errorf("%w: go1.27.4", ErrVerificationFailed), codes: []string{"verification_failed"}},
		{name: "rollback after verification", err: fmt.Errorf("%w: %w; the reason was: %w", ErrRollbackFailed, cause, ErrVerificationFailed),
			codes: []string{"rollback_failed", "verification_failed"}},
		{name: "interrupted", err: fmt.Errorf("extract: %w", context.Canceled), codes: []string{"interrupted"}},
		{name: "unknown", err: cause, codes: []string{"install_failed"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPrivFixture(t)
			n := f.installer(t)
			n.installArchive = func(context.Context, ArchiveOptions) (ArchiveResult, error) {
				return ArchiveResult{GOROOT: "/usr/local/go", BackupPath: "/usr/local/.go-up-backup-go+X"}, tt.err
			}
			var stdout bytes.Buffer
			if err := n.runPrivileged(t.Context(), f.request(KindArchive).args(), &stdout, io.Discard); err != nil {
				t.Fatal(err)
			}
			want := fmt.Sprintf(`{"status":"error","goroot":"/usr/local/go","backup_path":"/usr/local/.go-up-backup-go+X","error":{"codes":["%s"],"message":%q}}`+"\n",
				strings.Join(tt.codes, `","`), tt.err.Error())
			if stdout.String() != want {
				t.Errorf("stdout\n%s\nwant\n%s", stdout.String(), want)
			}
			rep, err := decodeReport(stdout.Bytes())
			if err == nil || err.Error() != tt.err.Error() || rep.BackupPath == "" {
				t.Errorf("decoded %+v, %v; want the step's error %q with the backup", rep, err, tt.err)
			}
			for _, s := range reportSentinels {
				if errors.Is(err, s.err) != slices.Contains(tt.codes, s.code) {
					t.Errorf("decoded error wraps %v: %v, want %v", s.err, errors.Is(err, s.err), slices.Contains(tt.codes, s.code))
				}
			}
			f.assertClean(t)
		})
	}
}

// TestRunPrivilegedReportsTextThatIsNotUTF8 checks that the result is written even when an error
// names something that is not UTF-8, which JSON cannot hold as is.
func TestRunPrivilegedReportsTextThatIsNotUTF8(t *testing.T) {
	f := newPrivFixture(t)
	n := f.installer(t)
	n.installArchive = func(context.Context, ArchiveOptions) (ArchiveResult, error) {
		return ArchiveResult{BackupPath: "/usr/local/.go-up-backup-go+\xff"}, installFailed("write /usr/local/go/\xff", errors.New("disk full"))
	}
	rep, err := runPrivileged(t, n, t.Context(), f.request(KindArchive).args())
	if !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), "/usr/local/go/\uFFFD") || rep.BackupPath != "/usr/local/.go-up-backup-go+\uFFFD" {
		t.Errorf("runPrivileged() = %+v, %v; want the text with a replacement character", rep, err)
	}
	f.assertClean(t)
}

func TestRunPrivilegedBeforeAnything(t *testing.T) {
	f := newPrivFixture(t)
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name    string
		ctx     context.Context
		args    []string
		wantErr error
	}{
		{name: "invalid request", ctx: t.Context(), args: []string{"--kind=pkg"}, wantErr: ErrInstallFailed},
		{name: "interrupted", ctx: canceled, args: f.request(KindArchive).args(), wantErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := f.installer(t)
			n.tempBase = func() string {
				t.Error("a temporary directory is made for a step that cannot go on")
				return f.base
			}
			rep, err := runPrivileged(t, n, tt.ctx, tt.args)
			if !errors.Is(err, tt.wantErr) || !reflect.DeepEqual(rep, ArchiveResult{}) {
				t.Errorf("runPrivileged() = %+v, %v; want %v and nothing else", rep, err, tt.wantErr)
			}
			f.assertClean(t)
		})
	}
}

// TestRunPrivilegedInterruptedWhileCopying checks that a signal during the copy stops the step
// before it installs anything.
func TestRunPrivilegedInterruptedWhileCopying(t *testing.T) {
	f := newPrivFixture(t)
	n := f.installer(t)
	ctx, cancel := context.WithCancel(t.Context())
	n.tempBase = func() string { cancel(); return f.base }
	_, err := runPrivileged(t, n, ctx, f.request(KindArchive).args())
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) {
		t.Errorf("runPrivileged() error = %v, want only context.Canceled", err)
	}
	f.assertClean(t)
}

// TestRunPrivilegedReportsAPanic checks that a panic of the installation is reported in the
// document, which is all go-up reads, before it goes on, and that the private copy is removed.
func TestRunPrivilegedReportsAPanic(t *testing.T) {
	f := newPrivFixture(t)
	n := f.installer(t)
	n.installArchive = func(context.Context, ArchiveOptions) (ArchiveResult, error) { panic("boom") }
	var stdout bytes.Buffer
	func() {
		defer func() {
			if p := recover(); p != "boom" {
				t.Errorf("runPrivileged() panicked with %v, want the panic to go on", p)
			}
		}()
		_ = n.runPrivileged(t.Context(), f.request(KindArchive).args(), &stdout, io.Discard)
	}()
	if n := strings.Count(stdout.String(), "\n"); n != 1 {
		t.Fatalf("stdout %q, want one line", stdout.String())
	}
	res, err := decodeReport(stdout.Bytes())
	if !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), "panic: boom") || !reflect.DeepEqual(res, ArchiveResult{}) {
		t.Errorf("reported %+v, %v; want ErrInstallFailed with the panic", res, err)
	}
	f.assertClean(t)
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestRunPrivilegedCannotWriteTheResult(t *testing.T) {
	f := newPrivFixture(t)
	n := f.installer(t)
	n.run = func(context.Context, *exec.Cmd) (int, error) { return 0, nil }
	if err := n.runPrivileged(t.Context(), f.request(KindPkg).args(), failingWriter{}, io.Discard); err == nil {
		t.Error("runPrivileged() = nil, want the error of stdout")
	}
}

func TestDecodeReport(t *testing.T) {
	ok := `{"status":"ok"}`
	tests := []struct {
		name    string
		doc     string
		want    ArchiveResult
		wantErr []error
		invalid bool
	}{
		{name: "ok", doc: ok},
		{name: "ok with whitespace", doc: " \n" + ok + "\n\n"},
		{name: "everything", doc: `{"status":"ok","goroot":"/usr/local/go","backup_path":"/b","signal":"SIGINT","warnings":[{"code":"backup_not_removed","detail":"/b"},{"code":"privileged_temp_not_removed","detail":"/tmp/x"}]}`,
			want: ArchiveResult{GOROOT: "/usr/local/go", BackupPath: "/b", Signal: syscall.SIGINT, Warnings: []ArchiveWarning{
				{Code: ArchiveWarnBackupNotRemoved, Detail: "/b"}, {Code: ArchiveWarnPrivilegedTemp, Detail: "/tmp/x"}}}},
		{name: "every signal", doc: `{"status":"ok","signal":"SIGTERM"}`, want: ArchiveResult{Signal: syscall.SIGTERM}},
		{name: "hangup", doc: `{"status":"ok","signal":"SIGHUP"}`, want: ArchiveResult{Signal: syscall.SIGHUP}},
		{name: "every warning", doc: `{"status":"ok","warnings":[{"code":"staging_not_removed","detail":"/s"},{"code":"leftover_backup_found","detail":"/b"},{"code":"leftover_staging_found","detail":"/s2"}]}`,
			want: ArchiveResult{Warnings: []ArchiveWarning{{Code: ArchiveWarnStagingNotRemoved, Detail: "/s"}, {Code: ArchiveWarnLeftoverBackup, Detail: "/b"}, {Code: ArchiveWarnLeftoverStaging, Detail: "/s2"}}}},
		{name: "error", doc: `{"status":"error","error":{"codes":["rollback_failed","verification_failed"],"message":"m"}}`,
			wantErr: []error{ErrRollbackFailed, ErrVerificationFailed}},
		{name: "error with an exit status", doc: `{"status":"error","error":{"codes":["install_failed"],"message":"m","exit_code":1}}`,
			wantErr: []error{ErrInstallFailed}},
		{name: "every code", doc: `{"status":"error","error":{"codes":["leftover_backup","unsafe_goroot","checksum_mismatch","invalid_archive","permission_denied","interrupted"],"message":"m"}}`,
			wantErr: []error{ErrLeftoverBackup, ErrUnsafeGOROOT, download.ErrChecksumMismatch, ErrInvalidArchive, fs.ErrPermission, context.Canceled}},
		{name: "empty", doc: "", invalid: true},
		{name: "only whitespace", doc: " \n", invalid: true},
		{name: "null", doc: "null", invalid: true},
		{name: "array", doc: "[]", invalid: true},
		{name: "not JSON", doc: "sudo: a password is required", invalid: true},
		{name: "truncated", doc: `{"status":"ok"`, invalid: true},
		{name: "two documents", doc: ok + ok, invalid: true},
		{name: "two documents on two lines", doc: ok + "\n" + ok + "\n", invalid: true},
		{name: "trailing data", doc: ok + "x", invalid: true},
		{name: "unknown member", doc: `{"status":"ok","extra":1}`, invalid: true},
		{name: "unknown member of an error", doc: `{"status":"error","error":{"codes":["install_failed"],"message":"m","extra":1}}`, invalid: true},
		{name: "unknown member of a warning", doc: `{"status":"ok","warnings":[{"code":"backup_not_removed","detail":"/b","x":1}]}`, invalid: true},
		{name: "member in another case", doc: `{"Status":"ok"}`, invalid: true},
		{name: "duplicate member", doc: `{"status":"ok","status":"ok"}`, invalid: true},
		{name: "invalid UTF-8", doc: "{\"status\":\"ok\",\"goroot\":\"\xff\"}", invalid: true},
		{name: "no status", doc: `{}`, invalid: true},
		{name: "unknown status", doc: `{"status":"done"}`, invalid: true},
		{name: "ok with an error", doc: `{"status":"ok","error":{"codes":["install_failed"],"message":"m"}}`, invalid: true},
		{name: "error without one", doc: `{"status":"error"}`, invalid: true},
		{name: "error without codes", doc: `{"status":"error","error":{"codes":[],"message":"m"}}`, invalid: true},
		{name: "error without a message", doc: `{"status":"error","error":{"codes":["install_failed"],"message":""}}`, invalid: true},
		{name: "unknown code", doc: `{"status":"error","error":{"codes":["elevation_required"],"message":"m"}}`, invalid: true},
		{name: "repeated code", doc: `{"status":"error","error":{"codes":["install_failed","install_failed"],"message":"m"}}`, invalid: true},
		{name: "unknown warning", doc: `{"status":"ok","warnings":[{"code":"oops","detail":"/b"}]}`, invalid: true},
		{name: "warning without detail", doc: `{"status":"ok","warnings":[{"code":"backup_not_removed","detail":""}]}`, invalid: true},
		{name: "unknown signal", doc: `{"status":"ok","signal":"SIGKILL"}`, invalid: true},
		{name: "wrong type", doc: `{"status":"ok","goroot":1}`, invalid: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rep, err := decodeReport([]byte(tt.doc))
			if tt.invalid {
				if !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), "read the result of the privileged step") || !reflect.DeepEqual(rep, ArchiveResult{}) {
					t.Errorf("decodeReport() = %+v, %v; want it refused", rep, err)
				}
				return
			}
			if !reflect.DeepEqual(rep, tt.want) {
				t.Errorf("decodeReport() = %+v, want %+v", rep, tt.want)
			}
			if tt.wantErr == nil && err != nil {
				t.Errorf("decodeReport() error = %v", err)
			}
			for _, w := range tt.wantErr {
				if !errors.Is(err, w) {
					t.Errorf("decodeReport() error = %v, want %v", err, w)
				}
			}
			if tt.wantErr != nil && err.Error() != "m" {
				t.Errorf("decodeReport() error text %q, want the step's own", err)
			}
		})
	}
	_, err := decodeReport([]byte(`{"status":"error","error":{"codes":["install_failed"],"message":"m","exit_code":1}}`))
	if exit, ok := errors.AsType[*InstallerExitError](err); !ok || *exit != (InstallerExitError{Program: "installer", Code: 1}) {
		t.Errorf("decodeReport() error = %v, want installer's exit status", err)
	}
}

func TestParseGoVersion(t *testing.T) {
	tests := []struct {
		out    string
		want   string
		wantOK bool
	}{
		{"go version go1.27.5 linux/amd64\n", "go1.27.5", true},
		{"  go version go1.27rc1 darwin/arm64  \nextra\n", "go1.27rc1", true},
		{"go version devel go1.28-abc linux/amd64", "devel", true},
		{"go1.27.5\n", "", false},
		{"go version \n", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		if got, ok := parseGoVersion(tt.out); got != tt.want || ok != tt.wantOK {
			t.Errorf("parseGoVersion(%q) = %q, %v; want %q, %v", tt.out, got, ok, tt.want, tt.wantOK)
		}
	}
}
