package download

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/odinnordico/go-up/internal/upstream"
)

const testFile = "go1.27.5.linux-amd64.tar.gz"

// payload spans several reads of the copy buffer.
var payload = bytes.Repeat([]byte("0123456789abcdef"), 300*64)

var (
	errDisk = errors.New("no space left on device")
	errBoom = errors.New("boom")
)

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// artifactFor describes body as served at baseURL.
func artifactFor(baseURL string, body []byte) upstream.Artifact {
	return upstream.Artifact{
		File: upstream.File{
			Filename: testFile,
			SHA256:   sha256Hex(body),
			Size:     int64(len(body)),
			Kind:     upstream.KindArchive,
		},
		URL: baseURL + "/dl/" + testFile,
	}
}

// serve starts a TLS server and counts the requests that reach handler.
func serve(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	return serveProto(t, false, handler)
}

// serveProto is serve over HTTP/2 when http2 is set, as go.dev does.
func serveProto(t *testing.T, http2 bool, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		handler(w, r)
	}))
	srv.EnableHTTP2 = http2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, &hits
}

func gzipped(t *testing.T, b []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func downloaderFor(srv *httptest.Server) *Downloader {
	return &Downloader{HTTPClient: srv.Client(), StallTimeout: 5 * time.Second}
}

// withTimeout guards a test against a download that never ends.
func withTimeout(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// serveBody answers with body and an exact Content-Length.
func serveBody(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	}
}

// serveChunked answers with body without a Content-Length.
func serveChunked(body []byte) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(body[:len(body)/2])
		w.(http.Flusher).Flush()
		_, _ = w.Write(body[len(body)/2:])
	}
}

// serveThenWait sends the first n bytes of body, announces itself on started, and holds
// the connection open until the client goes away. contentLength is the length announced.
func serveThenWait(body []byte, n int, contentLength int, started chan<- struct{}) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if contentLength >= 0 {
			w.Header().Set("Content-Length", strconv.Itoa(contentLength))
		}
		_, _ = w.Write(body[:n])
		w.(http.Flusher).Flush()
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	}
}

// seenRequest is what the server saw of a request.
type seenRequest struct {
	method, path, encoding string
	protoMajor             int
}

func TestDownloadSuccess(t *testing.T) {
	t.Parallel()

	tiny := []byte("ok")
	tests := []struct {
		name    string
		body    []byte
		handler func(body []byte) http.HandlerFunc
		http2   bool
	}{
		{name: "with a content length", body: payload, handler: serveBody},
		{name: "chunked", body: payload, handler: serveChunked},
		{name: "tiny body", body: tiny, handler: serveBody},
		{name: "HTTP/2 with a content length", body: payload, handler: serveBody, http2: true},
		{name: "HTTP/2 chunked", body: payload, handler: serveChunked, http2: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var seen atomic.Pointer[seenRequest]
			srv, _ := serveProto(t, tc.http2, func(w http.ResponseWriter, r *http.Request) {
				seen.Store(&seenRequest{method: r.Method, path: r.URL.Path, encoding: r.Header.Get("Accept-Encoding"), protoMajor: r.ProtoMajor})
				tc.handler(tc.body)(w, r)
			})
			dir := t.TempDir()

			path, err := downloaderFor(srv).Download(withTimeout(t), dir, artifactFor(srv.URL, tc.body))
			if err != nil {
				t.Fatalf("Download failed: %v", err)
			}

			if want := filepath.Join(dir, testFile); path != want {
				t.Errorf("path = %q, want %q", path, want)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read download: %v", err)
			}
			if !bytes.Equal(got, tc.body) {
				t.Errorf("downloaded %d bytes that differ from the %d served", len(got), len(tc.body))
			}
			if left := leftovers(t, dir); len(left) != 1 {
				t.Errorf("directory holds %q, want only the download", left)
			}
			if runtime.GOOS != "windows" {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0o600 {
					t.Errorf("mode = %v, want 0600", info.Mode().Perm())
				}
			}
			req := seen.Load()
			if req == nil {
				t.Fatal("the server saw no request")
			}
			if req.method != http.MethodGet || req.path != "/dl/"+testFile {
				t.Errorf("request = %s %s, want GET /dl/%s", req.method, req.path, testFile)
			}
			if wantMajor := map[bool]int{false: 1, true: 2}[tc.http2]; req.protoMajor != wantMajor {
				t.Errorf("request used HTTP/%d, want HTTP/%d", req.protoMajor, wantMajor)
			}
			// Without this header the transport would add gzip and decompress the body,
			// so the verified bytes would not be the published ones.
			if req.encoding != "identity" {
				t.Errorf("Accept-Encoding = %q, want identity", req.encoding)
			}
		})
	}
}

func TestDownloadFollowsHTTPSRedirects(t *testing.T) {
	t.Parallel()

	for _, http2 := range []bool{false, true} {
		t.Run(map[bool]string{false: "HTTP/1.1", true: "HTTP/2"}[http2], func(t *testing.T) {
			t.Parallel()
			target, targetHits := serveProto(t, http2, serveBody(payload))
			origin, _ := serveProto(t, http2, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, target.URL+r.URL.Path, http.StatusFound)
			})

			dir := t.TempDir()
			path, err := downloaderFor(origin).Download(withTimeout(t), dir, artifactFor(origin.URL, payload))
			if err != nil {
				t.Fatalf("Download failed: %v", err)
			}
			if got, _ := os.ReadFile(path); !bytes.Equal(got, payload) {
				t.Error("the redirected download does not hold the served bytes")
			}
			if targetHits.Load() != 1 {
				t.Errorf("redirect target hits = %d, want 1", targetHits.Load())
			}
		})
	}
}

