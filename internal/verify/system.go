package verify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// New returns a Verifier backed by the real operating system. goEnv is the whole environment of
// every go that it runs; the verification itself reads the environment of the process.
func New(goEnv []string) *Verifier {
	return &Verifier{
		goos:         runtime.GOOS,
		env:          os.Environ(),
		goEnv:        append([]string{}, goEnv...),
		lookPath:     exec.LookPath,
		evalSymlinks: filepath.EvalSymlinks,
		run:          runCommand,
		timeout:      commandTimeout,
	}
}

// The most output a go is read for. "go version" prints a line, so more than this is a
// program that is not go, or one that is broken.
const (
	maxStdout = 64 << 10
	maxStderr = 8 << 10
)

var errOutputTooLarge = errors.New("output too large")

// runCommand runs name with exactly env and returns its standard output. When it fails
// with an exit status, the error is an *exec.ExitError with the start of stderr in it. It
// fails with errOutputTooLarge when the output passes maxStdout.
func runCommand(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
	stdout := &capWriter{limit: maxStdout, strict: true}
	stderr := &capWriter{limit: maxStderr}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = env
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	// Do not wait forever for descendants that keep the output pipe open.
	cmd.WaitDelay = time.Second
	err := cmd.Run()
	if stdout.over {
		// The pipe was closed on the process, so its exit status is not the cause.
		return nil, fmt.Errorf("%w: more than %d bytes", errOutputTooLarge, maxStdout)
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		exit.Stderr = stderr.buf.Bytes()
	}
	return stdout.buf.Bytes(), err
}

// capWriter keeps what is written to it, up to limit bytes. A strict writer refuses a
// write that would pass the limit, which makes the copy from the process stop and closes
// the pipe; a lenient one accepts it and drops the excess. over records that it happened.
type capWriter struct {
	limit  int
	strict bool
	buf    bytes.Buffer
	over   bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	room := w.limit - w.buf.Len()
	if len(p) <= room {
		return w.buf.Write(p)
	}
	w.over = true
	if w.strict {
		return 0, errOutputTooLarge
	}
	w.buf.Write(p[:room])
	return len(p), nil
}
