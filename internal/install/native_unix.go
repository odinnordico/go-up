//go:build unix

package install

import (
	"io/fs"
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// openArtifactFlags opens the artifact without following a symbolic link in its last element,
// and without blocking on a FIFO put in its place.
const openArtifactFlags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// tokenElevated: Unix has no elevated token; administrator rights are those of root.
func tokenElevated() bool { return false }

// canWrite asks the system, without writing, whether entries can be created, renamed and
// removed in dir, which is what both kinds of dirAccess need: write and search permission.
// access(2) checks the real user, which is the effective one for go-up.
func canWrite(dir string, _ dirAccess) error {
	if err := unix.Access(dir, unix.W_OK|unix.X_OK); err != nil {
		return &fs.PathError{Op: "access", Path: dir, Err: err}
	}
	return nil
}

// ownProcessGroup starts a child in a process group of its own, which the Ctrl+C of the
// terminal, sent to the foreground group, does not reach.
func ownProcessGroup() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
