package install

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// GOROOTState says what a target GOROOT holds.
type GOROOTState int

const (
	// GOROOTAbsent: nothing exists at the path, and its parent directory does.
	GOROOTAbsent GOROOTState = iota + 1
	// GOROOTEmpty: the path is an empty directory.
	GOROOTEmpty
	// GOROOTRecognized: the path is a Go root, that is, it has a VERSION file starting with a
	// go version and a regular bin/go (bin/go.exe on Windows).
	GOROOTRecognized
)

// GuardGOROOT decides whether path may be replaced by a new Go installation. It follows
// symbolic links and returns the resolved absolute path, which is the one to install into,
// with what it holds.
//
// Only an absent path, an empty directory or a recognized Go root pass, and never a filesystem
// root, a home directory or a source checkout (a directory holding .git); anything else is
// reported as ErrUnsafeGOROOT with the reason. The home directories are the one of the current
// user and home, when it is not empty: the home of the user on whose behalf a privileged
// process runs, which can differ from its own. An absent path needs an existing parent
// directory, since the new tree is staged next to it. A path that cannot be resolved or
// inspected because of the system, such as a directory that cannot be entered, is an
// ErrInstallFailed that wraps the system's error, not an unsafe target.
//
// When the process runs as root, the parent of the target and every directory above it must
// also be owned by root and not be writable by their group or by others, unless sticky:
// someone who can write there could replace the staging directory or the backup that the
// installation trusts, or the parent itself.
func GuardGOROOT(path, home string) (resolved string, state GOROOTState, err error) {
	return newArchiveInstaller().guard(path, home)
}

func (i *archiveInstaller) guard(path, home string) (string, GOROOTState, error) {
	if path == "" {
		return "", 0, fmt.Errorf("%w: the path is empty", ErrUnsafeGOROOT)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", 0, installFailed("locate "+path, err)
	}
	resolved, exists, err := resolveGOROOT(abs)
	if err != nil {
		return "", 0, err
	}
	if filepath.Dir(resolved) == resolved {
		return "", 0, unsafeGOROOT(resolved, "it is a filesystem root")
	}
	if err := i.checkParent(resolved); err != nil {
		return "", 0, err
	}
	if !exists {
		return resolved, GOROOTAbsent, nil
	}

	info, err := os.Stat(resolved)
	if err != nil {
		return "", 0, installFailed("inspect "+resolved, err)
	}
	if !info.IsDir() {
		return "", 0, unsafeGOROOT(resolved, "it is not a directory")
	}
	homes := []string{home}
	if own, err := i.homeDir(); err == nil {
		homes = append(homes, own)
	}
	for _, h := range homes {
		// SameFile sees through links and spellings, and h may be empty or missing.
		if homeInfo, err := os.Stat(h); err == nil && os.SameFile(info, homeInfo) {
			return "", 0, unsafeGOROOT(resolved, "it is the home directory")
		}
	}

	empty, err := isEmptyDir(resolved)
	if err != nil {
		return "", 0, installFailed("read "+resolved, err)
	}
	if empty {
		return resolved, GOROOTEmpty, nil
	}
	if err := i.isGoRoot(resolved); err != nil {
		var reason notGoRoot
		if errors.As(err, &reason) {
			return "", 0, unsafeGOROOT(resolved, "%v", err)
		}
		return "", 0, installFailed("inspect "+resolved, err)
	}
	return resolved, GOROOTRecognized, nil
}

// resolveGOROOT resolves the symbolic links of abs. When nothing exists there it resolves the
// parent instead, because the new tree is created next to it. A dangling link is not absent:
// replacing it would destroy the link.
func resolveGOROOT(abs string) (resolved string, exists bool, err error) {
	resolved, err = filepath.EvalSymlinks(abs)
	switch {
	case err == nil:
		return resolved, true, nil
	case !errors.Is(err, fs.ErrNotExist):
		if !errors.As(err, new(syscall.Errno)) {
			// EvalSymlinks gives up on a loop of links with an error of its own; everything else
			// comes from the system and says nothing about the target.
			return "", false, unsafeGOROOT(abs, "it cannot be resolved: %v", err)
		}
		return "", false, installFailed("resolve "+abs, err)
	}
	if _, err := os.Lstat(abs); err == nil {
		return "", false, unsafeGOROOT(abs, "it is a symbolic link to a path that does not exist")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(abs))
	if err != nil {
		return "", false, installFailed("locate the parent directory of "+abs, err)
	}
	return filepath.Join(parent, filepath.Base(abs)), false, nil
}

