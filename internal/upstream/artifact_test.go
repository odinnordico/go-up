package upstream

import (
	"encoding/json/v2"
	"errors"
	"strings"
	"testing"
)

// validSHA256 is a well-formed digest: 64 lowercase hexadecimal digits.
const validSHA256 = "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"

func fixtureRelease(t *testing.T, fixture, version string) Release {
	t.Helper()
	var releases []Release
	if err := json.Unmarshal(readFixture(t, fixture), &releases); err != nil {
		t.Fatalf("decode fixture %s: %v", fixture, err)
	}
	for _, r := range releases {
		if r.Version == version {
			return r
		}
	}
	t.Fatalf("fixture %s has no release %s", fixture, version)
	return Release{}
}

func TestArtifactSelection(t *testing.T) {
	t.Parallel()

	rel := fixtureRelease(t, "feed_stable.json", "go1.27.5")
	client := &Client{}

	tests := []struct {
		name         string
		goos, goarch string
		kind         string
		wantFilename string
		wantErr      error
	}{
		{name: "linux amd64 archive", goos: "linux", goarch: "amd64", kind: KindArchive, wantFilename: "go1.27.5.linux-amd64.tar.gz"},
		{name: "linux arm64 archive", goos: "linux", goarch: "arm64", kind: KindArchive, wantFilename: "go1.27.5.linux-arm64.tar.gz"},
		{name: "darwin amd64 archive", goos: "darwin", goarch: "amd64", kind: KindArchive, wantFilename: "go1.27.5.darwin-amd64.tar.gz"},
		{name: "darwin arm64 installer", goos: "darwin", goarch: "arm64", kind: KindInstaller, wantFilename: "go1.27.5.darwin-arm64.pkg"},
		{name: "windows amd64 archive", goos: "windows", goarch: "amd64", kind: KindArchive, wantFilename: "go1.27.5.windows-amd64.zip"},
		{name: "windows amd64 installer", goos: "windows", goarch: "amd64", kind: KindInstaller, wantFilename: "go1.27.5.windows-amd64.msi"},
		{name: "windows arm64 installer", goos: "windows", goarch: "arm64", kind: KindInstaller, wantFilename: "go1.27.5.windows-arm64.msi"},
		{name: "linux has no installer", goos: "linux", goarch: "amd64", kind: KindInstaller, wantErr: ErrArtifactNotFound},
		{name: "unknown operating system", goos: "plan10", goarch: "amd64", kind: KindArchive, wantErr: ErrArtifactNotFound},
		{name: "unknown architecture", goos: "linux", goarch: "m68k", kind: KindArchive, wantErr: ErrArtifactNotFound},
		{name: "unknown kind", goos: "linux", goarch: "amd64", kind: "portable", wantErr: ErrArtifactNotFound},
		{name: "empty request", wantErr: ErrArtifactNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			art, err := client.Artifact(rel, tc.goos, tc.goarch, tc.kind)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("Artifact = (%+v, %v), want error wrapping %v", art, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Artifact failed: %v", err)
			}
			if art.Filename != tc.wantFilename {
				t.Fatalf("Artifact filename = %q, want %q", art.Filename, tc.wantFilename)
			}
			if art.OS != tc.goos || art.Arch != tc.goarch || art.Kind != tc.kind {
				t.Fatalf("Artifact = {%s %s %s}, want {%s %s %s}", art.OS, art.Arch, art.Kind, tc.goos, tc.goarch, tc.kind)
			}
			if art.SHA256 == "" || art.Size <= 0 {
				t.Fatalf("Artifact lacks integrity metadata: sha256=%q size=%d", art.SHA256, art.Size)
			}
			if want := "https://go.dev/dl/" + tc.wantFilename; art.URL != want {
				t.Fatalf("Artifact URL = %q, want %q", art.URL, want)
			}
		})
	}
}

