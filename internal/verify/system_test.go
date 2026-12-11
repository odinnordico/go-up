package verify

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/odinnordico/go-up/internal/gotool"
)

func TestNewUsesTheRealSystem(t *testing.T) {
	goEnv := []string{"GOTOOLCHAIN=local", "GOENV=off"}
	v := New(goEnv)
	if v.goos != runtime.GOOS {
		t.Errorf("goos = %q, want %q", v.goos, runtime.GOOS)
	}
	if !slices.Equal(v.goEnv, goEnv) {
		t.Errorf("goEnv = %q, want %q", v.goEnv, goEnv)
	}
	// A nil environment would give go the environment of the process.
	if New(nil).goEnv == nil {
		t.Error("New(nil) left goEnv nil")
	}
	if v.timeout != commandTimeout {
		t.Errorf("timeout = %v, want %v", v.timeout, commandTimeout)
	}

	t.Run("the environment is the process's", func(t *testing.T) {
		t.Setenv("SHELL", "/bin/zsh")
		t.Setenv("GO_UP_VERIFY_MARKER", "present")
		v := New(nil)
		if got := v.target().Getenv(v.env, "SHELL"); got != "/bin/zsh" {
			t.Errorf("SHELL = %q, want /bin/zsh", got)
		}
		if got := v.target().Getenv(v.env, "GO_UP_VERIFY_MARKER"); got != "present" {
			t.Errorf("GO_UP_VERIFY_MARKER = %q, want present", got)
		}
	})

	t.Run("lookPath searches PATH", func(t *testing.T) {
		dir := t.TempDir()
		name := "go"
		if runtime.GOOS == "windows" {
			name = "go.exe"
		}
		file := filepath.Join(dir, name)
		if err := os.WriteFile(file, nil, 0o755); err != nil {
			t.Fatalf("create %s: %v", file, err)
		}
		t.Setenv("PATH", dir)
		got, err := New(nil).lookPath("go")
		if err != nil || got != file {
			t.Errorf("lookPath(go) = (%q, %v), want (%q, nil)", got, err, file)
		}

		t.Setenv("PATH", t.TempDir())
		if _, err := New(nil).lookPath("go"); !errors.Is(err, exec.ErrNotFound) {
			t.Errorf("lookPath(go) with no go on PATH: error = %v, want exec.ErrNotFound", err)
		}
	})

	t.Run("run starts real processes", func(t *testing.T) {
		exe, err := os.Executable()
		if err != nil {
			t.Fatalf("os.Executable failed: %v", err)
		}
		env := []string{"GO_UP_VERIFY_HELPER=1", "GOTOOLCHAIN=local"}
		if root := os.Getenv("SYSTEMROOT"); root != "" {
			env = append(env, "SYSTEMROOT="+root)
		}
		out, err := New(nil).run(context.Background(), env, exe, "-test.run=^TestHelperProcess$")
		if err != nil || string(out) != "local||" {
			t.Errorf("run = (%q, %v), want (\"local||\", nil)", out, err)
		}
	})
}

func TestCommandTimeout(t *testing.T) {
	t.Parallel()

	if commandTimeout != 15*time.Second {
		t.Errorf("commandTimeout = %v, want 15s: a broken go is cut off after that long", commandTimeout)
	}
}