// TestDownloadFollowsRelativeRedirects checks that a Location without a scheme is
// resolved against the HTTPS URL it answers, so it stays on HTTPS.
func TestDownloadFollowsRelativeRedirects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// location is the Location header; %s stands for the address of the second server.
		location string
		// wantTargetHits is how many requests the second server must get.
		wantTargetHits int32
	}{
		{name: "path only", location: "/mirror/" + testFile},
		{name: "scheme-relative", location: "//%s/mirror/" + testFile, wantTargetHits: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			target, targetHits := serve(t, serveBody(payload))
			origin, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/mirror/") {
					serveBody(payload)(w, r)
					return
				}
				http.Redirect(w, r, strings.Replace(tc.location, "%s", target.Listener.Addr().String(), 1), http.StatusFound)
			})

			path, err := downloaderFor(origin).Download(withTimeout(t), t.TempDir(), artifactFor(origin.URL, payload))
			if err != nil {
				t.Fatalf("Download failed: %v", err)
			}
			if got, _ := os.ReadFile(path); !bytes.Equal(got, payload) {
				t.Error("the redirected download does not hold the served bytes")
			}
			if targetHits.Load() != tc.wantTargetHits {
				t.Errorf("second server hits = %d, want %d", targetHits.Load(), tc.wantTargetHits)
			}
		})
	}
}

// TestDownloadTrickleIsNotAStall checks that every received byte restarts the stall
// timer: the transfer lasts longer than the timeout but never idles for that long.
func TestDownloadTrickleIsNotAStall(t *testing.T) {
	t.Parallel()

	// The transfer lasts 1.2 s, longer than the 1 s timeout, while each wait is 100 ms.
	const chunk, chunks = 100, 12
	body := bytes.Repeat([]byte("x"), chunk*chunks)
	srv, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		for i := range chunks {
			_, _ = w.Write(body[i*chunk : (i+1)*chunk])
			w.(http.Flusher).Flush()
			time.Sleep(100 * time.Millisecond)
		}
	})
	d := downloaderFor(srv)
	d.StallTimeout = time.Second

	if _, err := d.Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, body)); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
}

// TestDownloadFailures covers every way a transfer can end without a verified file:
// none may leave a file behind.
func TestDownloadFailures(t *testing.T) {
	t.Parallel()

	oneTooMany := append(bytes.Clone(payload), 'x')
	sameSize := bytes.Repeat([]byte("z"), len(payload))
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write(payload)
		}
	}
	// flip changes one character of a digest, so that only that position differs.
	flip := func(i int) func(*upstream.Artifact) {
		return func(a *upstream.Artifact) {
			b := []byte(a.SHA256)
			if b[i] == '0' {
				b[i] = '1'
			} else {
				b[i] = '0'
			}
			a.SHA256 = string(b)
		}
	}
	forever := func(w http.ResponseWriter, r *http.Request) {
		for r.Context().Err() == nil {
			if _, err := w.Write(payload); err != nil {
				return
			}
		}
	}

	tests := []struct {
		name string
		// handler builds the server's behavior; started reports that the first bytes were sent.
		handler func(started chan<- struct{}) http.HandlerFunc
		change  func(a *upstream.Artifact) // alters the artifact after it is described
		http2   bool
		stall   time.Duration // overrides the stall timeout
		timeout time.Duration // deadline of the download context
		cancel  bool          // cancel the context once started fires
		// precanceled cancels the context before the download begins.
		precanceled bool
		is          []error
		isNot       []error
		text        string
	}{
		{
			name:    "SHA-256 differs",
			handler: func(chan<- struct{}) http.HandlerFunc { return serveBody(sameSize) },
			is:      []error{ErrChecksumMismatch}, text: "SHA-256",
		},
		{
			name:    "SHA-256 differs only in its first character",
			handler: func(chan<- struct{}) http.HandlerFunc { return serveBody(payload) },
			change:  flip(0),
			is:      []error{ErrChecksumMismatch}, text: "SHA-256",
		},
		{
			name:    "SHA-256 differs only in its last character",
			handler: func(chan<- struct{}) http.HandlerFunc { return serveBody(payload) },
			change:  flip(hex.EncodedLen(sha256.Size) - 1),
			is:      []error{ErrChecksumMismatch}, text: "SHA-256",
		},
		{
			name:    "one byte too many",
			handler: func(chan<- struct{}) http.HandlerFunc { return serveChunked(oneTooMany) },
			is:      []error{ErrChecksumMismatch}, text: "more than the expected",
		},
		{
			name:    "endless body",
			handler: func(chan<- struct{}) http.HandlerFunc { return forever },
			is:      []error{ErrChecksumMismatch}, text: "more than the expected",
		},
		{
			name:    "one byte short",
			handler: func(chan<- struct{}) http.HandlerFunc { return serveChunked(payload[:len(payload)-1]) },
			is:      []error{ErrChecksumMismatch}, text: "bytes, want",
		},
		{
			name:    "empty chunked body",
			handler: func(chan<- struct{}) http.HandlerFunc { return serveChunked(nil) },
			is:      []error{ErrChecksumMismatch}, text: "bytes, want",
		},
		{
			// Announced longer than published: refused before reading the body, which
			// here never arrives.
			name: "content length above the size",
			handler: func(s chan<- struct{}) http.HandlerFunc {
				return serveThenWait(payload, 0, len(payload)+1, s)
			},
			stall: 2 * time.Second,
			is:    []error{ErrChecksumMismatch}, isNot: []error{ErrNetwork}, text: "Content-Length",
		},
		{
			name: "content length below the size",
			handler: func(s chan<- struct{}) http.HandlerFunc {
				return serveThenWait(payload, 0, len(payload)-1, s)
			},
			stall: 2 * time.Second,
			is:    []error{ErrChecksumMismatch}, isNot: []error{ErrNetwork}, text: "Content-Length",
		},
		{
			// The server answers gzip although the request says identity: the bytes are
			// not the published ones, so the transfer fails closed.
			name: "gzip despite identity, with a content length",
			handler: func(chan<- struct{}) http.HandlerFunc {
				body := gzipped(t, payload)
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Encoding", "gzip")
					w.Header().Set("Content-Length", strconv.Itoa(len(body)))
					_, _ = w.Write(body)
				}
			},
			is: []error{ErrChecksumMismatch}, text: "Content-Length",
		},
		{
			name: "gzip despite identity, chunked",
			handler: func(chan<- struct{}) http.HandlerFunc {
				body := gzipped(t, payload)
				return func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Encoding", "gzip")
					serveChunked(body)(w, r)
				}
			},
			is: []error{ErrChecksumMismatch}, text: "bytes, want",
		},
		{name: "not found", handler: func(chan<- struct{}) http.HandlerFunc { return status(404) }, is: []error{ErrNetwork}, text: "404"},
		{name: "server error", handler: func(chan<- struct{}) http.HandlerFunc { return status(500) }, is: []error{ErrNetwork}, text: "500"},
		{name: "partial content", handler: func(chan<- struct{}) http.HandlerFunc { return status(206) }, is: []error{ErrNetwork}, text: "206"},
		{name: "no content", handler: func(chan<- struct{}) http.HandlerFunc { return status(204) }, is: []error{ErrNetwork}, text: "204"},
		{name: "not modified", handler: func(chan<- struct{}) http.HandlerFunc { return status(304) }, is: []error{ErrNetwork}, text: "304"},
		{
			name: "connection cut mid-body",
			handler: func(chan<- struct{}) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
					_, _ = w.Write(payload[:len(payload)/2])
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}
			},
			is: []error{ErrNetwork}, isNot: []error{errStalled, ErrChecksumMismatch},
		},
		{
			name: "connection cut mid-body over HTTP/2",
			handler: func(chan<- struct{}) http.HandlerFunc {
				return func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
					_, _ = w.Write(payload[:len(payload)/2])
					w.(http.Flusher).Flush()
					panic(http.ErrAbortHandler)
				}
			},
			http2: true,
			is:    []error{ErrNetwork}, isNot: []error{errStalled, ErrChecksumMismatch},
		},
		{
			name: "stalled before the headers",
			handler: func(chan<- struct{}) http.HandlerFunc {
				return func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }
			},
			stall: 150 * time.Millisecond,
			is:    []error{ErrNetwork, errStalled},
		},
		{
			name: "stalled after the headers, before any data",
			handler: func(s chan<- struct{}) http.HandlerFunc {
				return serveThenWait(payload, 0, len(payload), s)
			},
			stall: 150 * time.Millisecond,
			is:    []error{ErrNetwork, errStalled},
		},
		{
			name: "stalled mid-body",
			handler: func(s chan<- struct{}) http.HandlerFunc {
				return serveThenWait(payload, len(payload)/2, len(payload), s)
			},
			stall: 150 * time.Millisecond,
			is:    []error{ErrNetwork, errStalled},
		},
		{
			name: "canceled mid-body",
			handler: func(s chan<- struct{}) http.HandlerFunc {
				return serveThenWait(payload, len(payload)/2, len(payload), s)
			},
			cancel: true,
			is:     []error{context.Canceled}, isNot: []error{ErrNetwork, errStalled},
		},
		{
			name:        "canceled before the request",
			handler:     func(chan<- struct{}) http.HandlerFunc { return serveBody(payload) },
			precanceled: true,
			is:          []error{context.Canceled}, isNot: []error{ErrNetwork},
		},
		{
			name: "deadline mid-body",
			handler: func(s chan<- struct{}) http.HandlerFunc {
				return serveThenWait(payload, len(payload)/2, len(payload), s)
			},
			timeout: time.Second,
			is:      []error{context.DeadlineExceeded}, isNot: []error{ErrNetwork, errStalled},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			started := make(chan struct{}, 1)
			srv, _ := serveProto(t, tc.http2, tc.handler(started))
			d := downloaderFor(srv)
			if tc.stall > 0 {
				d.StallTimeout = tc.stall
			}
			dir := t.TempDir()

			ctx, cancel := context.WithCancel(withTimeout(t))
			defer cancel()
			if tc.timeout > 0 {
				var stop context.CancelFunc
				ctx, stop = context.WithTimeout(ctx, tc.timeout)
				defer stop()
			}
			if tc.precanceled {
				cancel()
			}
			if tc.cancel {
				go func() {
					select {
					case <-started:
						cancel()
					case <-ctx.Done():
					}
				}()
			}

			a := artifactFor(srv.URL, payload)
			if tc.change != nil {
				tc.change(&a)
			}
			path, err := d.Download(ctx, dir, a)
			if err == nil {
				t.Fatalf("Download succeeded with %q", path)
			}
			if path != "" {
				t.Errorf("path = %q on failure, want empty", path)
			}
			for _, want := range tc.is {
				if !errors.Is(err, want) {
					t.Errorf("error %q does not wrap %v", err, want)
				}
			}
			for _, not := range tc.isNot {
				if errors.Is(err, not) {
					t.Errorf("error %q wraps %v, which it must not", err, not)
				}
			}
			if tc.text != "" && !strings.Contains(err.Error(), tc.text) {
				t.Errorf("error %q does not mention %q", err, tc.text)
			}
			if left := leftovers(t, dir); len(left) != 0 {
				t.Errorf("failed download left %q behind", left)
			}
		})
	}
}

