package upstream

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// feedServer serves the trimmed fixtures from testdata over TLS and counts requests
// per feed variant.
type feedServer struct {
	*httptest.Server
	stable atomic.Int32
	all    atomic.Int32
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read fixture %s: %v", name, err)
	}
	return data
}

func newFeedServer(t *testing.T) *feedServer {
	t.Helper()
	stableBody := readFixture(t, "feed_stable.json")
	allBody := readFixture(t, "feed_all.json")

	fs := &feedServer{}
	fs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/dl/" || query.Get("mode") != "json" {
			http.NotFound(w, r)
			return
		}
		if query.Get("include") == "all" {
			fs.all.Add(1)
			_, _ = w.Write(allBody)
			return
		}
		fs.stable.Add(1)
		_, _ = w.Write(stableBody)
	}))
	t.Cleanup(fs.Close)
	return fs
}

func (fs *feedServer) client() *Client {
	return &Client{BaseURL: fs.URL, HTTPClient: fs.Client()}
}

// newClient starts a TLS server with handler and returns a Client that talks to it.
func newClient(t *testing.T, handler http.HandlerFunc) *Client {
	t.Helper()
	srv := httptest.NewTLSServer(handler)
	t.Cleanup(srv.Close)
	return &Client{BaseURL: srv.URL, HTTPClient: srv.Client()}
}

func staticHandler(status int, body string) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}
}

func TestLatestFromFixture(t *testing.T) {
	t.Parallel()

	fs := newFeedServer(t)
	rel, err := fs.client().Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest failed: %v", err)
	}
	if rel.Version != "go1.27.5" || !rel.Stable {
		t.Fatalf("Latest = {%s stable=%v}, want go1.27.5 stable", rel.Version, rel.Stable)
	}
	if len(rel.Files) == 0 {
		t.Fatal("Latest returned a release without files")
	}
	if got := fs.stable.Load(); got != 1 {
		t.Fatalf("default feed requests = %d, want 1", got)
	}
	if got := fs.all.Load(); got != 0 {
		t.Fatalf("include=all requests = %d, want 0", got)
	}
}

func TestLatestSelection(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		want    string
		wantErr error
	}{
		{
			name: "highest stable release wins regardless of order",
			body: `[{"version":"go1.26.12","stable":true,"files":[]},{"version":"go1.27.5","stable":true,"files":[]}]`,
			want: "go1.27.5",
		},
		{
			name: "unstable releases are ignored",
			body: `[{"version":"go1.28rc1","stable":false,"files":[]},{"version":"go1.27.5","stable":true,"files":[]}]`,
			want: "go1.27.5",
		},
		{
			name: "unrecognized versions are skipped",
			body: `[{"version":"devel","stable":true,"files":[]},{"version":"go1.27.5","stable":true,"files":[]}]`,
			want: "go1.27.5",
		},
		{
			name: "unknown members are ignored",
			body: `[{"version":"go1.27.5","stable":true,"files":[],"extra":{"a":1}}]`,
			want: "go1.27.5",
		},
		{
			name:    "no stable release",
			body:    `[{"version":"go1.28rc1","stable":false,"files":[]}]`,
			wantErr: ErrVersionNotFound,
		},
		{name: "empty feed", body: `[]`, wantErr: ErrVersionNotFound},
		{name: "null feed", body: `null`, wantErr: ErrVersionNotFound},
		{
			name:    "member names are case sensitive",
			body:    `[{"Version":"go1.27.5","Stable":true,"Files":[]}]`,
			wantErr: ErrVersionNotFound,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, staticHandler(http.StatusOK, tc.body))
			rel, err := client.Latest(context.Background())
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Latest = (%+v, %v), want error wrapping %v", rel, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Latest failed: %v", err)
			}
			if rel.Version != tc.want {
				t.Fatalf("Latest version = %q, want %q", rel.Version, tc.want)
			}
		})
	}
}

