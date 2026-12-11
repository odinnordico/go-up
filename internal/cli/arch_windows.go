package cli

import (
	"runtime"

	"golang.org/x/sys/windows"
)

// nativeArch returns the architecture of the machine, whether go-up runs natively or emulated.
func nativeArch() string {
	return machineArch(runtime.GOARCH, func() (uint16, error) {
		var process, native uint16
		err := windows.IsWow64Process2(windows.CurrentProcess(), &process, &native)
		return native, err
	})
}
