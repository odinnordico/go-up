package detect

import "github.com/odinnordico/go-up/internal/gotool"

// target returns the target operating system (d.goos). Paths and the environment are
// handled by its rules instead of the host's, so Windows and macOS layouts behave the same
// on any machine and can be tested everywhere.
func (d *Detector) target() gotool.OS { return gotool.OS{GOOS: d.goos} }