func TestCapWriter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		strict  bool
		limit   int
		writes  []string
		wantErr []bool // per write
		want    string // what is kept
		over    bool
	}{
		{name: "strict under the limit", strict: true, limit: 10, writes: []string{"abc", "def"}, wantErr: []bool{false, false}, want: "abcdef"},
		{name: "strict at the limit", strict: true, limit: 6, writes: []string{"abc", "def"}, wantErr: []bool{false, false}, want: "abcdef"},
		{name: "strict one over", strict: true, limit: 6, writes: []string{"abc", "defg"}, wantErr: []bool{false, true}, want: "abc", over: true},
		{name: "strict in one write", strict: true, limit: 3, writes: []string{"abcd"}, wantErr: []bool{true}, want: "", over: true},
		{name: "strict keeps failing", strict: true, limit: 3, writes: []string{"abcd", "a"}, wantErr: []bool{true, false}, want: "a", over: true},
		{name: "strict empty write", strict: true, limit: 0, writes: []string{""}, wantErr: []bool{false}, want: ""},
		{name: "lenient under the limit", limit: 10, writes: []string{"abc", "def"}, wantErr: []bool{false, false}, want: "abcdef"},
		{name: "lenient at the limit", limit: 6, writes: []string{"abc", "def"}, wantErr: []bool{false, false}, want: "abcdef"},
		{name: "lenient drops the rest", limit: 4, writes: []string{"abc", "defg", "hij"}, wantErr: []bool{false, false, false}, want: "abcd", over: true},
		{name: "lenient with no room", limit: 0, writes: []string{"abc"}, wantErr: []bool{false}, want: "", over: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &capWriter{limit: tc.limit, strict: tc.strict}
			for i, chunk := range tc.writes {
				n, err := w.Write([]byte(chunk))
				switch {
				case tc.wantErr[i] && !errors.Is(err, errOutputTooLarge):
					t.Errorf("write %d: error = %v, want errOutputTooLarge", i, err)
				case !tc.wantErr[i] && (err != nil || n != len(chunk)):
					t.Errorf("write %d = (%d, %v), want (%d, nil)", i, n, err, len(chunk))
				}
			}
			if got := w.buf.String(); got != tc.want {
				t.Errorf("kept %q, want %q", got, tc.want)
			}
			if w.over != tc.over {
				t.Errorf("over = %v, want %v", w.over, tc.over)
			}
		})
	}
}

// writeStub writes an executable shell script as <root>/bin/go and returns root, which is
// a GOROOT for it.
func writeStub(t *testing.T, body string) string {
	t.Helper()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatalf("create %s: %v", filepath.Join(root, "bin"), err)
	}
	script := filepath.Join(root, "bin", "go")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatalf("create %s: %v", script, err)
	}
	return root
}

