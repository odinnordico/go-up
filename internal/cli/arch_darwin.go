package cli

import (
	"runtime"

	"golang.org/x/sys/unix"
)

// nativeArch returns the architecture of the Mac, whether go-up runs natively or under Rosetta 2.
func nativeArch() string { return rosettaArch(runtime.GOARCH, unix.SysctlUint32) }
