package cli

import "debug/pe"

// The Go file to install is chosen for the architecture of the machine, which is not the
// build's (runtime.GOARCH) when go-up runs emulated: an amd64 go-up under Rosetta 2 on Apple
// silicon, or under x64 emulation on Windows on ARM, would otherwise install amd64 Go, and could
// replace an arm64 one with it. nativeArch returns that architecture (arch_darwin.go,
// arch_windows.go, arch_other.go). What the platform reports is read through a function, so
// that tests can give every answer, and an error, on any host.

// rosettaArch returns the architecture of the Mac that a process built for goarch runs on.
// Rosetta 2 translates only amd64 code, and only on Apple silicon, so a translated process runs
// on arm64. sysctl reads a sysctl value: sysctl.proc_translated is 1 for a translated process,
// 0 for a native one, and does not exist before macOS 11, where nothing is translated. Any
// error leaves goarch.
func rosettaArch(goarch string, sysctl func(name string) (uint32, error)) string {
	if translated, err := sysctl("sysctl.proc_translated"); err == nil && translated == 1 {
		return "arm64"
	}
	return goarch
}

// machineArch returns the architecture of the Windows machine that a process built for goarch
// runs on. nativeMachine returns the native machine type (IMAGE_FILE_MACHINE_*) as
// IsWow64Process2 reports it, and only an ARM64 machine changes the answer: x64 emulation is a
// feature of Windows on ARM. An error leaves goarch: IsWow64Process2 exists from Windows 10
// 1709, the first with Windows on ARM, so without it the machine has no emulation to see.
func machineArch(goarch string, nativeMachine func() (uint16, error)) string {
	if machine, err := nativeMachine(); err == nil && machine == pe.IMAGE_FILE_MACHINE_ARM64 {
		return "arm64"
	}
	return goarch
}
