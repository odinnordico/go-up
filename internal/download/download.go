// Package download fetches release artifacts into a per-run temporary directory and
// verifies them against the size and SHA-256 digest that go.dev publishes.
//
// A run is expected to look like this, which cleans up on success, on failure and on
// SIGINT or SIGTERM:
//
//	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
//	defer stop()
//	go func() { <-ctx.Done(); stop() }() // a second signal is not swallowed during cleanup
//	ws, err := download.NewWorkspace()
//	if err != nil { ... }
//	defer ws.Close()
//	path, err := (&download.Downloader{}).Download(ctx, ws.Dir(), artifact)
//
// A signal cancels ctx; Download then stops, removes its partial file and returns an
// error wrapping context.Canceled, and the deferred Close removes the directory. The
// handler is released after the first signal, so a second Ctrl-C ends the process
// instead of waiting for the cleanup.
//
// When a native installer that go-up stopped waiting for may still be reading the
// artifact (install.NativeResult.KeepArtifact), the caller calls ws.Keep before it
// returns: the deferred Close then leaves the directory in place, and Keep returns the
// path to tell the user.
//
// Errors carry no localized text. Callers map the sentinel errors to user-facing codes:
// ErrNetwork to "network", ErrChecksumMismatch to "checksum_mismatch", and a wrapped
// context error to "interrupted".
package download

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/odinnordico/go-up/internal/upstream"
)

const (
	// defaultStallTimeout is how long a transfer may go without receiving a byte.
	defaultStallTimeout = 30 * time.Second

	// maxArtifactBytes bounds the published size of an artifact. The largest official
	// file is a few hundred MiB, so a larger size in the metadata is a mistake.
	maxArtifactBytes = 1 << 30

	// maxRedirects bounds the requests of one download: the original one and the redirects
	// it is sent through, so at most maxRedirects-1 redirects are followed.
	maxRedirects = 10

	// progressInterval is the shortest time between two reports to Downloader.Progress.
	progressInterval = 100 * time.Millisecond

	sha256HexLen = 64
)

var (
	// ErrNetwork indicates that the artifact could not be transferred: the request
	// failed, the server answered with a status other than 200, or the transfer stalled
	// or broke off. The underlying cause is wrapped alongside it.
	ErrNetwork = errors.New("download failed")
	// ErrChecksumMismatch indicates that the bytes received differ from the published
	// size or SHA-256 digest. The partial file has been removed.
	ErrChecksumMismatch = errors.New("download does not match the published size or SHA-256 digest")
	// ErrInvalidArtifact indicates that the artifact cannot be downloaded and verified
	// safely, for example because its name, URL, size or digest is unusable. Nothing was
	// requested.
	ErrInvalidArtifact = errors.New("artifact cannot be downloaded and verified")

	// errStalled is the cause of a transfer that received no data for too long.
	errStalled = errors.New("transfer stalled")
)

// defaultHTTPClient has no overall timeout, because a whole-request limit would cut off
// a large download on a slow link; Downloader.StallTimeout bounds inactivity instead.
var defaultHTTPClient = &http.Client{Transport: &http.Transport{
	Proxy:                 http.ProxyFromEnvironment,
	TLSHandshakeTimeout:   10 * time.Second,
	ResponseHeaderTimeout: 30 * time.Second,
}}

// Downloader downloads artifacts. The zero value is ready to use.
type Downloader struct {
	// HTTPClient performs the requests. It defaults to a client that honors HTTP_PROXY,
	// HTTPS_PROXY and NO_PROXY, and sets TLS handshake and response header timeouts. Its
	// CheckRedirect is always replaced so that a redirect can never leave HTTPS. It is
	// meant to be replaced in tests only.
	HTTPClient *http.Client

	// StallTimeout is how long the transfer may wait for the network without receiving a
	// byte, from the moment the request starts, before it is aborted. It defaults to 30
	// seconds. Only waiting counts: the time spent writing to disk or in Progress does
	// not. While waiting for the response headers, the default client's
	// ResponseHeaderTimeout (30 seconds) also applies, so a longer StallTimeout does not
	// extend that wait.
	StallTimeout time.Duration

	// Progress, when not nil, is called with the bytes received so far and the published
	// size: once when the transfer starts, then at most every 100 milliseconds while bytes
	// are still to come, and once more, with both equal, after size and digest have been
	// verified. A download that fails verification therefore never reports completion. It
	// is called from the goroutine that runs Download; if it panics or ends the goroutine,
	// the partial file is still closed and removed. Leave it nil to be silent, as --json
	// requires.
	Progress func(downloaded, total int64)

	// createFile creates the destination, which must not exist. Tests replace it to make
	// the disk fail.
	createFile func(path string) (io.WriteCloser, error)
	// now is the clock that throttles Progress. Tests replace it.
	now func() time.Time
}

