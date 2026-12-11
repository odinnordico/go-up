//go:build !darwin && !windows

package cli

import "runtime"

// nativeArch returns the architecture of the machine. Other systems do not report emulation, and
// go-up does not look for it (qemu-user, for one), so it is the build's.
func nativeArch() string { return runtime.GOARCH }
