//go:build !unix && !windows

package cli

import "syscall"

// ownProcessGroup: there are no process groups to start a child in here.
func ownProcessGroup() *syscall.SysProcAttr { return nil }
