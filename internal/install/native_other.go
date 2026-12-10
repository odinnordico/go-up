//go:build !unix && !windows

package install

import (
	"os"
	"syscall"
)

const openArtifactFlags = os.O_RDONLY

// tokenElevated: there is no elevated token here.
func tokenElevated() bool { return false }

// canWrite cannot tell here; the installation reports what it cannot write.
func canWrite(string, dirAccess) error { return nil }

func ownProcessGroup() *syscall.SysProcAttr { return nil }