// roundTripFunc lets a test answer requests without a network.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// emptyReads is a body that never has data: every Read returns 0, nil until ctx ends.
type emptyReads struct{ ctx context.Context }

func (b emptyReads) Read([]byte) (int, error) {
	select {
	case <-b.ctx.Done():
		return 0, b.ctx.Err()
	default:
		return 0, nil
	}
}

func (emptyReads) Close() error { return nil }

// TestDownloadEmptyReadsAreAStall checks that reads which return no data do not keep
// the transfer alive.
func TestDownloadEmptyReadsAreAStall(t *testing.T) {
	t.Parallel()

	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			ContentLength: int64(len(payload)),
			Header:        http.Header{},
			Body:          emptyReads{r.Context()},
			Request:       r,
		}, nil
	})}
	d := &Downloader{HTTPClient: client, StallTimeout: 100 * time.Millisecond}
	dir := t.TempDir()

	_, err := d.Download(withTimeout(t), dir, artifactFor("https://go.dev", payload))
	if !errors.Is(err, errStalled) {
		t.Fatalf("error = %v, want a stall", err)
	}
	if left := leftovers(t, dir); len(left) != 0 {
		t.Errorf("directory holds %q", left)
	}
}

func TestDownloadRefusesPlainHTTPRedirects(t *testing.T) {
	t.Parallel()

	var plainHits atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		plainHits.Add(1)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(plain.Close)

	origin, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plain.URL+r.URL.Path, http.StatusFound)
	})

	tests := []struct {
		name   string
		client func() *http.Client
	}{
		{name: "default policy", client: origin.Client},
		{name: "client that follows anything", client: func() *http.Client {
			c := *origin.Client()
			c.CheckRedirect = func(*http.Request, []*http.Request) error { return nil }
			return &c
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			d := &Downloader{HTTPClient: tc.client(), StallTimeout: 5 * time.Second}
			dir := t.TempDir()

			_, err := d.Download(withTimeout(t), dir, artifactFor(origin.URL, payload))
			if !errors.Is(err, ErrNetwork) || !strings.Contains(err.Error(), "non-HTTPS") {
				t.Fatalf("error = %v, want a network error about a non-HTTPS redirect", err)
			}
			if plainHits.Load() != 0 {
				t.Errorf("plain HTTP server was contacted %d times", plainHits.Load())
			}
			if left := leftovers(t, dir); len(left) != 0 {
				t.Errorf("directory holds %q", left)
			}
		})
	}
}