func TestFeedErrors(t *testing.T) {
	t.Parallel()

	plainHits := atomic.Int32{}
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		plainHits.Add(1)
	}))
	t.Cleanup(plain.Close)

	const validFeed = `[{"version":"go1.27.5","stable":true,"files":[]}]`

	tests := []struct {
		name    string
		handler http.HandlerFunc
		// wantNoPlainHits requires that the plain HTTP server received no request.
		wantNoPlainHits bool
	}{
		// The error statuses carry a valid feed: the status alone must fail the request.
		{name: "server error", handler: staticHandler(http.StatusInternalServerError, validFeed)},
		{name: "not found", handler: staticHandler(http.StatusNotFound, validFeed)},
		{name: "no content", handler: staticHandler(http.StatusNoContent, "")},
		{name: "not JSON", handler: staticHandler(http.StatusOK, "<html>maintenance</html>")},
		{name: "truncated JSON", handler: staticHandler(http.StatusOK, `[{"version":`)},
		{name: "wrong top-level type", handler: staticHandler(http.StatusOK, `{"version":"go1.27.5"}`)},
		{name: "wrong member type", handler: staticHandler(http.StatusOK, `[{"version":"go1.27.5","stable":"yes"}]`)},
		{
			name:    "duplicate keys",
			handler: staticHandler(http.StatusOK, `[{"version":"go1.27.5","version":"go1.99.9","stable":true}]`),
		},
		{
			name:    "invalid UTF-8",
			handler: staticHandler(http.StatusOK, "[{\"version\":\"go1.27.5\xff\",\"stable\":true}]"),
		},
		{
			name: "redirect to plain HTTP",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, plain.URL+r.URL.RequestURI(), http.StatusFound)
			},
			wantNoPlainHits: true,
		},
		{
			name: "redirect loop",
			handler: func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, r.URL.RequestURI(), http.StatusFound)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, tc.handler)
			_, err := client.Latest(context.Background())
			if !errors.Is(err, ErrNetwork) {
				t.Fatalf("Latest error = %v, want error wrapping %v", err, ErrNetwork)
			}
			if tc.wantNoPlainHits && plainHits.Load() != 0 {
				t.Fatalf("plain HTTP server received %d requests, want 0", plainHits.Load())
			}
		})
	}
}

func TestFeedSizeLimit(t *testing.T) {
	t.Parallel()

	// A valid, empty feed padded with whitespace to 102 bytes.
	body := "[" + strings.Repeat(" ", 100) + "]"

	tests := []struct {
		name    string
		limit   int64
		wantErr error
	}{
		{name: "default limit", limit: 0, wantErr: ErrVersionNotFound},
		{name: "body within the limit", limit: 102, wantErr: ErrVersionNotFound},
		{name: "body over the limit", limit: 101, wantErr: ErrNetwork},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, staticHandler(http.StatusOK, body))
			client.maxFeedBytes = tc.limit
			if _, err := client.Latest(context.Background()); !errors.Is(err, tc.wantErr) {
				t.Fatalf("Latest error = %v, want error wrapping %v", err, tc.wantErr)
			}
		})
	}
}

// TestFeedBodyAboveTwoMiB serves a valid feed larger than the complete real one (about
// 2.2 MiB) to make sure the default limit leaves room for it.
func TestFeedBodyAboveTwoMiB(t *testing.T) {
	t.Parallel()

	files := make([]File, 16000)
	for i := range files {
		files[i] = File{
			Filename: fmt.Sprintf("go1.27.5.linux-amd64-%05d.tar.gz", i),
			OS:       "linux", Arch: "amd64", Version: "go1.27.5",
			SHA256: validSHA256, Size: 70771336, Kind: KindArchive,
		}
	}
	body, err := json.Marshal([]Release{{Version: "go1.27.5", Stable: true, Files: files}})
	if err != nil {
		t.Fatalf("encode feed: %v", err)
	}
	if len(body) < 3<<20 {
		t.Fatalf("test feed is %d bytes, want at least 3 MiB", len(body))
	}

	client := newClient(t, staticHandler(http.StatusOK, string(body)))
	rel, err := client.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest failed on a %d byte feed: %v", len(body), err)
	}
	if rel.Version != "go1.27.5" || len(rel.Files) != len(files) {
		t.Fatalf("Latest = {%s, %d files}, want {go1.27.5, %d files}", rel.Version, len(rel.Files), len(files))
	}
}

