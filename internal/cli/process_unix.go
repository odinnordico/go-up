//go:build unix

package cli

import "syscall"

// ownProcessGroup starts a child in a process group of its own, which the terminal's Ctrl+C does
// not reach.
func ownProcessGroup() *syscall.SysProcAttr { return &syscall.SysProcAttr{Setpgid: true} }
