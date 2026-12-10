//go:build unix

package cli

import (
	"os"
	"syscall"
)

// runSignals cancel a run: Ctrl+C, a request to terminate, and the terminal being closed.
var runSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}
