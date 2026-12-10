//go:build windows

package install

import (
	"crypto/rand"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// openArtifactFlags: Windows has no O_NOFOLLOW. The privileged step, which needs it, does not
// run here; the private copy of a silent .msi is made after an lstat that refuses links, and
// checked to be of the file inspected.
const openArtifactFlags = os.O_RDONLY

// The rights an archive installation needs on a directory, which x/sys/windows does not all
// name: FILE_ADD_SUBDIRECTORY to create the staging directory in the parent of GOROOT and to
// rename directories into it, and DELETE to rename GOROOT away and to delete the directories
// of the old tree. Creating files is not needed: the files go into the staging directory,
// which the installation creates and owns.
const (
	fileAddSubdirectory = 0x0004
	accessDelete        = windows.DELETE
)

// tokenElevated reports whether the token of the process is elevated, as User Account Control
// sees it.
func tokenElevated() bool { return windows.GetCurrentProcessToken().IsElevated() }

// canWrite asks the system, without writing, whether the rights of the process allow need in
// dir: opening it for those rights runs the same access check as using them.
func canWrite(dir string, need dirAccess) error {
	return checkAccess(dir, need, openForAccess)
}

// accessMask is the right canWrite asks for need.
func accessMask(need dirAccess) uint32 {
	if need == accessCreate {
		return fileAddSubdirectory
	}
	return accessDelete
}

// checkAccess opens dir with open for the right that need takes, and closes it at once.
func checkAccess(dir string, need dirAccess, open func(name *uint16, access uint32) (windows.Handle, error)) error {
	p, err := windows.UTF16PtrFromString(dir)
	if err != nil {
		return &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	h, err := open(p, accessMask(need))
	if err != nil {
		return &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	return windows.CloseHandle(h)
}

// openForAccess opens an existing directory for access, sharing it with everyone.
func openForAccess(name *uint16, access uint32) (windows.Handle, error) {
	return windows.CreateFile(name, access,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
}

// ownProcessGroup starts a child in a process group of its own, which a Ctrl+C on the console
// does not reach.
func ownProcessGroup() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// msiexecPath is msiexec.exe in the system directory, which is never looked up in PATH or the
// current directory.
func msiexecPath() (string, error) {
	dir, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "msiexec.exe"), nil
}

// msiCommand runs msiexec with line as its command line, verbatim: msiexec parses it itself,
// by rules that are not those Go quotes arguments for.
func msiCommand(msiexec, line string) *exec.Cmd {
	cmd := exec.Command(msiexec)
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: line}
	return cmd
}

// adminDirSDDL is the access list of the directory of a private copy: full control for SYSTEM
// (SY) and the Administrators group (BA), passed on to what is created in it (OICI), and
// protected (P), so that nothing is inherited from the directory above.
const adminDirSDDL = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)"

// adminTempDir creates a directory that only SYSTEM and administrators can use in the Temp
// directory of Windows, outside the user's %TEMP%, which processes of the user that are not
// elevated can write to.
func adminTempDir() (string, error) {
	windir, err := windows.GetWindowsDirectory()
	if err != nil {
		return "", err
	}
	return createAdminDir(filepath.Join(windir, "Temp"))
}

// createAdminDir creates a new directory go-up-msi-<random> in base with adminDirSDDL as its
// access list, from the start: there is no moment when others could open it. The name has 130
// random bits, so it is neither taken by chance nor guessed in advance; should it exist,
// CreateDirectory fails rather than using it.
func createAdminDir(base string) (string, error) {
	sd, err := windows.SecurityDescriptorFromString(adminDirSDDL)
	if err != nil {
		return "", err
	}
	sa := &windows.SecurityAttributes{SecurityDescriptor: sd}
	sa.Length = uint32(unsafe.Sizeof(*sa))
	dir := filepath.Join(base, "go-up-msi-"+rand.Text())
	p, err := windows.UTF16PtrFromString(dir)
	if err == nil {
		err = windows.CreateDirectory(p, sa)
	}
	if err != nil {
		return "", &fs.PathError{Op: "mkdir", Path: dir, Err: err}
	}
	return dir, nil
}

// lockFile opens name for reading, sharing it only with readers until it is closed: nobody can
// write, rename or delete it meanwhile, and msiexec can still read it.
func lockFile(name string) (*os.File, error) {
	p, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: err}
	}
	return os.NewFile(uintptr(h), name), nil
}
