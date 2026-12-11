package cli

import (
	"debug/pe"
	"runtime"
	"testing"

	"golang.org/x/sys/windows"
)

// The arch of the machine that runs the tests is the one that IsWow64Process2 reports, which is
// the build's unless it is an amd64 build under x64 emulation on Windows on ARM.
func TestNativeArch(t *testing.T) {
	var process, native uint16
	if err := windows.IsWow64Process2(windows.CurrentProcess(), &process, &native); err != nil {
		t.Fatalf("IsWow64Process2: %v", err)
	}
	want := map[uint16]string{pe.IMAGE_FILE_MACHINE_AMD64: "amd64", pe.IMAGE_FILE_MACHINE_ARM64: "arm64"}[native]
	if want == "" {
		t.Skipf("machine type %#x has no Go release for go-up", native)
	}
	got := nativeArch()
	if got != want {
		t.Errorf("nativeArch() = %q on machine type %#x, want %q", got, native, want)
	}
	if runtime.GOARCH == "arm64" && got != "arm64" {
		t.Errorf("nativeArch() = %q in an arm64 build, want arm64", got)
	}
}
