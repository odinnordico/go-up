//go:build !unix

package cli

import (
	"os"
	"syscall"
)

// runSignals cancel a run: Ctrl+C and a request to terminate, which Windows also sends when the
// console window is closed or the user signs out.
var runSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}
