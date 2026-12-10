package download

import (
	"fmt"
	"os"
	"path/filepath"
)

// Workspace is the temporary directory of one run. Everything a run downloads goes
// inside it, so that removing the directory removes every trace. Its methods must not be
// called concurrently.
type Workspace struct {
	dir  string
	kept bool
}

// NewWorkspace creates a private (mode 0700) directory named go-up-* in the system's
// temporary directory. Dir is absolute even when TMPDIR is relative, so it keeps naming
// the same place if the working directory changes. The caller must Close it.
func NewWorkspace() (*Workspace, error) {
	base, err := filepath.Abs(os.TempDir())
	if err != nil {
		return nil, fmt.Errorf("download: locate temporary directory: %w", err)
	}
	dir, err := os.MkdirTemp(base, "go-up-*")
	if err != nil {
		return nil, fmt.Errorf("download: create temporary directory: %w", err)
	}
	return &Workspace{dir: dir}, nil
}

// Dir returns the path of the directory.
func (w *Workspace) Dir() string { return w.dir }

// Keep makes Close leave the directory and everything in it in place, and returns its path
// for the user to be told about. It is for a file that another program may still be
// reading, such as an installer that go-up stopped waiting for.
func (w *Workspace) Keep() string {
	w.kept = true
	return w.dir
}

// Close removes the directory and everything in it, unless Keep was called. It can be
// called more than once, and succeeds when the directory is already gone.
func (w *Workspace) Close() error {
	if w.kept {
		return nil
	}
	return os.RemoveAll(w.dir)
}