func TestArtifactURL(t *testing.T) {
	t.Parallel()

	rel := fixtureRelease(t, "feed_stable.json", "go1.27.5")

	tests := []struct {
		name    string
		baseURL string
		want    string
		wantErr bool
	}{
		{name: "default", baseURL: "", want: "https://go.dev/dl/go1.27.5.linux-amd64.tar.gz"},
		{name: "custom origin", baseURL: "https://mirror.test:8443", want: "https://mirror.test:8443/dl/go1.27.5.linux-amd64.tar.gz"},
		{name: "trailing slash", baseURL: "https://mirror.test/", want: "https://mirror.test/dl/go1.27.5.linux-amd64.tar.gz"},
		{name: "plain HTTP", baseURL: "http://mirror.test", wantErr: true},
		{name: "no scheme", baseURL: "mirror.test", wantErr: true},
		{name: "no host", baseURL: "https://", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &Client{BaseURL: tc.baseURL}
			art, err := client.Artifact(rel, "linux", "amd64", KindArchive)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Artifact with BaseURL %q = %+v, want error", tc.baseURL, art)
				}
				return
			}
			if err != nil {
				t.Fatalf("Artifact failed: %v", err)
			}
			if art.URL != tc.want {
				t.Fatalf("Artifact URL = %q, want %q", art.URL, tc.want)
			}
		})
	}
}

func TestArtifactFilenameValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		filename string
		ok       bool
	}{
		{name: "official archive", filename: "go1.27.5.linux-amd64.tar.gz", ok: true},
		{name: "official installer", filename: "go1.27.5.windows-arm64.msi", ok: true},
		{name: "release candidate", filename: "go1.27rc1.darwin-arm64.pkg", ok: true},
		{name: "underscore and uppercase", filename: "Go_1.27.5.linux-amd64.tar.gz", ok: true},
		{name: "starts with a digit", filename: "1.27.5.linux-amd64.tar.gz", ok: true},
		{name: "current directory only", filename: "."},
		{name: "hidden file", filename: ".go1.27.5.linux-amd64.tar.gz"},
		{name: "leading dash", filename: "-go1.27.5.linux-amd64.tar.gz"},
		{name: "leading underscore", filename: "_go1.27.5.linux-amd64.tar.gz"},
		{name: "parent directory prefix", filename: "../go1.27.5.linux-amd64.tar.gz"},
		{name: "parent directory only", filename: ".."},
		{name: "embedded parent directory", filename: "go1.27.5..tar.gz"},
		{name: "subdirectory", filename: "sub/go1.27.5.linux-amd64.tar.gz"},
		{name: "absolute path", filename: "/etc/passwd"},
		{name: "windows separator", filename: `sub\go1.27.5.windows-amd64.zip`},
		{name: "windows drive", filename: "C:go1.27.5.windows-amd64.zip"},
		{name: "query string", filename: "go1.27.5.linux-amd64.tar.gz?x=1"},
		{name: "fragment", filename: "go1.27.5.linux-amd64.tar.gz#x"},
		{name: "percent escape", filename: "go1.27.5%2e%2e.tar.gz"},
		{name: "space", filename: "go 1.27.5.tar.gz"},
		{name: "control character", filename: "go1.27.5.tar.gz\n"},
		{name: "non-ASCII", filename: "gó1.27.5.tar.gz"},
		{name: "empty", filename: ""},
	}

	client := &Client{}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rel := Release{
				Version: "go1.27.5",
				Files: []File{{
					Filename: tc.filename, OS: "linux", Arch: "amd64", Kind: KindArchive,
					SHA256: validSHA256, Size: 1,
				}},
			}
			art, err := client.Artifact(rel, "linux", "amd64", KindArchive)
			if tc.ok {
				if err != nil {
					t.Fatalf("Artifact(%q) failed: %v", tc.filename, err)
				}
				return
			}
			if !errors.Is(err, ErrArtifactNotFound) {
				t.Fatalf("Artifact(%q) = (%+v, %v), want error wrapping %v", tc.filename, art, err, ErrArtifactNotFound)
			}
			if !strings.Contains(err.Error(), "unsafe file name") {
				t.Fatalf("Artifact(%q) error = %q, want it to name the unsafe file name", tc.filename, err)
			}
		})
	}
}

// TestIsPlainFilenameCharacters checks every ASCII character on its own, so that
// allowing or forbidding a single character is noticed.
func TestIsPlainFilenameCharacters(t *testing.T) {
	t.Parallel()

	const allowed = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"

	for c := range 128 {
		ch := string(rune(c))
		inside := "go" + ch + "1"
		if got, want := isPlainFilename(inside), strings.Contains(allowed, ch); got != want {
			t.Errorf("isPlainFilename(%q) = %v, want %v", inside, got, want)
		}
	}

	// Only letters and digits may start a name.
	for c := range 128 {
		ch := string(rune(c))
		leading := ch + "o1"
		want := strings.Contains(allowed, ch) && !strings.ContainsAny(ch, "._-")
		if got := isPlainFilename(leading); got != want {
			t.Errorf("isPlainFilename(%q) = %v, want %v", leading, got, want)
		}
	}

	for _, name := range []string{"gó1", "go1é", "go1\u202e", "go1\u0000"} {
		if isPlainFilename(name) {
			t.Errorf("isPlainFilename(%q) = true, want false", name)
		}
	}
}

