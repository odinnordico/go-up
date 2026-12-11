package cli

import (
	"runtime"
	"testing"
)

// The arch of the Mac that runs the tests is the build's, unless it is an amd64 build under
// Rosetta 2 (a CI Mac or a developer's with amd64 Go), where it is arm64.
func TestNativeArch(t *testing.T) {
	got := nativeArch()
	if got != "amd64" && got != "arm64" {
		t.Fatalf("nativeArch() = %q, want amd64 or arm64", got)
	}
	if runtime.GOARCH == "arm64" && got != "arm64" {
		t.Errorf("nativeArch() = %q in an arm64 build, want arm64", got)
	}
}
