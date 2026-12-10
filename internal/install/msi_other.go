//go:build !windows

package install

import (
	"errors"
	"os"
	"os/exec"
)

// msiexecPath fails: there is no Windows Installer here.
func msiexecPath() (string, error) { return "", errors.New("msiexec exists only on Windows") }

// adminTempDir fails: only Windows has a directory for administrators to make.
func adminTempDir() (string, error) {
	return "", errors.New("a directory only administrators can use is made only on Windows")
}

// lockFile opens name for reading. Only Windows can keep others from writing it meanwhile;
// InstallNative refuses an .msi elsewhere, and tests of other systems only follow the steps.
func lockFile(name string) (*os.File, error) { return os.Open(name) }

// msiCommand runs msiexec. Only Windows can run it; InstallNative refuses an .msi elsewhere,
// and tests of other systems only look at the command.
func msiCommand(msiexec, line string) *exec.Cmd {
	cmd := exec.Command(msiexec)
	cmd.Args = []string{line}
	return cmd
}