func TestHTTPClientConfiguration(t *testing.T) {
	t.Parallel()

	custom := &http.Client{Timeout: 5 * time.Second}
	tests := []struct {
		name        string
		client      *Client
		wantTimeout time.Duration
	}{
		{name: "zero value uses the default timeout", client: &Client{}, wantTimeout: defaultTimeout},
		{name: "configured client keeps its timeout", client: &Client{HTTPClient: custom}, wantTimeout: 5 * time.Second},
	}

	httpsURL := &url.URL{Scheme: "https", Host: "go.dev", Path: "/dl/"}
	httpURL := &url.URL{Scheme: "http", Host: "go.dev", Path: "/dl/"}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			hc := tc.client.httpClient()
			if hc.Timeout != tc.wantTimeout {
				t.Errorf("Timeout = %v, want %v", hc.Timeout, tc.wantTimeout)
			}
			if hc.CheckRedirect == nil {
				t.Fatal("CheckRedirect is nil, want the HTTPS-only policy")
			}
			if err := hc.CheckRedirect(&http.Request{URL: httpURL}, nil); err == nil {
				t.Error("CheckRedirect accepted a redirect to plain HTTP")
			}
			if err := hc.CheckRedirect(&http.Request{URL: httpsURL}, nil); err != nil {
				t.Errorf("CheckRedirect rejected the first HTTPS redirect: %v", err)
			}
			if err := hc.CheckRedirect(&http.Request{URL: httpsURL}, make([]*http.Request, maxRedirects)); err == nil {
				t.Errorf("CheckRedirect accepted a redirect after %d earlier requests", maxRedirects)
			}
		})
	}

	if custom.CheckRedirect != nil {
		t.Error("httpClient changed the caller's http.Client instead of a copy")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFeedRequestURLs(t *testing.T) {
	t.Parallel()

	var got []string
	client := &Client{HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = append(got, r.Method+" "+r.URL.String())
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{},
			Body:       io.NopCloser(strings.NewReader("[]")),
			Request:    r,
		}, nil
	})}}

	if _, err := client.Find(context.Background(), "1.99.9"); !errors.Is(err, ErrVersionNotFound) {
		t.Fatalf("Find error = %v, want error wrapping %v", err, ErrVersionNotFound)
	}

	want := []string{
		"GET https://go.dev/dl/?mode=json",
		"GET https://go.dev/dl/?mode=json&include=all",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("requests = %q, want %q", got, want)
	}
}

func TestFeedFollowsHTTPSRedirect(t *testing.T) {
	t.Parallel()

	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/dl/" {
			http.Redirect(w, r, "/moved/?"+r.URL.RawQuery, http.StatusFound)
			return
		}
		_, _ = w.Write([]byte(`[{"version":"go1.27.5","stable":true,"files":[]}]`))
	})

	rel, err := client.Latest(context.Background())
	if err != nil {
		t.Fatalf("Latest failed: %v", err)
	}
	if rel.Version != "go1.27.5" {
		t.Fatalf("Latest version = %q, want go1.27.5", rel.Version)
	}
}

func TestFeedCanceledContext(t *testing.T) {
	t.Parallel()

	fs := newFeedServer(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := fs.client().Latest(ctx)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Latest error = %v, want error wrapping %v", err, context.Canceled)
	}
	if !errors.Is(err, ErrNetwork) {
		t.Fatalf("Latest error = %v, want error wrapping %v", err, ErrNetwork)
	}
	if got := fs.stable.Load(); got != 0 {
		t.Fatalf("default feed requests = %d, want 0", got)
	}
}