func TestDownloadStopsAfterTooManyRedirects(t *testing.T) {
	t.Parallel()

	srv, hits := serve(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, r.URL.Path, http.StatusFound)
	})
	_, err := downloaderFor(srv).Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, payload))
	if !errors.Is(err, ErrNetwork) || !strings.Contains(err.Error(), "redirects") {
		t.Fatalf("error = %v, want a network error about redirects", err)
	}
	if hits.Load() != maxRedirects {
		t.Errorf("requests = %d, want %d", hits.Load(), maxRedirects)
	}
}

func TestDownloadRefusesInvalidArtifacts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		change func(a *upstream.Artifact)
	}{
		{name: "empty file name", change: func(a *upstream.Artifact) { a.Filename = "" }},
		{name: "path in file name", change: func(a *upstream.Artifact) { a.Filename = "../escape.tar.gz" }},
		{name: "reserved file name", change: func(a *upstream.Artifact) { a.Filename = "NUL.tar.gz" }},
		{name: "no digest", change: func(a *upstream.Artifact) { a.SHA256 = "" }},
		{name: "short digest", change: func(a *upstream.Artifact) { a.SHA256 = a.SHA256[:63] }},
		{name: "long digest", change: func(a *upstream.Artifact) { a.SHA256 += "0" }},
		{name: "upper-case digest", change: func(a *upstream.Artifact) { a.SHA256 = strings.ToUpper(a.SHA256) }},
		{name: "non-hex digest", change: func(a *upstream.Artifact) { a.SHA256 = strings.Repeat("g", 64) }},
		{name: "zero size", change: func(a *upstream.Artifact) { a.Size = 0 }},
		{name: "negative size", change: func(a *upstream.Artifact) { a.Size = -1 }},
		{name: "size above the cap", change: func(a *upstream.Artifact) { a.Size = maxArtifactBytes + 1 }},
		{name: "no URL", change: func(a *upstream.Artifact) { a.URL = "" }},
		{name: "unparsable URL", change: func(a *upstream.Artifact) { a.URL = "https://%zz" }},
		{name: "plain HTTP URL", change: func(a *upstream.Artifact) { a.URL = strings.Replace(a.URL, "https://", "http://", 1) }},
		{name: "other scheme", change: func(a *upstream.Artifact) { a.URL = "ftp://go.dev/dl/x.tar.gz" }},
		{name: "relative URL", change: func(a *upstream.Artifact) { a.URL = "/dl/x.tar.gz" }},
		{name: "URL without a host", change: func(a *upstream.Artifact) { a.URL = "https:///dl/x.tar.gz" }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, hits := serve(t, serveBody(payload))
			a := artifactFor(srv.URL, payload)
			tc.change(&a)
			dir := t.TempDir()

			path, err := downloaderFor(srv).Download(withTimeout(t), dir, a)
			if !errors.Is(err, ErrInvalidArtifact) {
				t.Fatalf("error = %v, want ErrInvalidArtifact", err)
			}
			if path != "" {
				t.Errorf("path = %q, want empty", path)
			}
			if hits.Load() != 0 {
				t.Errorf("server was contacted %d times for an artifact that cannot be verified", hits.Load())
			}
			if left := leftovers(t, dir); len(left) != 0 {
				t.Errorf("directory holds %q", left)
			}
		})
	}
}

// TestValidateArtifactBoundaries covers the values that sit right at the limits.
func TestValidateArtifactBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		size    int64
		wantErr bool
	}{
		{name: "one byte", size: 1},
		{name: "exactly the cap", size: maxArtifactBytes},
		{name: "above the cap", size: maxArtifactBytes + 1, wantErr: true},
		{name: "zero", size: 0, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := artifactFor("https://go.dev", payload)
			a.Size = tc.size
			if err := validateArtifact(a); (err != nil) != tc.wantErr {
				t.Errorf("validateArtifact(size %d) = %v, want error: %v", tc.size, err, tc.wantErr)
			}
		})
	}
}

// TestDownloadNeverTouchesAnExistingDestination checks that O_EXCL protects whatever is at
// the destination, including a symbolic link, which a plain create would write through.
func TestDownloadNeverTouchesAnExistingDestination(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// setup puts something at dest and returns the file that must stay as it is, or
		// "" when there must be none.
		setup func(t *testing.T, dir, dest string) (target string)
	}{
		{name: "regular file", setup: func(t *testing.T, _, dest string) string {
			t.Helper()
			if err := os.WriteFile(dest, []byte("mine"), 0o600); err != nil {
				t.Fatal(err)
			}
			return dest
		}},
		{name: "symbolic link to a file", setup: func(t *testing.T, dir, dest string) string {
			t.Helper()
			target := filepath.Join(dir, "target")
			if err := os.WriteFile(target, []byte("mine"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, dest); err != nil {
				t.Skipf("cannot create symbolic links here: %v", err)
			}
			return target
		}},
		{name: "dangling symbolic link", setup: func(t *testing.T, dir, dest string) string {
			t.Helper()
			if err := os.Symlink(filepath.Join(dir, "target"), dest); err != nil {
				t.Skipf("cannot create symbolic links here: %v", err)
			}
			return ""
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := serve(t, serveBody(payload))
			dir := t.TempDir()
			dest := filepath.Join(dir, testFile)
			keep := tc.setup(t, dir, dest)
			before := leftovers(t, dir)

			_, err := downloaderFor(srv).Download(withTimeout(t), dir, artifactFor(srv.URL, payload))
			if !errors.Is(err, fs.ErrExist) {
				t.Fatalf("error = %v, want one wrapping fs.ErrExist", err)
			}
			if keep != "" {
				if got, err := os.ReadFile(keep); err != nil || string(got) != "mine" {
					t.Errorf("%s = %q, %v; want it untouched", keep, got, err)
				}
			} else if _, err := os.Stat(filepath.Join(dir, "target")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the link target was created: %v", err)
			}
			if after := leftovers(t, dir); !reflect.DeepEqual(after, before) {
				t.Errorf("directory holds %q, want %q as before", after, before)
			}
		})
	}
}