// TestVerifyRunsARealGo runs Verify against stub go scripts with the real runner, to check
// what the fakes cannot: how output, exit statuses, deadlines and cancellation of a real
// process come out. The margins are generous, since the timing of CI machines varies.
func TestVerifyRunsARealGo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stubs are shell scripts")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", "/usr/bin:/bin")
	t.Setenv("GOROOT", "/bogus/goroot")
	t.Setenv("GOTOOLCHAIN", "go1.99.9")

	// The descendant records its process ID, so that the test can end it: it outlives the stub.
	const grandchild = "sleep 30 &\necho $! > \"$0.pid\"\nexec sleep 30"
	tests := []struct {
		name        string
		script      string
		timeout     time.Duration
		cancelAfter time.Duration
		// wanted
		is         []error
		isNot      []error
		text       []string // in the message of the error
		notText    []string
		maxLen     int           // longest message of the error, when set
		maxElapsed time.Duration // when set
		version    string
	}{
		{name: "a go that answers", script: `echo "go version go1.27.5 linux/amd64"`, version: "go1.27.5"},
		{name: "stderr noise does not reach the version", script: "echo \"go: warning: something\" >&2\necho \"go version go1.27.5 linux/amd64\"", version: "go1.27.5"},
		{
			name: "a lot of stderr does not make a go that answers fail", version: "go1.27.5",
			script: "head -c 20000 /dev/zero | tr '\\0' x >&2\necho \"go version go1.27.5 linux/amd64\"",
		},
		{name: "only the first line counts", script: "echo \"go version go1.27.5 linux/amd64\"\necho \"a second line\"", version: "go1.27.5"},
		{
			name: "a failing go says why", script: "echo 'go: parsing $GOFLAGS: unknown flag -badflag' >&2\nexit 2",
			is: []error{ErrVerificationFailed}, text: []string{"exit status 2", "go: parsing $GOFLAGS: unknown flag -badflag"},
		},
		{
			name: "only the first lines of stderr are shown", script: "i=0\nwhile [ $i -lt 40 ]; do echo \"explanation line $i\"; i=$((i+1)); done >&2\nexit 1",
			is: []error{ErrVerificationFailed}, text: []string{"explanation line 0", "explanation line 4"}, notText: []string{"explanation line 5"},
		},
		{
			name: "a huge line of stderr is cut", script: "printf '%03000d' 0 >&2\nexit 1",
			is: []error{ErrVerificationFailed}, text: []string{"exit status 1"}, maxLen: 1300,
		},
		{
			name: "the environment is clean", script: `echo "GOTOOLCHAIN=$GOTOOLCHAIN GOROOT=${GOROOT-unset} HOME=$HOME PATH=$PATH" >&2` + "\nexit 1",
			is: []error{ErrVerificationFailed}, text: []string{"GOTOOLCHAIN=local", "GOROOT=unset", "HOME=" + home, "PATH=/usr/bin:/bin"},
		},
		{
			name: "a go that never answers is killed", script: "exec sleep 30", timeout: 300 * time.Millisecond,
			is: []error{ErrVerificationFailed}, isNot: []error{context.Canceled},
			text: []string{"timed out", "signal: killed"}, maxElapsed: 10 * time.Second,
		},
		{
			name: "a descendant that keeps the output open does not hold up the timeout", script: grandchild, timeout: 300 * time.Millisecond,
			is: []error{ErrVerificationFailed}, text: []string{"timed out"}, maxElapsed: 10 * time.Second,
		},
		{
			name: "cancelling ends a go that never answers", script: "exec sleep 30", cancelAfter: 300 * time.Millisecond,
			is: []error{context.Canceled}, isNot: []error{ErrVerificationFailed}, maxElapsed: 10 * time.Second,
		},
		{
			name: "a descendant that keeps the output open does not hold up the cancellation", script: grandchild, cancelAfter: 300 * time.Millisecond,
			is: []error{context.Canceled}, isNot: []error{ErrVerificationFailed}, maxElapsed: 10 * time.Second,
		},
		{
			name: "a go that floods stdout is cut off", script: `while :; do echo "go version go1.27.5 linux/amd64"; done`, timeout: 5 * time.Second,
			is: []error{ErrVerificationFailed, errOutputTooLarge}, text: []string{"too large"}, notText: []string{"timed out"}, maxElapsed: 4 * time.Second,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			goroot := writeStub(t, tc.script)
			t.Cleanup(func() { killRecorded(filepath.Join(goroot, "bin", "go.pid")) })
			// The environment that go-up gives go when it does not run as root.
			v := New(gotool.OS{GOOS: runtime.GOOS}.Environ(os.Environ()))
			v.lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
			if tc.timeout > 0 {
				v.timeout = tc.timeout
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.cancelAfter > 0 {
				timer := time.AfterFunc(tc.cancelAfter, cancel)
				defer timer.Stop()
			}

			start := time.Now()
			res, err := v.Verify(ctx, Target{GOROOT: goroot, Version: "go1.27.5"})
			elapsed := time.Since(start)

			if len(tc.is) == 0 {
				if err != nil {
					t.Fatalf("Verify failed: %v", err)
				}
				if res.Version != tc.version || res.Status != StatusPathMissing {
					t.Errorf("Version = %q, Status = %q; want %q and %q", res.Version, res.Status, tc.version, StatusPathMissing)
				}
			} else if err == nil {
				t.Fatalf("Verify succeeded with %+v, want an error", res)
			}
			for _, want := range tc.is {
				if !errors.Is(err, want) {
					t.Errorf("error %q does not wrap %v", err, want)
				}
			}
			for _, not := range tc.isNot {
				if errors.Is(err, not) {
					t.Errorf("error %q wraps %v, want it not to", err, not)
				}
			}
			msg := ""
			if err != nil {
				msg = err.Error()
			}
			for _, want := range tc.text {
				if !strings.Contains(msg, want) {
					t.Errorf("error %q does not contain %q", msg, want)
				}
			}
			for _, not := range tc.notText {
				if strings.Contains(msg, not) {
					t.Errorf("error %q contains %q", msg, not)
				}
			}
			if tc.maxLen > 0 && len(msg) > tc.maxLen {
				t.Errorf("error has %d bytes, want at most %d: %.200q...", len(msg), tc.maxLen, msg)
			}
			if tc.maxElapsed > 0 && elapsed > tc.maxElapsed {
				t.Errorf("Verify took %v, want less than %v", elapsed, tc.maxElapsed)
			}
		})
	}
}

