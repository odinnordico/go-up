package verify

import (
	"path"
	"strings"

	"github.com/odinnordico/go-up/internal/gotool"
)

// target returns the target operating system (v.goos). Paths and the environment are
// handled by its rules instead of the host's, so Windows and macOS layouts behave the same
// on any machine and can be tested everywhere.
func (v *Verifier) target() gotool.OS { return gotool.OS{GOOS: v.goos} }

// shell returns the user's login shell when it is one the guidance has a form for. A login
// shell may be named with a leading dash ("-zsh"). On macOS, where zsh is the default, an
// unset SHELL means zsh.
func (v *Verifier) shell() string {
	if v.goos == "windows" {
		return ""
	}
	sh := v.target().Getenv(v.env, "SHELL")
	if sh == "" && v.goos == "darwin" {
		return "zsh"
	}
	switch name := strings.TrimPrefix(path.Base(sh), "-"); name {
	case "bash", "zsh", "fish":
		return name
	}
	return ""
}