// Download fetches a into dir, which must exist, and returns the path of the file. The
// file is named after the artifact, created with mode 0600, and never replaces an
// existing file or follows a symbolic link at that name.
//
// The transfer is refused unless the server answers 200, announces no Content-Length
// other than the published size, and sends exactly that many bytes whose SHA-256 digest
// is the published one. On any failure the partial file is closed and removed, also when
// Progress panics, and the error says why: ErrInvalidArtifact before anything is
// requested, ErrNetwork for transport problems and stalls, ErrChecksumMismatch for a
// wrong size or digest, and an error wrapping the context's error when ctx ends first. A
// failure of the local disk wraps the operating system's error and none of these
// sentinels. If the partial file cannot be removed, that error is joined to the one that
// caused the cleanup.
func (d *Downloader) Download(ctx context.Context, dir string, a upstream.Artifact) (path string, err error) {
	if dir == "" {
		return "", fmt.Errorf("%w: no destination directory", ErrInvalidArtifact)
	}
	if err := validateArtifact(a); err != nil {
		return "", err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := d.stallTimeout()
	// The timer measures time spent waiting for the network, so it runs while a request
	// or a read is pending and stops while go-up writes to disk or reports progress.
	timer := time.AfterFunc(stall, func() { cancel(errStalled) })
	defer timer.Stop()

	req, err := newRequest(ctx, a.URL)
	if err != nil {
		return "", err
	}
	resp, err := d.httpClient().Do(req)
	timer.Stop()
	if err != nil {
		return "", failure(ctx, a.Filename, stall, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("%w: GET %s: %s", ErrNetwork, redacted(req.URL), resp.Status)
	}
	if resp.ContentLength >= 0 && resp.ContentLength != a.Size {
		return "", fmt.Errorf("%w: server announces a Content-Length of %d bytes, want %d", ErrChecksumMismatch, resp.ContentLength, a.Size)
	}

	dest := filepath.Join(dir, a.Filename)
	f, err := d.create(dest)
	if err != nil {
		return "", fmt.Errorf("download: create %s: %w", dest, err)
	}
	// Anything but a verified file is removed, whether stream returns an error, panics or
	// ends the goroutine: only reaching the end sets verified.
	var closed, verified bool
	defer func() {
		if verified {
			return
		}
		if !closed {
			_ = f.Close()
		}
		if rmErr := os.Remove(dest); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
			err = errors.Join(err, fmt.Errorf("download: remove %s: %w", dest, rmErr))
		}
	}()

	err = d.stream(ctx, a, resp.Body, f, timer, stall)
	closed = true
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = fmt.Errorf("download: close %s: %w", dest, closeErr)
	}
	if err != nil {
		return "", err
	}
	verified = true
	return dest, nil
}

// stream copies body to f while hashing it, reading at most one byte more than the
// published size so that a longer body is noticed without being downloaded. timer runs
// while go-up waits for data and is stopped while it writes and reports, so only the
// wait counts; a read that returns no data does not restart it. Once the body has been
// read it is left running, which is harmless: Download stops it on return. Progress is
// called as documented.
func (d *Downloader) stream(ctx context.Context, a upstream.Artifact, body io.Reader, f io.Writer, timer *time.Timer, stall time.Duration) error {
	sum := sha256.New()
	out := io.MultiWriter(f, sum)
	in := io.LimitReader(body, a.Size+1)

	var (
		total int64
		last  time.Time
	)
	if d.Progress != nil {
		last = d.clock()
		d.Progress(0, a.Size)
	}

	buf := make([]byte, 32<<10)
	timer.Reset(stall)
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			timer.Stop()
			if _, err := out.Write(buf[:n]); err != nil {
				return fmt.Errorf("download: write %s: %w", a.Filename, err)
			}
			total += int64(n)
			// Completion is reported after verification, never from here.
			if d.Progress != nil && total < a.Size {
				if now := d.clock(); now.Sub(last) >= progressInterval {
					d.Progress(total, a.Size)
					last = now
				}
			}
			timer.Reset(stall)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return failure(ctx, a.Filename, stall, readErr)
		}
	}

	switch got := hex.EncodeToString(sum.Sum(nil)); {
	case total > a.Size:
		return fmt.Errorf("%w: %s sent more than the expected %d bytes", ErrChecksumMismatch, a.Filename, a.Size)
	case total < a.Size:
		return fmt.Errorf("%w: %s is %d bytes, want %d", ErrChecksumMismatch, a.Filename, total, a.Size)
	case got != a.SHA256:
		return fmt.Errorf("%w: SHA-256 of %s is %s, want %s", ErrChecksumMismatch, a.Filename, got, a.SHA256)
	}
	if d.Progress != nil {
		d.Progress(a.Size, a.Size)
	}
	return nil
}