func TestDownloadMissingDirectory(t *testing.T) {
	t.Parallel()

	srv, _ := serve(t, serveBody(payload))
	_, err := downloaderFor(srv).Download(withTimeout(t), filepath.Join(t.TempDir(), "missing"), artifactFor(srv.URL, payload))
	if err == nil {
		t.Fatal("Download succeeded in a directory that does not exist")
	}
	if errors.Is(err, ErrNetwork) {
		t.Errorf("error %v is a network error, but the failure is local", err)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error %v does not wrap fs.ErrNotExist", err)
	}
}

func TestDownloadRefusesAnEmptyDirectory(t *testing.T) {
	// An empty directory would mean the working directory. Download must refuse before
	// touching it, so the test works from a scratch directory in case it does not.
	cwd := t.TempDir()
	t.Chdir(cwd)
	srv, hits := serve(t, serveBody(payload))

	path, err := downloaderFor(srv).Download(withTimeout(t), "", artifactFor(srv.URL, payload))
	if !errors.Is(err, ErrInvalidArtifact) {
		t.Fatalf("error = %v, want ErrInvalidArtifact", err)
	}
	if path != "" || hits.Load() != 0 {
		t.Errorf("path = %q, requests = %d; want nothing downloaded", path, hits.Load())
	}
	if left := leftovers(t, cwd); len(left) != 0 {
		t.Errorf("working directory holds %q", left)
	}
}

// TestDownloadRefusesCredentialsInURLs checks that a URL carrying a user name or a
// password is refused, initially and on redirects, and that no error repeats them.
func TestDownloadRefusesCredentialsInURLs(t *testing.T) {
	t.Parallel()

	const secret = "s3cr3t-pw"
	t.Run("initial URL", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name string
			url  string
			text string
		}{
			{name: "user and password", url: "https://alice:" + secret + "@127.0.0.1/dl/x.tar.gz", text: "credentials"},
			{name: "user only", url: "https://alice@127.0.0.1/dl/x.tar.gz", text: "credentials"},
			{name: "empty user", url: "https://:" + secret + "@127.0.0.1/dl/x.tar.gz", text: "credentials"},
			{name: "malformed URL", url: "https://alice:" + secret + "@%zz/dl/x.tar.gz", text: "malformed"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				srv, hits := serve(t, serveBody(payload))
				a := artifactFor(srv.URL, payload)
				a.URL = tc.url

				_, err := downloaderFor(srv).Download(withTimeout(t), t.TempDir(), a)
				if !errors.Is(err, ErrInvalidArtifact) {
					t.Fatalf("error = %v, want ErrInvalidArtifact", err)
				}
				for _, leak := range []string{secret, "alice"} {
					if strings.Contains(err.Error(), leak) {
						t.Errorf("error %q repeats %q", err, leak)
					}
				}
				if !strings.Contains(err.Error(), tc.text) {
					t.Errorf("error %q does not mention %q", err, tc.text)
				}
				if hits.Load() != 0 {
					t.Errorf("server was contacted %d times", hits.Load())
				}
			})
		}
	})

	t.Run("redirect", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name   string
			scheme string
		}{
			{name: "to an HTTPS URL", scheme: "https"},
			{name: "to an HTTP URL", scheme: "http"},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				target, targetHits := serve(t, serveBody(payload))
				origin, _ := serve(t, func(w http.ResponseWriter, r *http.Request) {
					location := tc.scheme + "://alice:" + secret + "@" + target.Listener.Addr().String() + r.URL.Path
					http.Redirect(w, r, location, http.StatusFound)
				})

				_, err := downloaderFor(origin).Download(withTimeout(t), t.TempDir(), artifactFor(origin.URL, payload))
				if !errors.Is(err, ErrNetwork) {
					t.Fatalf("error = %v, want ErrNetwork", err)
				}
				for _, leak := range []string{secret, "alice"} {
					if strings.Contains(err.Error(), leak) {
						t.Errorf("error %q repeats %q", err, leak)
					}
				}
				if targetHits.Load() != 0 {
					t.Errorf("the redirect target was contacted %d times", targetHits.Load())
				}
			})
		}
	})
}

// TestDownloadWrapsTheCauseOfTransferErrors checks that the underlying error stays
// reachable with errors.Is whatever the protocol is, using a transport of our own.
func TestDownloadWrapsTheCauseOfTransferErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		trip  func(*http.Request) (*http.Response, error)
		stall time.Duration
	}{
		{name: "the request fails", trip: func(*http.Request) (*http.Response, error) { return nil, errBoom }},
		{name: "the body breaks off", trip: func(r *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK, ContentLength: int64(len(payload)),
				Header: http.Header{}, Body: &brokenBody{}, Request: r,
			}, nil
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Downloader{HTTPClient: &http.Client{Transport: roundTripFunc(tc.trip)}, StallTimeout: 5 * time.Second}
			dir := t.TempDir()

			_, err := d.Download(withTimeout(t), dir, artifactFor("https://go.dev", payload))
			if !errors.Is(err, ErrNetwork) || !errors.Is(err, errBoom) {
				t.Errorf("error = %v, want one wrapping ErrNetwork and the cause", err)
			}
			if left := leftovers(t, dir); len(left) != 0 {
				t.Errorf("directory holds %q", left)
			}
		})
	}
}