// TestVerifyNeverRunsAGoFromTheCurrentDirectory checks, with the real PATH lookup, that a
// "go" that PATH reaches through the current directory is reported but not executed.
func TestVerifyNeverRunsAGoFromTheCurrentDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stubs are shell scripts")
	}
	goroot := writeStub(t, `echo "go version go1.27.5 linux/amd64"`)
	cwd := t.TempDir()
	marker := filepath.Join(t.TempDir(), "executed")
	script := fmt.Sprintf("#!/bin/sh\necho executed > %q\necho \"go version go1.20.0 linux/amd64\"\n", marker)
	if err := os.WriteFile(filepath.Join(cwd, "go"), []byte(script), 0o755); err != nil {
		t.Fatalf("create the stub: %v", err)
	}
	empty := t.TempDir()
	t.Chdir(cwd)

	tests := []struct {
		name string
		path string
	}{
		{name: "dot first", path: ".:" + empty},
		{name: "dot last", path: empty + ":."},
		{name: "only dot", path: "."},
		{name: "an empty entry first", path: ":" + empty},
		{name: "an empty entry last", path: empty + ":"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("PATH", tc.path)
			v := New(gotool.OS{GOOS: runtime.GOOS}.Environ(os.Environ()))
			res, err := v.Verify(t.Context(), Target{GOROOT: goroot, Version: "go1.27.5"})
			if err != nil {
				t.Fatalf("Verify failed: %v", err)
			}
			if res.Status != StatusShadowed || res.PathBinary != "go" || res.PathVersion != "" {
				t.Errorf("Status = %q, PathBinary = %q, PathVersion = %q; want a shadow by \"go\" of unknown version", res.Status, res.PathBinary, res.PathVersion)
			}
			if want := []Warning{{WarnRelativePathEntry, "go"}}; !slices.Equal(res.Warnings, want) {
				t.Errorf("Warnings = %v, want %v", res.Warnings, want)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the go in the current directory was executed")
			}
		})
	}
}

// TestHelperProcess is re-executed by TestRunCommand; it is not a test.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_UP_VERIFY_HELPER") != "1" {
		return
	}
	fmt.Printf("%s|%s|%s", os.Getenv("GOTOOLCHAIN"), os.Getenv("GOROOT"), os.Getenv("HELPER_MARKER"))
	if os.Getenv("HELPER_FAIL") == "1" {
		os.Exit(3)
	}
	os.Exit(0)
}

func TestRunCommand(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable failed: %v", err)
	}
	args := []string{"-test.run=^TestHelperProcess$"}
	helperEnv := []string{"GO_UP_VERIFY_HELPER=1"}
	if root := os.Getenv("SYSTEMROOT"); root != "" {
		helperEnv = append(helperEnv, "SYSTEMROOT="+root)
	}

	t.Run("the given environment replaces the inherited one", func(t *testing.T) {
		t.Setenv("HELPER_MARKER", "inherited")
		t.Setenv("GOROOT", "/inherited")
		env := append(slices.Clone(helperEnv), "GOTOOLCHAIN=local")
		out, err := runCommand(context.Background(), env, exe, args...)
		if err != nil {
			t.Fatalf("runCommand failed: %v", err)
		}
		if got, want := string(out), "local||"; got != want {
			t.Errorf("output = %q, want %q", got, want)
		}
	})

	t.Run("a non-zero exit is an error", func(t *testing.T) {
		env := append(slices.Clone(helperEnv), "HELPER_FAIL=1")
		if _, err := runCommand(context.Background(), env, exe, args...); err == nil {
			t.Error("runCommand succeeded, want an error for exit status 3")
		}
	})

	t.Run("a missing program is an error", func(t *testing.T) {
		_, err := runCommand(context.Background(), helperEnv, filepath.Join(t.TempDir(), "missing"))
		if err == nil {
			t.Error("runCommand succeeded, want an error")
		}
	})
}

