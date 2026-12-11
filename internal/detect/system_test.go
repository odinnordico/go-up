package detect

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestNewWiresEverySystemHook(t *testing.T) {
	t.Parallel()

	goEnv := []string{"GOTOOLCHAIN=local", "GOENV=off"}
	d := New(goEnv)
	if d.goos != runtime.GOOS {
		t.Errorf("goos = %q, want %q", d.goos, runtime.GOOS)
	}
	if !slices.Equal(d.goEnv, goEnv) {
		t.Errorf("goEnv = %q, want %q", d.goEnv, goEnv)
	}
	// A nil environment would give go the environment of the process.
	if New(nil).goEnv == nil {
		t.Error("New(nil) left goEnv nil")
	}
	hooks := map[string]bool{
		"homeDir":      d.homeDir == nil,
		"lookPath":     d.lookPath == nil,
		"evalSymlinks": d.evalSymlinks == nil,
		"readFile":     d.readFile == nil,
		"exists":       d.exists == nil,
		"run":          d.run == nil,
		"msiLocations": d.msiLocations == nil,
	}
	for name, missing := range hooks {
		if missing {
			t.Errorf("New() left %s unset", name)
		}
	}
}

// TestHelperProcess is re-executed by TestRunCommand; it is not a test.
func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_UP_DETECT_HELPER") != "1" {
		return
	}
	fmt.Printf("%s|%s|%s", os.Getenv("GOTOOLCHAIN"), os.Getenv("GOROOT"), os.Getenv("HELPER_MARKER"))
	if code, err := strconv.Atoi(os.Getenv("HELPER_EXIT")); err == nil {
		os.Exit(code)
	}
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
	helperEnv := []string{"GO_UP_DETECT_HELPER=1"}
	if root := os.Getenv("SYSTEMROOT"); root != "" {
		helperEnv = append(helperEnv, "SYSTEMROOT="+root)
	}

	t.Run("explicit environment replaces the inherited one", func(t *testing.T) {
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

	t.Run("nil environment is inherited", func(t *testing.T) {
		t.Setenv("GO_UP_DETECT_HELPER", "1")
		t.Setenv("HELPER_MARKER", "inherited")
		out, err := runCommand(context.Background(), nil, exe, args...)
		if err != nil {
			t.Fatalf("runCommand failed: %v", err)
		}
		if !strings.HasSuffix(string(out), "|inherited") {
			t.Errorf("output = %q, want the inherited marker", out)
		}
	})

	t.Run("non-zero exit is an error", func(t *testing.T) {
		env := append(slices.Clone(helperEnv), "HELPER_FAIL=1")
		if _, err := runCommand(context.Background(), env, exe, args...); err == nil {
			t.Error("runCommand succeeded, want an error for exit status 3")
		}
	})

	t.Run("missing program is an error", func(t *testing.T) {
		if _, err := runCommand(context.Background(), nil, filepath.Join(t.TempDir(), "missing")); err == nil {
			t.Error("runCommand succeeded, want an error")
		}
	})
}

// realFS returns a Detector backed by the real file system for everything
// except process execution and Windows Installer queries, which stay fake so
// the test never depends on the host's package managers.
func realFS(t *testing.T, entry, home string, run func(name string, args ...string) ([]byte, error)) *Detector {
	t.Helper()
	d := New(nil)
	d.env = nil
	d.lookPath = func(string) (string, error) { return entry, nil }
	d.homeDir = func() (string, error) { return home, nil }
	d.run = func(_ context.Context, _ []string, name string, args ...string) ([]byte, error) {
		return run(name, args...)
	}
	d.msiLocations = func(string) ([]string, error) { return nil, nil }
	return d
}

func writeFile(t *testing.T, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.WriteFile(name, []byte(content), 0o755); err != nil {
		t.Fatalf("WriteFile failed: %v", err)
	}
}

func symlink(t *testing.T, target, name string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
		t.Fatalf("MkdirAll failed: %v", err)
	}
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("symlinks are not available: %v", err)
	}
}

func noCommands(name string, args ...string) ([]byte, error) { return nil, errExit }

