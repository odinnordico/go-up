package cli

import (
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// openPTY opens a pseudo-terminal and returns its two ends.
func openPTY(t *testing.T) (master, slave *os.File) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = master.Close() })
	if err := unix.IoctlSetPointerInt(int(master.Fd()), unix.TIOCSPTLCK, 0); err != nil {
		t.Skip(err)
	}
	n, err := unix.IoctlGetInt(int(master.Fd()), unix.TIOCGPTN)
	if err != nil {
		t.Skip(err)
	}
	slave, err = os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Skip(err)
	}
	t.Cleanup(func() { _ = slave.Close() })
	return master, slave
}

// TestInstallOnTerminal checks what a terminal changes: the question can be asked, and the
// progress of the download rewrites one line, which ends before anything else is written, also
// when the download stops part-way.
func TestInstallOnTerminal(t *testing.T) {
	t.Parallel()

	_, slave := openPTY(t)
	if !isTerminal(slave) || !newSystem(slave, io.Discard, io.Discard).terminal {
		t.Error("a pseudo-terminal is not a terminal")
	}

	// short serves files that end before the size that the feed and the server announce.
	short := feed{stable: servable(releases.stable), download: func(r *http.Request) (*http.Response, error) {
		resp := respond(r, http.StatusOK, strings.TrimPrefix(r.URL.Path, "/dl/"))
		resp.ContentLength += 10
		return resp, nil
	}}
	for i := range short.stable[0].Files {
		short.stable[0].Files[i].Size += 10
	}
	tests := []struct {
		name string
		feed feed
		code int
		// last is the last line of the progress, ended, and after what follows it.
		last, after string
	}{
		{name: "complete download", feed: downloads, code: ExitOK, last: "\rDownloading go1.27.5.linux-amd64.tar.gz... 100% (0.0 MiB of 0.0 MiB)\r\n"},
		{
			name: "download that stops", feed: short, code: ExitError,
			// The percentage is 0, or 72 if the download took longer than the pace of the progress.
			last:  "% (0.0 MiB of 0.0 MiB)\r\n",
			after: "The downloaded file does not match the size or SHA-256 checksum published on go.dev: go1.27.5.linux-amd64.tar.gz is 27 bytes, want 37\r\n",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			master, slave := openPTY(t)
			inv := invocation{args: []string{"--yes"}, goos: "linux", feed: tc.feed}
			if code := run(t.Context(), inv.args, inv.system(t, io.Discard, slave)); code != tc.code {
				t.Fatalf("exit code = %d, want %d", code, tc.code)
			}
			if err := slave.Close(); err != nil {
				t.Fatal(err)
			}
			// The terminal ends its lines with \r\n; it reports the end of the output as an error.
			out, _ := io.ReadAll(master)
			if !strings.HasPrefix(string(out), "\rDownloading go1.27.5.linux-amd64.tar.gz... 0% (") || !strings.HasSuffix(string(out), tc.last+tc.after) {
				t.Errorf("stderr = %q, want the progress on one line that ends with %q, then %q", out, tc.last, tc.after)
			}
		})
	}
}