func TestClientRejectsNonHTTPSBaseURL(t *testing.T) {
	t.Parallel()

	hits := atomic.Int32{}
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		hits.Add(1)
	}))
	t.Cleanup(plain.Close)

	for _, base := range []string{plain.URL, "http://go.dev", "ftp://go.dev", "go.dev", "https://", "://bad"} {
		client := &Client{BaseURL: base}
		if _, err := client.Latest(context.Background()); err == nil {
			t.Errorf("Latest with BaseURL %q succeeded, want error", base)
		}
		if _, err := client.Find(context.Background(), "1.27.5"); err == nil {
			t.Errorf("Find with BaseURL %q succeeded, want error", base)
		}
	}
	if got := hits.Load(); got != 0 {
		t.Fatalf("plain HTTP server received %d requests, want 0", got)
	}
}

func TestFind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		requested  string
		want       string // feed spelling of the matched release
		wantStable bool
		wantErr    error
		// Requests expected per feed variant.
		wantDefault int32
		wantAll     int32
	}{
		{name: "stable release in default feed", requested: "1.27.5", want: "go1.27.5", wantStable: true, wantDefault: 1},
		{name: "go prefix", requested: "go1.27.5", want: "go1.27.5", wantStable: true, wantDefault: 1},
		{name: "previous stable series in default feed", requested: "go1.26.12", want: "go1.26.12", wantStable: true, wantDefault: 1},
		{name: "archived release needs include=all", requested: "1.27.0", want: "go1.27.0", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "bare language version matches its patch zero", requested: "1.27", want: "go1.27.0", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "pre-1.21 feed name matches the bare version", requested: "1.20", want: "go1.20", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "pre-1.21 feed name matches the explicit patch zero", requested: "go1.20.0", want: "go1.20", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "release candidate", requested: "1.27rc1", want: "go1.27rc1", wantStable: false, wantDefault: 1, wantAll: 1},
		{name: "go1 matches its patch zero", requested: "1.0", want: "go1", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "go1 spelled as in the feed", requested: "go1", want: "go1", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "old release with empty digests", requested: "1.5.2", want: "go1.5.2", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "old release with several files per platform", requested: "go1.4.2", want: "go1.4.2", wantStable: true, wantDefault: 1, wantAll: 1},
		{name: "version that does not exist", requested: "1.99.9", wantErr: ErrVersionNotFound, wantDefault: 1, wantAll: 1},
		{name: "feed entry that go/version does not accept", requested: "go1.9.2rc2", wantErr: ErrInvalidVersion},
		{name: "not a version", requested: "banana", wantErr: ErrInvalidVersion},
		{name: "development build", requested: "devel go1.28-abc1234", wantErr: ErrInvalidVersion},
		{name: "empty", requested: "", wantErr: ErrInvalidVersion},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fs := newFeedServer(t)
			rel, err := fs.client().Find(context.Background(), tc.requested)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Find(%q) = (%+v, %v), want error wrapping %v", tc.requested, rel, err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatalf("Find(%q) failed: %v", tc.requested, err)
				}
				if rel.Version != tc.want || rel.Stable != tc.wantStable {
					t.Fatalf("Find(%q) = {%s stable=%v}, want {%s stable=%v}", tc.requested, rel.Version, rel.Stable, tc.want, tc.wantStable)
				}
				if len(rel.Files) == 0 {
					t.Fatalf("Find(%q) returned a release without files", tc.requested)
				}
			}
			if got := fs.stable.Load(); got != tc.wantDefault {
				t.Errorf("default feed requests = %d, want %d", got, tc.wantDefault)
			}
			if got := fs.all.Load(); got != tc.wantAll {
				t.Errorf("include=all requests = %d, want %d", got, tc.wantAll)
			}
		})
	}
}

func TestFindIncludeAllFailure(t *testing.T) {
	t.Parallel()

	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("include") == "all" {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		_, _ = w.Write([]byte(`[{"version":"go1.27.5","stable":true,"files":[]}]`))
	})

	if _, err := client.Find(context.Background(), "1.27.5"); err != nil {
		t.Fatalf("Find of a release in the default feed failed: %v", err)
	}
	if _, err := client.Find(context.Background(), "1.20.0"); !errors.Is(err, ErrNetwork) {
		t.Fatalf("Find error = %v, want error wrapping %v", err, ErrNetwork)
	}
}