func TestWithoutCredentials(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		err      error
		wantURL  string // for a *url.Error
		wantSame bool   // the error is returned as it is
	}{
		{name: "not a URL error", err: errBoom, wantSame: true},
		{name: "plain URL", err: &url.Error{Op: "Get", URL: "https://go.dev/dl/x", Err: errBoom}, wantURL: "https://go.dev/dl/x"},
		{name: "user and password", err: &url.Error{Op: "Get", URL: "https://a:b@go.dev/dl/x", Err: errBoom}, wantURL: "https://go.dev/dl/x"},
		{name: "user only", err: &url.Error{Op: "Get", URL: "https://a@go.dev/dl/x", Err: errBoom}, wantURL: "https://go.dev/dl/x"},
		{name: "wrapped", err: fmt.Errorf("context: %w", &url.Error{Op: "Get", URL: "https://a:b@go.dev/", Err: errBoom}), wantURL: "https://go.dev/"},
		{name: "unparsable URL is dropped", err: &url.Error{Op: "Get", URL: "https://a:b@%zz/", Err: errBoom}, wantURL: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := withoutCredentials(tc.err)
			if tc.wantSame {
				if got != tc.err {
					t.Errorf("withoutCredentials(%v) = %v, want it unchanged", tc.err, got)
				}
				return
			}
			var urlErr *url.Error
			if !errors.As(got, &urlErr) {
				t.Fatalf("withoutCredentials(%v) = %T, want a *url.Error", tc.err, got)
			}
			if urlErr.URL != tc.wantURL || urlErr.Op != "Get" || !errors.Is(got, errBoom) {
				t.Errorf("got URL %q, op %q, cause kept: %v; want URL %q, op Get, cause kept", urlErr.URL, urlErr.Op, errors.Is(got, errBoom), tc.wantURL)
			}
		})
	}
}

// brokenBody returns a few bytes and then fails.
type brokenBody struct{ sent bool }

func (b *brokenBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return copy(p, "partial"), nil
	}
	return 0, errBoom
}

func (*brokenBody) Close() error { return nil }

// brokenFile is a real file whose writes or close fail on demand, like a full disk.
type brokenFile struct {
	*os.File
	failWrite, failClose bool
	closes               int
}

func (f *brokenFile) Write(p []byte) (int, error) {
	if f.failWrite {
		return 0, errDisk
	}
	return f.File.Write(p)
}

func (f *brokenFile) Close() error {
	f.closes++
	err := f.File.Close()
	if f.failClose {
		return errDisk
	}
	return err
}

func TestDownloadLocalFileFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		file func(f *os.File) *brokenFile
		text string
	}{
		{name: "write fails", file: func(f *os.File) *brokenFile { return &brokenFile{File: f, failWrite: true} }, text: "write"},
		{name: "close fails", file: func(f *os.File) *brokenFile { return &brokenFile{File: f, failClose: true} }, text: "close"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := serve(t, serveBody(payload))
			d := downloaderFor(srv)
			var created *brokenFile
			d.createFile = func(path string) (io.WriteCloser, error) {
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return nil, err
				}
				created = tc.file(f)
				return created, nil
			}
			dir := t.TempDir()

			_, err := d.Download(withTimeout(t), dir, artifactFor(srv.URL, payload))
			if !errors.Is(err, errDisk) {
				t.Fatalf("error = %v, want the disk error", err)
			}
			if created.closes != 1 {
				t.Errorf("file closed %d times, want once", created.closes)
			}
			if errors.Is(err, ErrNetwork) || errors.Is(err, ErrChecksumMismatch) {
				t.Errorf("error %v is classified as a transfer problem, but the failure is local", err)
			}
			if !strings.Contains(err.Error(), tc.text) {
				t.Errorf("error %q does not mention %q", err, tc.text)
			}
			if left := leftovers(t, dir); len(left) != 0 {
				t.Errorf("failed download left %q behind", left)
			}
		})
	}
}

// trackedFile is a real destination file that counts how many times it was closed.
type trackedFile struct {
	*os.File
	closes atomic.Int32
}

func (f *trackedFile) Close() error {
	f.closes.Add(1)
	return f.File.Close()
}

// fileTracker creates real destination files and remembers the last one.
type fileTracker struct{ file atomic.Pointer[trackedFile] }

func (tr *fileTracker) create(path string) (io.WriteCloser, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	tf := &trackedFile{File: f}
	tr.file.Store(tf)
	return tf, nil
}

// TestDownloadCleansUpWhenTheProgressHookDoesNotReturn checks that the file is closed
// and removed when the hook panics or ends the goroutine, wherever in the transfer that
// happens, and that the panic is not swallowed.
func TestDownloadCleansUpWhenTheProgressHookDoesNotReturn(t *testing.T) {
	t.Parallel()

	const hookPanic = "the hook exploded"
	whens := []struct {
		name string
		// at reports whether the hook must not return for this report.
		at func(downloaded, total int64) bool
	}{
		{name: "at the start", at: func(done, _ int64) bool { return done == 0 }},
		{name: "mid-transfer", at: func(done, total int64) bool { return done > 0 && done < total }},
		{name: "at the end", at: func(done, total int64) bool { return done == total }},
	}
	exits := []string{"panic", "Goexit"}

	for _, when := range whens {
		for _, exit := range exits {
			t.Run(when.name+"/"+exit, func(t *testing.T) {
				t.Parallel()
				srv, _ := serve(t, serveBody(payload))
				var tracker fileTracker
				d := downloaderFor(srv)
				d.createFile = tracker.create
				d.now = (&stepClock{step: progressInterval}).now // report every chunk
				d.Progress = func(done, total int64) {
					if !when.at(done, total) {
						return
					}
					if exit == "panic" {
						panic(hookPanic)
					}
					runtime.Goexit()
				}
				dir := t.TempDir()
				download := func() { _, _ = d.Download(withTimeout(t), dir, artifactFor(srv.URL, payload)) }

				switch exit {
				case "panic":
					var recovered any
					func() {
						defer func() { recovered = recover() }()
						download()
					}()
					if recovered != hookPanic {
						t.Errorf("recovered %v, want the hook's panic to propagate", recovered)
					}
				case "Goexit":
					var returned atomic.Bool
					done := make(chan struct{})
					go func() {
						defer close(done)
						download()
						returned.Store(true)
					}()
					select {
					case <-done:
					case <-time.After(15 * time.Second):
						t.Fatal("the download did not end")
					}
					if returned.Load() {
						t.Error("Download returned although the hook ended the goroutine")
					}
				}

				if left := leftovers(t, dir); len(left) != 0 {
					t.Errorf("file left behind: %q", left)
				}
				file := tracker.file.Load()
				if file == nil {
					t.Fatal("no file was created")
				}
				if closes := file.closes.Load(); closes != 1 {
					t.Errorf("file closed %d times, want once", closes)
				}
			})
		}
	}
}

