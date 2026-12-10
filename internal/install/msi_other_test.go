//go:build !windows

package install

import (
	"os/exec"
	"testing"
)

// msiCmdLine is the command line msiCommand gives msiexec.
func msiCmdLine(cmd *exec.Cmd) string { return cmd.Args[0] }

func TestMSIExecOffWindows(t *testing.T) {
	if path, err := msiexecPath(); err == nil {
		t.Errorf("msiexecPath() = %q, want an error off Windows", path)
	}
	if dir, err := adminTempDir(); err == nil {
		t.Errorf("adminTempDir() = %q, want an error off Windows", dir)
	}
	if tokenElevated() {
		t.Error("tokenElevated() = true off Windows, which has no elevated tokens")
	}
}