// checkParent applies the extra care of a run as root to the parent of the resolved target.
func (i *archiveInstaller) checkParent(resolved string) error {
	if i.euid() != 0 {
		return nil
	}
	return checkRootTrust(resolved, i.lstat, i.ownerOf)
}

// checkRootTrust applies the rule of a run as root to the parent of the resolved target and to
// every directory above it: a user who can change any of them could put a directory of their
// own in place of the parent, and with it replace what root installs there. It returns
// ErrUnsafeGOROOT naming the first one that fails, and ErrInstallFailed when one cannot be
// inspected.
func checkRootTrust(resolved string, lstat func(string) (fs.FileInfo, error), ownerOf func(fs.FileInfo) (int, bool)) error {
	reason, err := untrustedDir(filepath.Dir(resolved), lstat, ownerOf, 0)
	switch {
	case err != nil:
		return err
	case reason != "":
		return unsafeGOROOT(resolved, "%s, so someone other than root could replace what root installs there", reason)
	}
	return nil
}

// untrustedDir walks from dir, an absolute path without symbolic links, up to the root of its
// file system, and describes the first directory that a user other than root or trusted could
// change: one owned by another user, one writable by its group or by others that is not
// sticky (in a sticky one, such as /tmp, others cannot rename what they do not own), or
// something that is not a directory. It returns "" when there is none, and also as soon as the
// owner of a directory cannot be told (Windows). An lstat that fails is ErrInstallFailed.
func untrustedDir(dir string, lstat func(string) (fs.FileInfo, error), ownerOf func(fs.FileInfo) (int, bool), trusted int) (string, error) {
	for d := dir; ; d = filepath.Dir(d) {
		info, err := lstat(d)
		if err != nil {
			return "", installFailed("inspect "+d, err)
		}
		owner, known := ownerOf(info)
		switch {
		case !info.IsDir():
			return fmt.Sprintf("%s is not a directory", d), nil
		case !known:
			return "", nil
		case owner != 0 && owner != trusted:
			return fmt.Sprintf("%s is owned by user %d", d, owner), nil
		case info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0:
			return fmt.Sprintf("%s is writable by its group or by others and is not sticky", d), nil
		}
		if filepath.Dir(d) == d {
			return "", nil
		}
	}
}

func isEmptyDir(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	if _, err := f.Readdirnames(1); err != nil {
		if errors.Is(err, io.EOF) {
			return true, nil
		}
		return false, err
	}
	return false, nil
}

// notGoRoot is the reason a directory is not a Go root, as opposed to a failure to find out.
type notGoRoot string

func (r notGoRoot) Error() string { return string(r) }

// isGoRoot returns nil when dir is a Go root, a notGoRoot error saying why when it is not, and
// the operating system's error when that could not be told. The same test runs on the staged
// tree, so that an installation can always be upgraded later.
func (i *archiveInstaller) isGoRoot(dir string) error {
	if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
		return notGoRoot("it is a source checkout (it contains .git)")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	versionFile := filepath.Join(dir, "VERSION")
	if err := regularFile(versionFile); err != nil {
		return fmt.Errorf("VERSION: %w", err)
	}
	version, err := readHead(versionFile, len("go0"))
	if err != nil {
		return err
	}
	if !isGoVersionFile(version) {
		return notGoRoot("its VERSION file does not start with a go version")
	}

	if err := regularFile(i.goBinary(dir)); err != nil {
		return fmt.Errorf("go binary: %w", err)
	}
	return nil
}

// regularFile returns nil when path is a regular file, a notGoRoot error when it is missing or
// something else, and the operating system's error when it could not be inspected.
func regularFile(path string) error {
	info, err := os.Stat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return notGoRoot("it does not exist")
	case err != nil:
		return err
	case !info.Mode().IsRegular():
		return notGoRoot("it is not a regular file")
	}
	return nil
}

// readHead returns up to n bytes from the start of the file at path.
func readHead(path string, n int) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	buf := make([]byte, n)
	read, err := io.ReadFull(f, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, err
	}
	return buf[:read], nil
}

// isGoVersionFile reports whether b starts with "go" and a digit, as in "go1.27.5".
func isGoVersionFile(b []byte) bool {
	return len(b) >= 3 && b[0] == 'g' && b[1] == 'o' && b[2] >= '0' && b[2] <= '9'
}