// TestVerifyWithTheRealFileSystem checks the symlink handling against real links, with
// everything else faked: it never runs a go binary.
func TestVerifyWithTheRealFileSystem(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// build creates the tree below root and returns the target GOROOT and what "go"
		// resolves to on PATH.
		build func(t *testing.T, root string, v *Verifier) (goroot, pathGo string)
		want  Status
	}{
		{
			name: "PATH holds a link to the new binary",
			build: func(t *testing.T, root string, v *Verifier) (string, string) {
				newBin := touch(t, v, root, "go1.27.5", "bin")
				pathGo := symlink(t, newBin, v.target().Join(root, "bin", v.target().GoExe()))
				return v.target().Join(root, "go1.27.5"), pathGo
			},
			want: StatusOK,
		},
		{
			name: "the target GOROOT is a link and PATH holds the real binary",
			build: func(t *testing.T, root string, v *Verifier) (string, string) {
				newBin := touch(t, v, root, "go1.27.5", "bin")
				goroot := symlink(t, v.target().Join(root, "go1.27.5"), v.target().Join(root, "current"))
				return goroot, newBin
			},
			want: StatusOK,
		},
		{
			name: "PATH holds a link to another binary",
			build: func(t *testing.T, root string, v *Verifier) (string, string) {
				touch(t, v, root, "go1.27.5", "bin")
				other := touch(t, v, root, "go1.22.0", "bin")
				pathGo := symlink(t, other, v.target().Join(root, "bin", v.target().GoExe()))
				return v.target().Join(root, "go1.27.5"), pathGo
			},
			want: StatusShadowed,
		},
		{
			name: "PATH holds a copy of the new binary",
			build: func(t *testing.T, root string, v *Verifier) (string, string) {
				touch(t, v, root, "go1.27.5", "bin")
				return v.target().Join(root, "go1.27.5"), touch(t, v, root, "copy", "bin")
			},
			want: StatusShadowed,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			v := New(nil)
			goroot, pathGo := tc.build(t, root, v)
			v.lookPath = func(string) (string, error) { return pathGo, nil }
			v.run = func(context.Context, []string, string, ...string) ([]byte, error) {
				return []byte(versionLine(target)), nil
			}

			got, err := v.Verify(t.Context(), Target{GOROOT: goroot, Version: target})
			if err != nil {
				t.Fatalf("Verify failed: %v", err)
			}
			if got.Status != tc.want {
				t.Errorf("Status = %q, want %q (GOROOT %s, PATH go %s)", got.Status, tc.want, goroot, pathGo)
			}
		})
	}
}

// touch creates root/dir/sub/go (go.exe on Windows) and returns its path.
func touch(t *testing.T, v *Verifier, root, dir, sub string) string {
	t.Helper()
	folder := v.target().Join(root, dir, sub)
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatalf("create %s: %v", folder, err)
	}
	file := v.target().Join(folder, v.target().GoExe())
	if err := os.WriteFile(file, []byte("binary"), 0o755); err != nil {
		t.Fatalf("create %s: %v", file, err)
	}
	return file
}

// symlink links name to target, skipping the test where the OS does not allow it.
func symlink(t *testing.T, target, name string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("create %s: %v", filepath.Dir(name), err)
	}
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot create symbolic links here: %v", err)
	}
	return name
}

// killRecorded ends the process whose ID a stub wrote to file, if it did.
func killRecorded(file string) {
	data, err := os.ReadFile(file)
	if err != nil {
		return
	}
	if pid, err := strconv.Atoi(strings.TrimSpace(string(data))); err == nil {
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
}
