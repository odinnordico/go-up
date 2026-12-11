//go:build !windows

package cli

import "os"

// isCygwinTerminal reports false: the terminal of Cygwin or MSYS2 is a pipe only on Windows.
func isCygwinTerminal(*os.File) bool { return false }