func TestDetectWithRealSymlinks(t *testing.T) {
	t.Run("shim matched only through its resolved target", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks failed: %v", err)
		}
		goRoot := filepath.Join(root, "tools", "mise", "installs", "go", "1.27.5")
		realBin := filepath.Join(goRoot, "bin", "go")
		writeFile(t, realBin, "")
		writeFile(t, filepath.Join(goRoot, "VERSION"), "go1.27.5\n")
		entry := filepath.Join(root, "local", "bin", "go")
		symlink(t, realBin, entry)

		d := realFS(t, entry, root, func(name string, args ...string) ([]byte, error) {
			if name == entry && slices.Equal(args, []string{"env", "GOROOT"}) {
				return []byte(goRoot + "\n"), nil
			}
			return nil, errExit
		})
		got, err := d.Detect(t.Context())
		if err != nil {
			t.Fatalf("Detect failed: %v", err)
		}
		if got.Mode != ModeManaged || got.ManagerName != "mise" {
			t.Errorf("Mode = %q, manager = %q; want managed by mise", got.Mode, got.ManagerName)
		}
		if got.GoBinary != entry || got.ResolvedBinary != realBin {
			t.Errorf("GoBinary = %q, ResolvedBinary = %q; want %q and %q", got.GoBinary, got.ResolvedBinary, entry, realBin)
		}
		if got.GOROOT != goRoot || got.Version != "go1.27.5" {
			t.Errorf("GOROOT = %q, Version = %q; want %q and go1.27.5", got.GOROOT, got.Version, goRoot)
		}
	})

	t.Run("GOROOT follows the resolved binary of an archive install", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks failed: %v", err)
		}
		goRoot := filepath.Join(root, "lib", "go-1.27.5")
		realBin := filepath.Join(goRoot, "bin", "go")
		writeFile(t, realBin, "")
		writeFile(t, filepath.Join(goRoot, "VERSION"), "go1.27.5\ntime 2026-12-01T00:00:00Z\n")
		entry := filepath.Join(root, "bin", "go")
		symlink(t, realBin, entry)

		got, err := realFS(t, entry, root, noCommands).Detect(t.Context())
		if err != nil {
			t.Fatalf("Detect failed: %v", err)
		}
		if got.Mode != ModeArchive || got.ManagerName != "" {
			t.Errorf("Mode = %q, manager = %q; want archive without a manager", got.Mode, got.ManagerName)
		}
		if got.GOROOT != goRoot || got.Version != "go1.27.5" {
			t.Errorf("GOROOT = %q, Version = %q; want %q and go1.27.5", got.GOROOT, got.Version, goRoot)
		}
		if got.GoBinary != entry || got.ResolvedBinary != realBin {
			t.Errorf("GoBinary = %q, ResolvedBinary = %q; want %q and %q", got.GoBinary, got.ResolvedBinary, entry, realBin)
		}
	})

	t.Run("GOROOT environment variable naming the same tree through a symlink is not a conflict", func(t *testing.T) {
		root, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatalf("EvalSymlinks failed: %v", err)
		}
		goRoot := filepath.Join(root, "go")
		writeFile(t, filepath.Join(goRoot, "bin", "go"), "")
		writeFile(t, filepath.Join(goRoot, "VERSION"), "go1.27.5\n")
		alias := filepath.Join(root, "current")
		symlink(t, goRoot, alias)

		d := realFS(t, filepath.Join(goRoot, "bin", "go"), root, noCommands)
		d.env = []string{"GOROOT=" + alias}
		got, err := d.Detect(t.Context())
		if err != nil {
			t.Fatalf("Detect failed: %v", err)
		}
		if len(got.Warnings) != 0 {
			t.Errorf("Warnings = %v, want none", got.Warnings)
		}
	})
}

// TestOwnsClassifiesRealExitStatuses runs real processes, so that the exit
// status really comes from *exec.ExitError: 0 means owned, 1 means no owner,
// any other status or a missing program is told apart from "no owner" only for
// the status (a package manager that is not installed owns nothing).
func TestOwnsClassifiesRealExitStatuses(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable failed: %v", err)
	}
	t.Setenv("GO_UP_DETECT_HELPER", "1")
	args := []string{"-test.run=^TestHelperProcess$"}
	const missing = "go-up-no-such-package-manager"

	tests := []struct {
		name      string
		exit      string
		program   string
		wantOwned bool
		wantErr   bool
	}{
		{name: "owned", exit: "0", program: exe, wantOwned: true},
		{name: "no owner", exit: "1", program: exe},
		{name: "fatal error", exit: "2", program: exe, wantErr: true},
		{name: "unexpected status", exit: "127", program: exe, wantErr: true},
		{name: "program not installed", program: missing},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HELPER_EXIT", tc.exit)
			owned, err := New(nil).owns(context.Background(), tc.program, args...)
			if owned != tc.wantOwned || (err != nil) != tc.wantErr {
				t.Errorf("owns = (%v, %v), want owned %v and error %v", owned, err, tc.wantOwned, tc.wantErr)
			}
		})
	}
}

// TestPathExists checks the exists hook against the real file system.
func TestPathExists(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, "VERSION")
	if err := os.WriteFile(file, []byte("go1.27.5\n"), 0o644); err != nil {
		t.Fatalf("create %s: %v", file, err)
	}

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "a file", path: file, want: true},
		{name: "a directory", path: dir, want: true},
		{name: "a missing name", path: filepath.Join(dir, "missing")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := pathExists(tc.path); got != tc.want {
				t.Errorf("pathExists(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}
}
