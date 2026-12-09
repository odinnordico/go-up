package upstream

import (
	"fmt"
	"strings"
)

// Kinds of files that go-up installs from.
const (
	// KindArchive is a .tar.gz or .zip archive of GOROOT.
	KindArchive = "archive"
	// KindInstaller is the native installer: a .pkg on macOS, an .msi on Windows.
	KindInstaller = "installer"
)

// sha256HexLen is the length of a SHA-256 digest written in hexadecimal.
const sha256HexLen = 64

// Artifact is the file selected for download and the URL to download it from.
type Artifact struct {
	File
	URL string
}

// Artifact selects the file of r for goos, goarch, and kind (KindArchive or
// KindInstaller). Linux publishes archives only, so KindInstaller there is not found.
//
// Only a usable file can be selected: its name must be a plain base name, because it
// becomes part of the download URL and of a path on disk, and it must carry a positive
// size and a lowercase hexadecimal SHA-256 digest, because go-up never installs a file it
// cannot verify. Some archived releases publish no digests at all.
//
// Exactly one usable file must match. When none does, or when several do, the error
// wraps ErrArtifactNotFound and says why: go-up does not guess between candidates.
func (c *Client) Artifact(r Release, goos, goarch, kind string) (Artifact, error) {
	base, err := c.baseURL()
	if err != nil {
		return Artifact{}, err
	}

	var (
		usable   []File
		rejected []string
	)
	for _, f := range r.Files {
		if f.OS != goos || f.Arch != goarch || f.Kind != kind {
			continue
		}
		if reason := unusableReason(f); reason != "" {
			rejected = append(rejected, fmt.Sprintf("%q %s", f.Filename, reason))
			continue
		}
		usable = append(usable, f)
	}

	switch len(usable) {
	case 1:
		return Artifact{File: usable[0], URL: base.JoinPath("dl", usable[0].Filename).String()}, nil
	case 0:
		if len(rejected) == 0 {
			return Artifact{}, fmt.Errorf("%w: %s has no %s for %s/%s", ErrArtifactNotFound, r.Version, kind, goos, goarch)
		}
		return Artifact{}, fmt.Errorf("%w: %s has no usable %s for %s/%s: %s",
			ErrArtifactNotFound, r.Version, kind, goos, goarch, strings.Join(rejected, "; "))
	default:
		names := make([]string, len(usable))
		for i, f := range usable {
			names[i] = fmt.Sprintf("%q", f.Filename)
		}
		return Artifact{}, fmt.Errorf("%w: %s lists %d usable %s files for %s/%s and go-up does not pick one: %s",
			ErrArtifactNotFound, r.Version, len(usable), kind, goos, goarch, strings.Join(names, ", "))
	}
}

// unusableReason returns why f cannot be downloaded and verified, or "" when it can.
func unusableReason(f File) string {
	switch {
	case !isPlainFilename(f.Filename):
		return "has an unsafe file name"
	case !isSHA256Hex(f.SHA256):
		return "has no valid SHA-256 digest"
	case f.Size <= 0:
		return "has no valid size"
	}
	return ""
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

// isPlainFilename reports whether name is a plain base name made of the characters that
// official release files use. It must start with a letter or a digit, so that it can
// neither be "." nor be read as a command line option. It rejects path separators of
// either platform, "..", and anything that could change the meaning of a URL or a path.
func isPlainFilename(name string) bool {
	if name == "" || strings.Contains(name, "..") {
		return false
	}
	for i, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
		case i > 0 && (r == '.' || r == '-' || r == '_'):
		default:
			return false
		}
	}
	return true
}
