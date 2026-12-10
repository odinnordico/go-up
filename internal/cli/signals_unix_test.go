//go:build unix

package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRunSignals(t *testing.T) {
	t.Parallel()

	// Closing the terminal (SIGHUP) must clean up like Ctrl+C and termination do.
	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		if !slices.Contains(runSignals, sig) {
			t.Errorf("runSignals = %v, missing %v", runSignals, sig)
		}
	}
	if len(runSignals) != 3 {
		t.Errorf("runSignals = %v, want exactly SIGINT, SIGTERM and SIGHUP", runSignals)
	}
}

// signalHelperEnv makes the test binary act as the child of TestSignalContext; its value is the
// number of the signal to send. signalIgnoreEnv lists the numbers of the signals that the child
// ignores first, as nohup and a shell's background jobs do.
const (
	signalHelperEnv = "GO_UP_CLI_SIGNAL_HELPER"
	signalIgnoreEnv = "GO_UP_CLI_SIGNAL_IGNORE"
)

// TestSignalContext checks with real signals that the first one cancels the context of a run
// and that a second one ends the process, as it would not if the handler kept catching it, and
// that a signal the process started with ignored stays ignored. It runs the test binary as a
// child that signals itself.
func TestSignalContext(t *testing.T) {
	if number := os.Getenv(signalHelperEnv); number != "" {
		signalHelper(number, os.Getenv(signalIgnoreEnv))
	}
	t.Parallel()

	tests := []struct {
		name   string
		send   syscall.Signal
		ignore []syscall.Signal
		// cancels is whether the signal cancels the run; the next one then ends the process.
		cancels bool
	}{
		{name: "interrupt", send: syscall.SIGINT, cancels: true},
		{name: "terminate", send: syscall.SIGTERM, cancels: true},
		{name: "hangup", send: syscall.SIGHUP, cancels: true},
		{name: "hangup under nohup", send: syscall.SIGHUP, ignore: []syscall.Signal{syscall.SIGHUP}},
		{name: "interrupt of a background job", send: syscall.SIGINT, ignore: []syscall.Signal{syscall.SIGINT}},
		// With no signal left to catch, none cancels the run, not even one outside the set.
		{name: "every signal ignored", send: syscall.SIGWINCH, ignore: []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.cancels && signal.Ignored(tc.send) {
				t.Skipf("%v is ignored here, as in a background job or under nohup, so it never ends the process", tc.send)
			}
			ignore := make([]string, len(tc.ignore))
			for i, sig := range tc.ignore {
				ignore[i] = fmt.Sprint(int(sig))
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSignalContext$")
			cmd.Env = append(os.Environ(), fmt.Sprintf("%s=%d", signalHelperEnv, tc.send), signalIgnoreEnv+"="+strings.Join(ignore, " "))
			out, err := cmd.Output()

			if !tc.cancels {
				if string(out) != "not cancelled\n" || err != nil {
					t.Fatalf("the child wrote %q and ended with %v; want the run not cancelled and the signal ignored", out, err)
				}
				return
			}
			if string(out) != "cancelled\n" {
				t.Errorf("the first %v did not cancel the context (child output %q, %v)", tc.send, out, err)
			}
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				t.Fatalf("the child ended with %v, want it to be killed by %v", err, tc.send)
			}
			if status, ok := exit.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != tc.send {
				t.Errorf("the child ended with %v, want it to be killed by %v", exit, tc.send)
			}
		})
	}
}

// signalHelper ignores the signals numbered in ignore, sends itself the signal numbered send
// once and reports whether the context was cancelled; if it was, it sends the signal again until
// the default action ends the process.
func signalHelper(send, ignore string) {
	var sig syscall.Signal
	if _, err := fmt.Sscan(send, &sig); err != nil {
		os.Exit(2)
	}
	for _, field := range strings.Fields(ignore) {
		var ignored syscall.Signal
		if _, err := fmt.Sscan(field, &ignored); err != nil {
			os.Exit(2)
		}
		signal.Ignore(ignored)
	}
	// The process ends here, so the handler is never stopped by hand.
	ctx, _ := signalContext()
	_ = syscall.Kill(os.Getpid(), sig)
	select {
	case <-ctx.Done():
		fmt.Println("cancelled")
	case <-time.After(2 * time.Second):
		fmt.Println("not cancelled")
		os.Exit(0)
	}
	// The handler is released right after the context ends; until then a signal is caught.
	for range 100 {
		_ = syscall.Kill(os.Getpid(), sig)
		time.Sleep(100 * time.Millisecond)
	}
	os.Exit(0)
}
