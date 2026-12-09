// Package upstream discovers official Go releases published on go.dev and resolves
// what go-up must do about them: the target release, the action to take, and the
// artifact to download.
//
// Errors carry no localized text. Callers map the sentinel errors to user-facing codes.
package upstream

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"go/version"
	"io"
	"net/http"
	"net/url"
	"time"
)

const (
	// DefaultBaseURL is the origin that serves the release feed and the downloads.
	DefaultBaseURL = "https://go.dev"

	// defaultMaxFeedBytes bounds how much of a decoded feed response is read. The
	// complete feed, including archived releases, is about 2 MiB.
	defaultMaxFeedBytes = 16 << 20

	defaultTimeout = 30 * time.Second
	maxRedirects   = 10
)

var (
	// ErrNetwork indicates that the release feed could not be fetched or decoded. The
	// underlying cause is wrapped alongside it.
	ErrNetwork = errors.New("release feed request failed")
	// ErrVersionNotFound indicates that the feed does not list the requested version, or
	// lists no stable release at all.
	ErrVersionNotFound = errors.New("go version not found")
	// ErrArtifactNotFound indicates that a release has no usable file for the requested
	// operating system, architecture, and kind.
	ErrArtifactNotFound = errors.New("artifact not found")
)

// Release is one entry of the go.dev release feed.
type Release struct {
	Version string `json:"version"` // e.g. "go1.27.5"; "go1.20" for releases before Go 1.21
	Stable  bool   `json:"stable"`
	Files   []File `json:"files"`
}

// File is a downloadable file of a release.
type File struct {
	Filename string `json:"filename"`
	OS       string `json:"os"`   // "linux", "darwin", "windows"; empty for source
	Arch     string `json:"arch"` // "amd64", "arm64"; empty for source
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Size     int64  `json:"size"`
	Kind     string `json:"kind"` // KindArchive, KindInstaller, or "source"
}

// Client reads the go.dev release feed. The zero value is ready to use.
type Client struct {
	// BaseURL is the origin of the feed and of the downloads. It must use https and
	// defaults to DefaultBaseURL. It is meant to be replaced in tests only.
	BaseURL string
	// HTTPClient performs the requests. It defaults to a client with a 30 second timeout.
	// Its CheckRedirect is always replaced so that a redirect can never leave HTTPS.
	HTTPClient *http.Client

	// maxFeedBytes overrides defaultMaxFeedBytes when positive. Tests use it to avoid
	// serving a response of the real limit.
	maxFeedBytes int64
}

// Latest returns the highest stable release of the default feed.
func (c *Client) Latest(ctx context.Context) (Release, error) {
	releases, err := c.fetch(ctx, false)
	if err != nil {
		return Release{}, err
	}

	var (
		latest        Release
		latestVersion string
	)
	for _, r := range releases {
		if !r.Stable {
			continue
		}
		v, err := NormalizeVersion(r.Version)
		if err != nil {
			continue
		}
		if latestVersion == "" || version.Compare(v, latestVersion) > 0 {
			latest, latestVersion = r, v
		}
	}
	if latestVersion == "" {
		return Release{}, fmt.Errorf("%w: the feed lists no stable release", ErrVersionNotFound)
	}
	return latest, nil
}

// Find returns the release that matches requested after normalization, so "1.27.5",
// "go1.27.5", and "go1.20" (published as such before Go 1.21) all resolve. It reads the
// default feed first and the complete feed only when the version is not in the default
// one, which is the case for archived releases and for release candidates.
//
// An invalid requested version returns an error wrapping ErrInvalidVersion before any
// request is made.
func (c *Client) Find(ctx context.Context, requested string) (Release, error) {
	want, err := NormalizeVersion(requested)
	if err != nil {
		return Release{}, err
	}

	for _, includeAll := range []bool{false, true} {
		releases, err := c.fetch(ctx, includeAll)
		if err != nil {
			return Release{}, err
		}
		for _, r := range releases {
			if v, err := NormalizeVersion(r.Version); err == nil && v == want {
				return r, nil
			}
		}
	}
	return Release{}, fmt.Errorf("%w: %s", ErrVersionNotFound, want)
}

func (c *Client) fetch(ctx context.Context, includeAll bool) ([]Release, error) {
	base, err := c.baseURL()
	if err != nil {
		return nil, err
	}
	feedURL := base.JoinPath("dl").String() + "/?mode=json"
	if includeAll {
		feedURL += "&include=all"
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNetwork, err)
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNetwork, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: GET %s: %s", ErrNetwork, feedURL, resp.Status)
	}

	limit := int64(defaultMaxFeedBytes)
	if c.maxFeedBytes > 0 {
		limit = c.maxFeedBytes
	}
	var releases []Release
	if err := json.UnmarshalRead(io.LimitReader(resp.Body, limit), &releases); err != nil {
		return nil, fmt.Errorf("%w: decode %s: %w", ErrNetwork, feedURL, err)
	}
	return releases, nil
}

// baseURL returns the validated origin used for the feed and the downloads.
func (c *Client) baseURL() (*url.URL, error) {
	raw := c.BaseURL
	if raw == "" {
		raw = DefaultBaseURL
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("upstream: invalid base URL %q: %w", raw, err)
	}
	if u.Scheme != "https" || u.Host == "" {
		return nil, fmt.Errorf("upstream: base URL %q must be an absolute https URL", raw)
	}
	return u, nil
}

// httpClient returns a copy of the configured client whose redirects stay on HTTPS.
func (c *Client) httpClient() *http.Client {
	hc := c.HTTPClient
	if hc == nil {
		hc = &http.Client{Timeout: defaultTimeout}
	}
	clone := *hc
	clone.CheckRedirect = httpsOnlyRedirect
	return &clone
}

func httpsOnlyRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme != "https" {
		return fmt.Errorf("refusing redirect to non-HTTPS URL %s", req.URL.Redacted())
	}
	if len(via) >= maxRedirects {
		return fmt.Errorf("stopped after %d redirects", maxRedirects)
	}
	return nil
}
