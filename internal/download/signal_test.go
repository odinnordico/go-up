package download

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"testing"
)

// TestSignalCancelsTheDownloadAndCleansUp runs the pattern of the package documentation
// with real signals: the transfer stops, nothing is left in the temporary directory.
func TestSignalCancelsTheDownloadAndCleansUp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a process cannot send itself SIGINT or SIGTERM on Windows")
	}

	for _, sig := range []os.Signal{syscall.SIGINT, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			tmp := privateTempDir(t)

			ctx, stop := signal.NotifyContext(withTimeout(t), os.Interrupt, syscall.SIGTERM)
			defer stop()
			// Release the handler after the first signal, so that a second one is not
			// swallowed while the cleanup runs.
			go func() {
				<-ctx.Done()
				stop()
			}()
			ws, err := NewWorkspace()
			if err != nil {
				t.Fatalf("NewWorkspace failed: %v", err)
			}
			defer func() { _ = ws.Close() }()

			started := make(chan struct{}, 1)
			srv, _ := serve(t, serveThenWait(payload, len(payload)/2, len(payload), started))
			go func() {
				select {
				case <-started:
				case <-ctx.Done():
					return
				}
				self, err := os.FindProcess(os.Getpid())
				if err == nil {
					err = self.Signal(sig)
				}
				if err != nil {
					t.Errorf("send %v: %v", sig, err)
				}
			}()

			_, err = downloaderFor(srv).Download(ctx, ws.Dir(), artifactFor(srv.URL, payload))
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want one wrapping context.Canceled", err)
			}
			if left := leftovers(t, ws.Dir()); len(left) != 0 {
				t.Errorf("interrupted download left %q behind", left)
			}
			if err := ws.Close(); err != nil {
				t.Fatalf("Close failed: %v", err)
			}
			if left := leftovers(t, tmp); len(left) != 0 {
				t.Errorf("temporary directory still holds %q", left)
			}
		})
	}
}