// failingWriter is a destination that rejects every write.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errDisk }
func (failingWriter) Close() error              { return nil }

// vanishingFile deletes itself when written to, then fails.
type vanishingFile struct {
	*os.File
	path string
}

func (f *vanishingFile) Write([]byte) (int, error) {
	_ = f.Close()
	_ = os.Remove(f.path)
	return 0, errDisk
}

// TestDownloadReportsAFailedRemoval checks that an error removing the partial file is
// added to the error that caused the cleanup, except when the file is already gone.
func TestDownloadReportsAFailedRemoval(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		create func(path string) (io.WriteCloser, error)
		want   bool // the removal error is part of the result
	}{
		{
			// A directory that is not empty cannot be removed with os.Remove.
			name: "the leftover cannot be removed",
			create: func(path string) (io.WriteCloser, error) {
				if err := os.Mkdir(path, 0o700); err != nil {
					return nil, err
				}
				if err := os.WriteFile(filepath.Join(path, "keep"), nil, 0o600); err != nil {
					return nil, err
				}
				return failingWriter{}, nil
			},
			want: true,
		},
		{
			name: "the leftover is already gone",
			create: func(path string) (io.WriteCloser, error) {
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return nil, err
				}
				return &vanishingFile{File: f, path: path}, nil
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := serve(t, serveBody(payload))
			d := downloaderFor(srv)
			d.createFile = tc.create

			path, err := d.Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, payload))
			if !errors.Is(err, errDisk) {
				t.Fatalf("error = %v, want the write error to be kept", err)
			}
			if path != "" {
				t.Errorf("path = %q on failure, want empty", path)
			}
			if got := strings.Contains(err.Error(), "download: remove"); got != tc.want {
				t.Errorf("error %q mentions the removal: %v, want %v", err, got, tc.want)
			}
			if errors.Is(err, fs.ErrNotExist) {
				t.Errorf("error %q wraps fs.ErrNotExist, which is not a failure of the cleanup", err)
			}
		})
	}
}

// slowFile takes longer to write than the stall timeout.
type slowFile struct {
	*os.File
	delay time.Duration
}

func (f *slowFile) Write(p []byte) (int, error) {
	time.Sleep(f.delay)
	return f.File.Write(p)
}

// TestDownloadStallTimerIgnoresLocalWork checks that the stall timeout measures the wait
// for the network only: writing to a slow disk or running a slow progress hook, both
// longer than the timeout, do not make a healthy transfer look stalled.
func TestDownloadStallTimerIgnoresLocalWork(t *testing.T) {
	t.Parallel()

	const stall, slow = time.Second, 1500 * time.Millisecond
	tests := []struct {
		name    string
		body    []byte
		prepare func(d *Downloader)
	}{
		{name: "slow disk", body: []byte("ok"), prepare: func(d *Downloader) {
			d.createFile = func(path string) (io.WriteCloser, error) {
				f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
				if err != nil {
					return nil, err
				}
				return &slowFile{File: f, delay: slow}, nil
			}
		}},
		{name: "slow hook at the start", body: payload, prepare: func(d *Downloader) {
			d.Progress = func(done, _ int64) {
				if done == 0 {
					time.Sleep(slow)
				}
			}
		}},
		{name: "slow hook mid-transfer", body: payload, prepare: func(d *Downloader) {
			slept := false
			d.now = (&stepClock{step: progressInterval}).now // report every chunk
			d.Progress = func(done, total int64) {
				if done > 0 && done < total && !slept {
					slept = true
					time.Sleep(slow)
				}
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)))
				const parts = 8
				for i := range parts {
					_, _ = w.Write(tc.body[i*len(tc.body)/parts : (i+1)*len(tc.body)/parts])
					w.(http.Flusher).Flush()
				}
			})
			d := downloaderFor(srv)
			d.StallTimeout = stall
			tc.prepare(d)

			if _, err := d.Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, tc.body)); err != nil {
				t.Fatalf("Download failed: %v", err)
			}
		})
	}
}

// progressCall is one invocation of the progress hook, with the time the clock showed.
type progressCall struct {
	downloaded, total int64
	at                time.Time
}

// stepClock is a clock that moves forward by step every time it is read.
type stepClock struct {
	cur   time.Time
	step  time.Duration
	reads int
}

func (c *stepClock) now() time.Time {
	c.reads++
	c.cur = c.cur.Add(c.step)
	return c.cur
}

