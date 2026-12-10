package download

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// privateTempDir points the temporary directory at a fresh folder, so that a test can
// tell whether a run left anything behind. It cannot be used in parallel tests.
func privateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir) // Unix
	t.Setenv("TMP", dir)    // Windows
	t.Setenv("TEMP", dir)   // Windows
	return dir
}

// leftovers returns the entries of dir.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	names := make([]string, len(entries))
	for i, e := range entries {
		names[i] = e.Name()
	}
	return names
}

func TestNewWorkspace(t *testing.T) {
	tmp := privateTempDir(t)

	ws, err := NewWorkspace()
	if err != nil {
		t.Fatalf("NewWorkspace failed: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close() })

	if filepath.Dir(ws.Dir()) != tmp {
		t.Errorf("Dir = %q, want a folder directly inside %q", ws.Dir(), tmp)
	}
	if !strings.HasPrefix(filepath.Base(ws.Dir()), "go-up-") {
		t.Errorf("Dir base = %q, want the go-up- prefix", filepath.Base(ws.Dir()))
	}
	info, err := os.Stat(ws.Dir())
	if err != nil {
		t.Fatalf("stat workspace: %v", err)
	}
	if !info.IsDir() {
		t.Fatalf("%s is not a directory", ws.Dir())
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o700 {
		t.Errorf("mode = %v, want 0700", info.Mode().Perm())
	}
}

func TestNewWorkspaceIsUniquePerRun(t *testing.T) {
	privateTempDir(t)

	first, err := NewWorkspace()
	if err != nil {
		t.Fatalf("first NewWorkspace failed: %v", err)
	}
	t.Cleanup(func() { _ = first.Close() })
	second, err := NewWorkspace()
	if err != nil {
		t.Fatalf("second NewWorkspace failed: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })

	if first.Dir() == second.Dir() {
		t.Errorf("both workspaces use %q", first.Dir())
	}
}

// TestNewWorkspaceReturnsAnAbsoluteDirectory checks that a relative TMPDIR does not make
// Dir depend on the working directory, which later code may change.
func TestNewWorkspaceReturnsAnAbsoluteDirectory(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows always resolves the temporary directory to a full path")
	}
	base := t.TempDir()
	t.Chdir(base)
	if err := os.Mkdir("tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", "tmp")

	ws, err := NewWorkspace()
	if err != nil {
		t.Fatalf("NewWorkspace failed: %v", err)
	}
	t.Cleanup(func() { _ = ws.Close() })

	if !filepath.IsAbs(ws.Dir()) {
		t.Fatalf("Dir = %q, want an absolute path", ws.Dir())
	}
	parent, err := os.Stat(filepath.Dir(ws.Dir()))
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.Stat(filepath.Join(base, "tmp"))
	if err != nil {
		t.Fatal(err)
	}
	if !os.SameFile(parent, want) {
		t.Errorf("Dir = %q, want it inside %q", ws.Dir(), filepath.Join(base, "tmp"))
	}
}

// TestNewWorkspaceFailsWhenTheWorkingDirectoryIsGone covers a relative TMPDIR that cannot
// be made absolute. Only Linux reports an error for a working directory that was removed.
func TestNewWorkspaceFailsWhenTheWorkingDirectoryIsGone(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux fails to resolve a removed working directory")
	}
	gone := t.TempDir()
	t.Chdir(gone)
	t.Setenv("TMPDIR", "tmp")
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}

	ws, err := NewWorkspace()
	if err == nil {
		_ = ws.Close()
		t.Fatal("NewWorkspace succeeded without a working directory to resolve TMPDIR against")
	}
	// Creating the directory would fail as well, so the message tells which step failed.
	if !strings.Contains(err.Error(), "locate temporary directory") {
		t.Errorf("error = %q, want it to say the temporary directory could not be located", err)
	}
}

func TestNewWorkspaceFailsWithoutTempDir(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	t.Setenv("TMPDIR", missing)
	t.Setenv("TMP", missing)
	t.Setenv("TEMP", missing)

	if ws, err := NewWorkspace(); err == nil {
		_ = ws.Close()
		t.Fatal("NewWorkspace succeeded without a temporary directory")
	}
}

func TestWorkspaceClose(t *testing.T) {
	tests := []struct {
		name  string
		setup func(t *testing.T, ws *Workspace)
	}{
		{name: "empty", setup: func(*testing.T, *Workspace) {}},
		{name: "with files and folders", setup: func(t *testing.T, ws *Workspace) {
			t.Helper()
			sub := filepath.Join(ws.Dir(), "sub")
			if err := os.Mkdir(sub, 0o700); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{filepath.Join(ws.Dir(), "a.tar.gz"), filepath.Join(sub, "b")} {
				if err := os.WriteFile(p, []byte("data"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
		}},
		{name: "already removed by someone else", setup: func(t *testing.T, ws *Workspace) {
			t.Helper()
			if err := os.RemoveAll(ws.Dir()); err != nil {
				t.Fatal(err)
			}
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmp := privateTempDir(t)
			ws, err := NewWorkspace()
			if err != nil {
				t.Fatalf("NewWorkspace failed: %v", err)
			}
			tc.setup(t, ws)

			for i := range 2 { // Close is idempotent.
				if err := ws.Close(); err != nil {
					t.Fatalf("Close #%d failed: %v", i+1, err)
				}
			}
			if left := leftovers(t, tmp); len(left) != 0 {
				t.Errorf("temporary directory still holds %q", left)
			}
		})
	}
}

// TestWorkspaceKeep checks that a kept workspace survives Close, however often it is called,
// with everything in it, so that an installer that may still be reading a file finds it.
func TestWorkspaceKeep(t *testing.T) {
	tests := []struct {
		name  string
		keeps int
	}{
		{name: "kept once", keeps: 1},
		{name: "kept twice", keeps: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tmp := privateTempDir(t)
			ws, err := NewWorkspace()
			if err != nil {
				t.Fatalf("NewWorkspace failed: %v", err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(ws.Dir()) })
			artifact := filepath.Join(ws.Dir(), "go.msi")
			if err := os.WriteFile(artifact, []byte("data"), 0o600); err != nil {
				t.Fatal(err)
			}

			for i := range tc.keeps {
				if got := ws.Keep(); got != ws.Dir() {
					t.Errorf("Keep #%d = %q, want the directory %q", i+1, got, ws.Dir())
				}
			}
			for i := range 2 {
				if err := ws.Close(); err != nil {
					t.Fatalf("Close #%d of a kept workspace failed: %v", i+1, err)
				}
			}
			if data, err := os.ReadFile(artifact); err != nil || string(data) != "data" {
				t.Errorf("after Close the kept file holds %q, %v; want it untouched", data, err)
			}
			if left := leftovers(t, tmp); len(left) != 1 || left[0] != filepath.Base(ws.Dir()) {
				t.Errorf("temporary directory holds %q, want only the kept workspace", left)
			}
		})
	}
}
