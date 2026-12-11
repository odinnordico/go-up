//go:build !darwin && !windows

package cli

import (
	"runtime"
	"testing"
)

// Without emulation to see, the architecture of the machine is the build's.
func TestNativeArch(t *testing.T) {
	if got := nativeArch(); got != runtime.GOARCH {
		t.Errorf("nativeArch() = %q, want %q", got, runtime.GOARCH)
	}
}
