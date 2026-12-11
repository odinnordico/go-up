package cli

import (
	"syscall"
	"testing"
)

func TestOwnProcessGroup(t *testing.T) {
	t.Parallel()

	// The console's Ctrl+C does not reach a process in a group of its own.
	if attr := ownProcessGroup(); attr == nil || attr.CreationFlags&syscall.CREATE_NEW_PROCESS_GROUP == 0 {
		t.Errorf("ownProcessGroup() = %+v, want CREATE_NEW_PROCESS_GROUP", attr)
	}
}
