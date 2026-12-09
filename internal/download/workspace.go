package download

import (
	"fmt"
	"os"
	"path/filepath"
)

// Workspace is the temporary directory of one run. Everything a run downloads goes
// inside it, so that removing the directory removes every trace.
type Workspace struct {
	dir string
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

// Close removes the directory and everything in it. It can be called more than once,
// and succeeds when the directory is already gone.
func (w *Workspace) Close() error { return os.RemoveAll(w.dir) }