// failure explains an error of the transfer by how the context ended, if it did: a
// stall is a network problem, while a cancellation by the caller is not.
func failure(ctx context.Context, name string, stall time.Duration, err error) error {
	switch {
	case errors.Is(context.Cause(ctx), errStalled):
		return fmt.Errorf("%w: %w: no data received for %s", ErrNetwork, errStalled, stall)
	case ctx.Err() != nil:
		return fmt.Errorf("download %s: %w", name, ctx.Err())
	default:
		return fmt.Errorf("%w: %s: %w", ErrNetwork, name, withoutCredentials(err))
	}
}

// withoutCredentials removes the credentials from the URL that an error of http.Client
// repeats. After a redirect that URL is the target, which has not been validated like
// the first one.
func withoutCredentials(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return err
	}
	clean := *urlErr
	clean.URL = ""
	if u, parseErr := url.Parse(urlErr.URL); parseErr == nil {
		clean.URL = redacted(u)
	}
	return &clean
}

// validateArtifact checks the name, digest and size, which the downloader relies on
// although upstream.Artifact already guarantees them: the file is verified or it is not
// fetched at all.
func validateArtifact(a upstream.Artifact) error {
	if err := validateFilename(a.Filename); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidArtifact, err)
	}
	if !isSHA256Hex(a.SHA256) {
		return fmt.Errorf("%w: %q is not a lowercase hexadecimal SHA-256 digest", ErrInvalidArtifact, a.SHA256)
	}
	if a.Size <= 0 || a.Size > maxArtifactBytes {
		return fmt.Errorf("%w: size %d is outside 1 to %d bytes", ErrInvalidArtifact, a.Size, maxArtifactBytes)
	}
	return nil
}

// newRequest builds the GET request for rawURL, which must be an absolute https URL
// without credentials.
func newRequest(ctx context.Context, rawURL string) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		// A *url.Error repeats the whole URL, which may carry credentials.
		var urlErr *url.Error
		if errors.As(err, &urlErr) {
			err = urlErr.Err
		}
		return nil, fmt.Errorf("%w: malformed URL: %w", ErrInvalidArtifact, err)
	}
	switch {
	case req.URL.User != nil:
		return nil, fmt.Errorf("%w: the URL for %s must not carry credentials", ErrInvalidArtifact, req.URL.Host)
	case req.URL.Scheme != "https" || req.URL.Host == "":
		return nil, fmt.Errorf("%w: URL %q must be an absolute https URL", ErrInvalidArtifact, redacted(req.URL))
	}
	// Without an explicit value the transport asks for gzip and transparently
	// decompresses the answer, so the bytes checked would not be the published ones.
	req.Header.Set("Accept-Encoding", "identity")
	return req, nil
}

// redacted formats u without its credentials, for messages.
func redacted(u *url.URL) string {
	clone := *u
	clone.User = nil
	return clone.String()
}

// isSHA256Hex reports whether s is a SHA-256 digest in lowercase hexadecimal.
func isSHA256Hex(s string) bool {
	if len(s) != sha256HexLen {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func (d *Downloader) stallTimeout() time.Duration {
	if d.StallTimeout > 0 {
		return d.StallTimeout
	}
	return defaultStallTimeout
}

func (d *Downloader) clock() time.Time {
	if d.now != nil {
		return d.now()
	}
	return time.Now()
}

func (d *Downloader) create(path string) (io.WriteCloser, error) {
	if d.createFile != nil {
		return d.createFile(path)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// httpClient returns a copy of the configured client whose redirects stay on HTTPS.
func (d *Downloader) httpClient() *http.Client {
	hc := d.HTTPClient
	if hc == nil {
		hc = defaultHTTPClient
	}
	clone := *hc
	clone.CheckRedirect = httpsOnlyRedirect
	return &clone
}

func httpsOnlyRedirect(req *http.Request, via []*http.Request) error {
	switch {
	case req.URL.User != nil:
		return fmt.Errorf("refusing redirect to a URL with credentials (%s)", redacted(req.URL))
	case req.URL.Scheme != "https":
		return fmt.Errorf("refusing redirect to non-HTTPS URL %s", redacted(req.URL))
	case len(via) >= maxRedirects:
		return fmt.Errorf("stopped after %d requests: too many redirects", maxRedirects)
	}
	return nil
}