func TestDownloadProgress(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// step is how far the clock moves on every read, which happens once per chunk.
		step time.Duration
		// wantMore requires intermediate calls besides the first and the last.
		wantMore bool
	}{
		{name: "frozen clock reports only the start and the end"},
		{name: "a clock that advances by the interval reports every chunk", step: progressInterval, wantMore: true},
		{name: "a clock that advances by more than the interval reports every chunk", step: 3 * progressInterval, wantMore: true},
		{name: "a clock that advances by less than the interval reports nothing in between", step: time.Nanosecond},
		{name: "a clock at 60% of the interval reports every other chunk", step: 3 * progressInterval / 5, wantMore: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := serve(t, func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
				const parts = 8
				for i := range parts {
					_, _ = w.Write(payload[i*len(payload)/parts : (i+1)*len(payload)/parts])
					w.(http.Flusher).Flush()
				}
			})
			var calls []progressCall
			clock := &stepClock{cur: time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC), step: tc.step}
			d := downloaderFor(srv)
			d.now = clock.now
			d.Progress = func(downloaded, total int64) {
				calls = append(calls, progressCall{downloaded, total, clock.cur})
			}

			if _, err := d.Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, payload)); err != nil {
				t.Fatalf("Download failed: %v", err)
			}

			size := int64(len(payload))
			if len(calls) < 2 {
				t.Fatalf("progress calls = %v, want at least the start and the end", calls)
			}
			if first := calls[0]; first.downloaded != 0 || first.total != size {
				t.Errorf("first call = %v, want {0 %d}", first, size)
			}
			if last := calls[len(calls)-1]; last.downloaded != size || last.total != size {
				t.Errorf("last call = %v, want {%d %d}", last, size, size)
			}
			for i := 1; i < len(calls); i++ {
				if calls[i].downloaded <= calls[i-1].downloaded {
					t.Errorf("call %d (%v) does not advance past %v", i, calls[i], calls[i-1])
				}
				if calls[i].total != size {
					t.Errorf("call %d total = %d, want %d", i, calls[i].total, size)
				}
				// Every report between the first and the last comes at least one interval
				// after the previous one; the last is sent once the download is verified.
				if i < len(calls)-1 && calls[i].at.Sub(calls[i-1].at) < progressInterval {
					t.Errorf("call %d came %v after the previous one, want at least %v", i, calls[i].at.Sub(calls[i-1].at), progressInterval)
				}
			}
			// The clock is read at the start and for every chunk that leaves bytes to
			// come. When it moves by at least the interval, each of those reads is
			// reported, and the completion is reported once more after verification.
			if tc.step >= progressInterval && len(calls) != clock.reads+1 {
				t.Errorf("calls = %d, clock reads = %d; want one report per read and the completion", len(calls), clock.reads)
			}
			if more := len(calls) > 2; more != tc.wantMore {
				t.Errorf("calls = %d (intermediate reports: %v), want intermediate reports: %v", len(calls), more, tc.wantMore)
			}
		})
	}
}

func TestDownloadProgressUsesTheRealClockByDefault(t *testing.T) {
	t.Parallel()

	srv, _ := serve(t, serveBody(payload))
	var calls []progressCall
	d := downloaderFor(srv)
	d.Progress = func(downloaded, total int64) { calls = append(calls, progressCall{downloaded, total, time.Time{}}) }

	if _, err := d.Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, payload)); err != nil {
		t.Fatalf("Download failed: %v", err)
	}
	size := int64(len(payload))
	if len(calls) < 2 || calls[0].downloaded != 0 || calls[len(calls)-1].downloaded != size {
		t.Errorf("progress calls = %v, want them to start at 0 and end at %d", calls, size)
	}
}

// TestDownloadProgressNeverReportsCompletionOfAFailure checks that the completion is
// reported only once size and digest have been verified: a body that is complete but
// wrong must not look finished, even when every chunk is reported.
func TestDownloadProgressNeverReportsCompletionOfAFailure(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		handler http.HandlerFunc
	}{
		{name: "one byte short", handler: serveChunked(payload[:len(payload)-1])},
		{name: "one byte too many", handler: serveChunked(append(bytes.Clone(payload), 'x'))},
		{name: "full size with another digest", handler: serveBody(bytes.Repeat([]byte("z"), len(payload)))},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, _ := serve(t, tc.handler)
			var calls []progressCall
			d := downloaderFor(srv)
			d.now = (&stepClock{step: progressInterval}).now // report every chunk
			d.Progress = func(downloaded, total int64) { calls = append(calls, progressCall{downloaded, total, time.Time{}}) }

			if _, err := d.Download(withTimeout(t), t.TempDir(), artifactFor(srv.URL, payload)); err == nil {
				t.Fatal("Download succeeded")
			}
			if len(calls) == 0 {
				t.Fatal("the transfer was not reported at all")
			}
			for _, c := range calls {
				if c.downloaded >= c.total {
					t.Errorf("reported completion %+v of a download that fails verification", c)
				}
			}
		})
	}
}

func TestDownloaderDefaults(t *testing.T) {
	t.Parallel()

	t.Run("stall timeout", func(t *testing.T) {
		t.Parallel()
		tests := []struct {
			name string
			set  time.Duration
			want time.Duration
		}{
			{name: "unset", want: defaultStallTimeout},
			{name: "negative", set: -time.Second, want: defaultStallTimeout},
			{name: "custom", set: time.Minute, want: time.Minute},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := (&Downloader{StallTimeout: tc.set}).stallTimeout(); got != tc.want {
					t.Errorf("stallTimeout = %v, want %v", got, tc.want)
				}
			})
		}
		t.Run("default value", func(t *testing.T) {
			t.Parallel()
			if defaultStallTimeout != 30*time.Second {
				t.Errorf("defaultStallTimeout = %v, want 30s", defaultStallTimeout)
			}
		})
	})

	t.Run("limits", func(t *testing.T) {
		t.Parallel()
		if maxArtifactBytes != 1<<30 || maxRedirects != 10 || progressInterval != 100*time.Millisecond {
			t.Errorf("maxArtifactBytes = %d, maxRedirects = %d, progressInterval = %v; want 1 GiB, 10 and 100ms",
				int64(maxArtifactBytes), maxRedirects, progressInterval)
		}
	})

	t.Run("http client", func(t *testing.T) {
		t.Parallel()
		hc := (&Downloader{}).httpClient()
		tr, ok := hc.Transport.(*http.Transport)
		if !ok {
			t.Fatalf("default transport is %T, want *http.Transport", hc.Transport)
		}
		if reflect.ValueOf(tr.Proxy).Pointer() != reflect.ValueOf(http.ProxyFromEnvironment).Pointer() {
			t.Error("the default transport does not honor HTTP_PROXY and HTTPS_PROXY")
		}
		if tr.TLSHandshakeTimeout <= 0 || tr.ResponseHeaderTimeout <= 0 {
			t.Errorf("handshake timeout = %v, header timeout = %v; both must be set", tr.TLSHandshakeTimeout, tr.ResponseHeaderTimeout)
		}
		if hc.Timeout != 0 {
			t.Errorf("client timeout = %v; a whole-request timeout would cut off large downloads", hc.Timeout)
		}
	})

	t.Run("injected client is not modified", func(t *testing.T) {
		t.Parallel()
		injected := &http.Client{}
		d := &Downloader{HTTPClient: injected}
		if hc := d.httpClient(); hc == injected || hc.CheckRedirect == nil {
			t.Error("httpClient must return a copy with its own redirect policy")
		}
		if injected.CheckRedirect != nil {
			t.Error("the injected client was modified")
		}
	})
}
