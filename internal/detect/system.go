package detect

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

var errUnexpectedVersionOutput = errors.New("unexpected go version output")

// New returns a Detector backed by the real operating system. goEnv is the whole environment of
// every go that it runs (go env GOROOT, go version); detection itself reads the environment of
// the process.
func New(goEnv []string) *Detector {
	return &Detector{
		goos:         runtime.GOOS,
		env:          os.Environ(),
		goEnv:        append([]string{}, goEnv...),
		homeDir:      os.UserHomeDir,
		absPath:      filepath.Abs,
		lookPath:     exec.LookPath,
		evalSymlinks: filepath.EvalSymlinks,
		readFile:     os.ReadFile,
		exists:       pathExists,
		run:          runCommand,
		msiLocations: msiInstallLocations,
	}
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// runCommand runs name and returns its standard output. A nil env inherits the
// process environment.
func runCommand(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	// Do not wait forever for descendants that keep the output pipe open.
	cmd.WaitDelay = time.Second
	return cmd.Output()
}