func TestArtifactUsability(t *testing.T) {
	t.Parallel()

	file := func(name string, sha string, size int64) File {
		return File{Filename: name, OS: "darwin", Arch: "amd64", Kind: KindArchive, SHA256: sha, Size: size}
	}
	const (
		name1 = "go1.4.2.darwin-amd64-osx10.6.tar.gz"
		name2 = "go1.4.2.darwin-amd64-osx10.8.tar.gz"
	)

	tests := []struct {
		name string
		// Either a real release of the feed fixtures or the literal files.
		fixture, version string
		files            []File
		goos, goarch     string
		kind             string
		wantFilename     string
		wantErr          bool
		wantMsg          string
	}{
		{
			name: "valid digest and size", files: []File{file(name1, validSHA256, 1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantFilename: name1,
		},
		{
			name: "empty digest", files: []File{file(name1, "", 1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name: "short digest", files: []File{file(name1, validSHA256[:63], 1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name: "long digest", files: []File{file(name1, validSHA256+"0", 1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name: "uppercase digest", files: []File{file(name1, strings.ToUpper(validSHA256), 1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name: "digest with a character outside hexadecimal", files: []File{file(name1, "g"+validSHA256[1:], 1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name: "zero size", files: []File{file(name1, validSHA256, 0)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "size",
		},
		{
			name: "negative size", files: []File{file(name1, validSHA256, -1)},
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "size",
		},
		{
			name:  "an unusable file is skipped when another one qualifies",
			files: []File{file(name1, "", 0), file(name2, validSHA256, 1)},
			goos:  "darwin", goarch: "amd64", kind: KindArchive, wantFilename: name2,
		},
		{
			name:  "a file for another platform does not count as a candidate",
			files: []File{{Filename: "go1.27.5.linux-amd64.tar.gz", OS: "linux", Arch: "amd64", Kind: KindArchive, SHA256: validSHA256, Size: 1}, file(name2, validSHA256, 1)},
			goos:  "darwin", goarch: "amd64", kind: KindArchive, wantFilename: name2,
		},
		{
			name:  "several usable files fail closed",
			files: []File{file(name1, validSHA256, 1), file(name2, validSHA256, 1)},
			goos:  "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: name2,
		},
		{
			name:    "real go1.5.2 publishes no digests",
			fixture: "feed_all.json", version: "go1.5.2",
			goos: "linux", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name:    "real go1.4.2 publishes two darwin files without digests",
			fixture: "feed_all.json", version: "go1.4.2",
			goos: "darwin", goarch: "amd64", kind: KindArchive, wantErr: true, wantMsg: "SHA-256",
		},
		{
			name:    "real go1 lists two bootstrap archives with digests",
			fixture: "feed_all.json", version: "go1",
			goos: "4", goarch: "bootstrap", kind: KindArchive, wantErr: true, wantMsg: "go1.4-bootstrap-20170531.tar.gz",
		},
	}

	client := &Client{}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rel := Release{Version: "go1.4.2", Files: tc.files}
			if tc.fixture != "" {
				rel = fixtureRelease(t, tc.fixture, tc.version)
			}
			art, err := client.Artifact(rel, tc.goos, tc.goarch, tc.kind)
			if tc.wantErr {
				if !errors.Is(err, ErrArtifactNotFound) {
					t.Fatalf("Artifact = (%+v, %v), want error wrapping %v", art, err, ErrArtifactNotFound)
				}
				if !strings.Contains(err.Error(), tc.wantMsg) {
					t.Fatalf("Artifact error = %q, want it to contain %q", err, tc.wantMsg)
				}
				return
			}
			if err != nil {
				t.Fatalf("Artifact failed: %v", err)
			}
			if art.Filename != tc.wantFilename {
				t.Fatalf("Artifact filename = %q, want %q", art.Filename, tc.wantFilename)
			}
		})
	}
}
