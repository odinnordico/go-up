//go:build windows

package install

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

// msiCmdLine is the command line msiCommand gives msiexec.
func msiCmdLine(cmd *exec.Cmd) string { return cmd.SysProcAttr.CmdLine }

func TestMSIExecPath(t *testing.T) {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := msiexecPath(); err != nil || got != system+`\msiexec.exe` {
		t.Errorf("msiexecPath() = %q, %v; want %q", got, err, system+`\msiexec.exe`)
	}
}

func TestMSICommandIsVerbatim(t *testing.T) {
	const msiexec = `C:\Windows\system32\msiexec.exe`
	line := `"` + msiexec + `" /i "C:\Users\Jane Doe\AppData\Local\Temp\go-up 1\go.msi" /qn /norestart`
	cmd := msiCommand(msiexec, line)
	if cmd.Path != msiexec || cmd.SysProcAttr == nil || cmd.SysProcAttr.CmdLine != line {
		t.Errorf("msiCommand() runs %q with %+v, want %q with the command line %q", cmd.Path, cmd.SysProcAttr, msiexec, line)
	}
}

func TestCanWriteWindows(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	for _, need := range []dirAccess{accessCreate, accessRemove} {
		if err := canWrite(dir, need); err != nil {
			t.Errorf("canWrite(%q, %v) = %v, want nil for a directory of the user", dir, need, err)
		}
		if err := canWrite(missing, need); err == nil || errors.Is(err, fs.ErrPermission) {
			t.Errorf("canWrite(%q, %v) = %v, want an error that is not about permissions", missing, need, err)
		}
		if err := canWrite("bad\x00path", need); err == nil {
			t.Errorf("canWrite(%v) accepted a path with a NUL", need)
		}
	}
}

// TestCanWriteAsksForTheRightsNeeded checks the rights asked for: creating directories in the
// parent of GOROOT, and deleting GOROOT and the directories below it; not creating files, which
// Windows does not let users do in C:\, where C:\go is.
func TestCanWriteAsksForTheRightsNeeded(t *testing.T) {
	denied := windows.ERROR_ACCESS_DENIED
	tests := []struct {
		need     dirAccess
		openErr  error
		wantMask uint32
		wantPerm bool
	}{
		{need: accessCreate, wantMask: 0x0004},
		{need: accessRemove, wantMask: 0x00010000},
		{need: accessRemove, openErr: denied, wantMask: 0x00010000, wantPerm: true},
	}
	for _, tt := range tests {
		dir := t.TempDir()
		var asked []uint32
		err := checkAccess(dir, tt.need, func(name *uint16, access uint32) (windows.Handle, error) {
			asked = append(asked, access)
			if windows.UTF16PtrToString(name) != dir {
				t.Errorf("opened %q, want %q", windows.UTF16PtrToString(name), dir)
			}
			if tt.openErr != nil {
				return windows.InvalidHandle, tt.openErr
			}
			return openForAccess(name, access)
		})
		if len(asked) != 1 || asked[0] != tt.wantMask {
			t.Errorf("canWrite for %v asked for %#x, want %#x", tt.need, asked, tt.wantMask)
		}
		if (err != nil) != tt.wantPerm || errors.Is(err, fs.ErrPermission) != tt.wantPerm {
			t.Errorf("canWrite for %v = %v, want permission denied %v", tt.need, err, tt.wantPerm)
		}
	}
}

// TestIsElevatedWindows checks that IsElevated reads the token of the process.
func TestIsElevatedWindows(t *testing.T) {
	if got, want := IsElevated(), windows.GetCurrentProcessToken().IsElevated(); got != want {
		t.Errorf("IsElevated() = %v, want the token's %v", got, want)
	}
}

// TestCreateAdminDir checks the directory of the private copy of an .msi: new, and with an
// access list for SYSTEM and administrators only, protected from what is above.
func TestCreateAdminDir(t *testing.T) {
	base := t.TempDir()
	dir, err := createAdminDir(base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// An unelevated user owns the directory without being let in: as its owner, it may
		// still open the access list to everyone, and then remove it.
		_ = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, nil, nil)
		_ = os.Remove(dir)
	})
	if filepath.Dir(dir) != base || !strings.HasPrefix(filepath.Base(dir), "go-up-msi-") {
		t.Errorf("createAdminDir() = %q, want go-up-msi-* in %s", dir, base)
	}
	other, err := createAdminDir(base)
	if err != nil || other == dir {
		t.Errorf("createAdminDir() = %q, %v a second time, want another new directory", other, err)
	}
	if err == nil {
		t.Cleanup(func() {
			_ = windows.SetNamedSecurityInfo(other, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, nil, nil)
			_ = os.Remove(other)
		})
	}
	if _, err := createAdminDir(filepath.Join(base, "missing")); err == nil {
		t.Error("createAdminDir() made a directory in a directory that does not exist")
	}
	if underWine() {
		t.Skip("Wine makes access lists up from Unix modes instead of keeping them")
	}
	sd, err := windows.GetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		t.Fatal(err)
	}
	if got := sd.String(); got != adminDirSDDL {
		t.Errorf("the access list of %s is %q, want %q", dir, got, adminDirSDDL)
	}
}

// underWine reports whether the tests run under Wine.
func underWine() bool {
	return windows.NewLazySystemDLL("ntdll.dll").NewProc("wine_get_version").Find() == nil
}

// TestAdminTempDirIsInTheWindowsDirectory checks where the private directories are made.
func TestAdminTempDirIsInTheWindowsDirectory(t *testing.T) {
	windir, err := windows.GetWindowsDirectory()
	if err != nil {
		t.Fatal(err)
	}
	dir, err := adminTempDir()
	if err != nil {
		t.Skipf("cannot create a directory in %s\\Temp: %v", windir, err)
	}
	t.Cleanup(func() {
		_ = windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, nil, nil)
		_ = os.Remove(dir)
	})
	if !strings.EqualFold(filepath.Dir(dir), filepath.Join(windir, "Temp")) {
		t.Errorf("adminTempDir() = %q, want it in %s\\Temp", dir, windir)
	}
}

// TestLockFile checks that a locked file can be read by others, and not written, renamed or
// deleted, until the lock is closed.
func TestLockFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "go.msi")
	if err := os.WriteFile(path, []byte("package"), 0o600); err != nil {
		t.Fatal(err)
	}
	lock, err := lockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "package" {
		t.Errorf("reading the locked file = %q, %v; want it readable", data, err)
	}
	if f, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
		_ = f.Close()
		t.Error("the locked file was opened for writing")
	}
	if err := os.Rename(path, path+".x"); err == nil {
		t.Error("the locked file was renamed")
	}
	if err := os.Remove(path); err == nil {
		t.Error("the locked file was deleted")
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Errorf("removing the file once unlocked: %v", err)
	}
	if _, err := lockFile(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("lockFile() of a missing file = %v, want fs.ErrNotExist", err)
	}
}
