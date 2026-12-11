package cli

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/odinnordico/go-up/internal/detect"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
)

// Sizes of the files of a release: 67.5 MiB, 65.8 MiB and 63.3 MiB.
const (
	archiveSize = 70_771_336
	pkgSize     = 69_000_000
	msiSize     = 66_374_861
)

// release returns version as go.dev publishes it: an archive for every system go-up supports, a
// .pkg for macOS and an .msi for Windows, and the source.
func release(version string, stable bool) upstream.Release {
	r := upstream.Release{Version: version, Stable: stable}
	add := func(name, goos, goarch, kind string, size int64) {
		sum := sha256.Sum256([]byte(name))
		r.Files = append(r.Files, upstream.File{Filename: name, OS: goos, Arch: goarch, Version: version, SHA256: hex.EncodeToString(sum[:]), Size: size, Kind: kind})
	}
	add(version+".src.tar.gz", "", "", "source", archiveSize)
	for _, goos := range []string{"linux", "darwin", "windows"} {
		for _, goarch := range []string{"amd64", "arm64"} {
			name := version + "." + goos + "-" + goarch
			switch goos {
			case "darwin":
				add(name+".tar.gz", goos, goarch, upstream.KindArchive, archiveSize)
				add(name+".pkg", goos, goarch, upstream.KindInstaller, pkgSize)
			case "windows":
				add(name+".zip", goos, goarch, upstream.KindArchive, archiveSize)
				add(name+".msi", goos, goarch, upstream.KindInstaller, msiSize)
			default:
				add(name+".tar.gz", goos, goarch, upstream.KindArchive, archiveSize)
			}
		}
	}
	return r
}

// feed serves the release feed of go.dev: stable for ?mode=json, and all as well for
// &include=all. It also serves the files of the feed, from /dl/ too, each holding its own name.
// It never reaches the network.
type feed struct {
	stable, all []upstream.Release
	// err fails every request, as an unreachable network does.
	err error
	// download, when set, answers the requests of files instead.
	download func(r *http.Request) (*http.Response, error)
}

func (f feed) RoundTrip(r *http.Request) (*http.Response, error) {
	if f.err != nil {
		return nil, f.err
	}
	name, _ := strings.CutPrefix(r.URL.Path, "/dl/")
	switch {
	case r.URL.Host != "go.dev" || !strings.HasPrefix(r.URL.Path, "/dl/"):
		return nil, fmt.Errorf("unexpected request %s", r.URL)
	case name != "" && f.download != nil:
		return f.download(r)
	case name != "":
		for _, rel := range slices.Concat(f.stable, f.all) {
			if slices.ContainsFunc(rel.Files, func(f upstream.File) bool { return f.Filename == name }) {
				return respond(r, http.StatusOK, name), nil
			}
		}
		return respond(r, http.StatusNotFound, "not found"), nil
	case r.URL.Query().Get("mode") != "json":
		return nil, fmt.Errorf("unexpected request %s", r.URL)
	}
	list := f.stable
	if r.URL.Query().Get("include") == "all" {
		list = slices.Concat(f.stable, f.all)
	}
	body, err := json.Marshal(list)
	if err != nil {
		return nil, err
	}
	return respond(r, http.StatusOK, string(body)), nil
}

// respond is the answer to r with status and body.
func respond(r *http.Request, status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Status:        fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       r,
	}
}

// releases is the feed of the tests: go1.27.5 is the latest stable release.
var releases = feed{
	stable: []upstream.Release{release("go1.27.5", true), release("go1.26.9", true)},
	all:    []upstream.Release{release("go1.28rc1", false), release("go1.20", true)},
}

// downloads is releases with files that can be downloaded: each holds its own name, which is
// what its size and digest describe.
var downloads = feed{stable: servable(releases.stable), all: servable(releases.all)}

func servable(list []upstream.Release) []upstream.Release {
	out := make([]upstream.Release, len(list))
	for i, r := range list {
		r.Files = slices.Clone(r.Files)
		for j := range r.Files {
			r.Files[j].Size = int64(len(r.Files[j].Filename))
		}
		out[i] = r
	}
	return out
}

// checkDoc is the document of CLI.md §5.1.
type checkDoc struct {
	Installed        bool         `json:"installed"`
	CurrentVersion   string       `json:"current_version"`
	TargetVersion    string       `json:"target_version"`
	Action           string       `json:"action"`
	UpdateAvailable  bool         `json:"update_available"`
	OS               string       `json:"os"`
	Arch             string       `json:"arch"`
	DetectedMode     string       `json:"detected_mode"`
	PackageManager   string       `json:"package_manager"`
	SuggestedCommand string       `json:"suggested_command"`
	GOROOT           string       `json:"goroot"`
	GoBinary         string       `json:"go_binary"`
	Artifact         *artifactDoc `json:"artifact"`
}

type artifactDoc struct {
	Filename string `json:"filename"`
	Kind     string `json:"kind"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
	URL      string `json:"url"`
}

// file is the artifact document of the file name of the feed.
func file(name, kind string, size int64) *artifactDoc {
	sum := sha256.Sum256([]byte(name))
	return &artifactDoc{Filename: name, Kind: kind, Size: size, SHA256: hex.EncodeToString(sum[:]), URL: "https://go.dev/dl/" + name}
}

// installed is an installation of version in goroot, put in place in mode.
func installed(goos, goroot, version string, mode detect.Mode) detect.Result {
	r := notInstalled(goos)
	r.Installed, r.GOROOT, r.Version, r.Mode = true, goroot, version, mode
	r.GoBinary = goroot + "/bin/go"
	if goos == "windows" {
		r.GoBinary = goroot + `\bin\go.exe`
	}
	return r
}

// managed is an installation of version in goroot that manager owns.
func managed(goos, goroot, version, manager string) detect.Result {
	r := installed(goos, goroot, version, detect.ModeManaged)
	r.ManagerName = manager
	return r
}

const (
	devel   = "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000"
	brewDir = "/opt/homebrew/Cellar/go/1.26.0/libexec"
	asdfDir = "/home/u/.asdf/installs/golang/1.26.0/go"
)

func TestCheckJSON(t *testing.T) {
	t.Parallel()

	linuxArchive := file("go1.27.5.linux-amd64.tar.gz", "archive", archiveSize)
	unresolved := installed("linux", "", "go1.27.0", detect.ModeArchive)
	unresolved.GoBinary = "/home/u/bin/go"
	tests := []struct {
		name string
		inv  invocation
		code int
		want checkDoc
	}{
		{
			name: "not installed",
			inv:  invocation{args: []string{"check", "--json"}, goos: "linux"},
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "linux", Arch: "amd64", DetectedMode: "not_installed",
				GOROOT: "/usr/local/go", Artifact: linuxArchive},
		},
		{
			name: "not installed with --exit-code",
			inv:  invocation{args: []string{"--check", "--json", "--exit-code"}, goos: "linux"},
			code: ExitUpdateAvailable,
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "linux", Arch: "amd64", DetectedMode: "not_installed",
				GOROOT: "/usr/local/go", Artifact: linuxArchive},
		},
		{
			name: "archive upgrade",
			inv:  invocation{args: []string{"check", "--json", "--exit-code"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive)},
			code: ExitUpdateAvailable,
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: linuxArchive},
		},
		{
			name: "up to date",
			inv:  invocation{args: []string{"check", "--json", "--exit-code"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "none", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go"},
		},
		{
			name: "up to date where no file is published",
			inv:  invocation{args: []string{"check", "--json"}, goos: "linux", goarch: "riscv64", local: installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "none", OS: "linux", Arch: "riscv64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go"},
		},
		{
			name: "newer than the latest release",
			inv:  invocation{args: []string{"check", "--json", "--exit-code"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.28rc1", detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.28rc1", TargetVersion: "go1.27.5", Action: "none", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go"},
		},
		{
			name: "requested downgrade",
			inv: invocation{args: []string{"check", "--json", "--exit-code", "--go-version", "1.27.5"}, goos: "linux",
				local: installed("linux", "/usr/local/go", "go1.28rc1", detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.28rc1", TargetVersion: "go1.27.5", Action: "downgrade", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: linuxArchive},
		},
		{
			name: "requested release candidate from the complete feed",
			inv: invocation{args: []string{"check", "--json", "--go-version=1.28rc1"}, goos: "linux", goarch: "arm64",
				local: installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.28rc1", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "arm64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: file("go1.28rc1.linux-arm64.tar.gz", "archive", archiveSize)},
		},
		{
			name: "requested archived release",
			inv:  invocation{args: []string{"check", "--json", "--go-version", "go1.20.0"}, goos: "linux"},
			want: checkDoc{TargetVersion: "go1.20", Action: "install", UpdateAvailable: true, OS: "linux", Arch: "amd64", DetectedMode: "not_installed",
				GOROOT: "/usr/local/go", Artifact: file("go1.20.linux-amd64.tar.gz", "archive", archiveSize)},
		},
		{
			name: "unrecognized",
			inv:  invocation{args: []string{"check", "--json", "--exit-code"}, goos: "linux", local: installed("linux", "/usr/local/go", devel, detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: devel, TargetVersion: "go1.27.5", Action: "none", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go"},
		},
		{
			name: "unrecognized replaced",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.27.5"}, goos: "linux",
				local: installed("linux", "/usr/local/go", devel, detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: devel, TargetVersion: "go1.27.5", Action: "replace", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: linuxArchive},
		},
		{
			name: "version that cannot be read",
			inv:  invocation{args: []string{"check", "--json"}, goos: "linux", local: installed("linux", "/usr/local/go", "", detect.ModeArchive)},
			want: checkDoc{Installed: true, TargetVersion: "go1.27.5", Action: "none", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go"},
		},
		{
			name: "version that cannot be read replaced",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.27.5"}, goos: "linux",
				local: installed("linux", "/usr/local/go", "", detect.ModeArchive)},
			want: checkDoc{Installed: true, TargetVersion: "go1.27.5", Action: "replace", OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: linuxArchive},
		},
		{
			name: "GOROOT that could not be resolved",
			inv:  invocation{args: []string{"check", "--json"}, goos: "linux", local: unresolved},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GoBinary: "/home/u/bin/go", Artifact: linuxArchive},
		},
		{
			name: "Homebrew",
			inv: invocation{args: []string{"check", "--json", "--exit-code"}, goarch: "arm64",
				local: managed("darwin", brewDir, "go1.26.0", "brew"), command: "brew upgrade go"},
			code: ExitUpdateAvailable,
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "darwin", Arch: "arm64",
				DetectedMode: "managed", PackageManager: "brew", SuggestedCommand: "brew upgrade go", GOROOT: brewDir, GoBinary: brewDir + "/bin/go"},
		},
		{
			name: "Homebrew versioned formula",
			inv:  invocation{args: []string{"check", "--json"}, local: managed("darwin", brewDir, "go1.26.0", "brew")},
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", GOROOT: brewDir, GoBinary: brewDir + "/bin/go"},
		},
		{
			name: "version manager with the target in its command",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.26.9"}, goos: "linux",
				local: managed("linux", asdfDir, "go1.26.0", "asdf"), command: "asdf install golang <version> && asdf set -u golang <version>"},
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.26.9", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "asdf", SuggestedCommand: "asdf install golang 1.26.9 && asdf set -u golang 1.26.9", GOROOT: asdfDir, GoBinary: asdfDir + "/bin/go"},
		},
		{
			// A package manager's command moves to the latest release it offers: it is given only
			// for an installation or an upgrade.
			name: "managed and up to date in archive mode",
			inv: invocation{args: []string{"check", "--json", "--mode=archive"}, local: managed("darwin", brewDir, "go1.27.5", "brew"),
				command: "brew upgrade go"},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "none", OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", GOROOT: brewDir, GoBinary: brewDir + "/bin/go"},
		},
		{
			// brew upgrade go would install the latest release, not the requested one.
			name: "Homebrew upgrade to a requested version",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.26.9"}, local: managed("darwin", brewDir, "go1.26.0", "brew"),
				command: "brew upgrade go"},
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.26.9", Action: "upgrade", UpdateAvailable: true, OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", GOROOT: brewDir, GoBinary: brewDir + "/bin/go"},
		},
		{
			name: "Homebrew downgrade",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.26.9"}, local: managed("darwin", brewDir, "go1.27.5", "brew"),
				command: "brew upgrade go"},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.26.9", Action: "downgrade", OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", GOROOT: brewDir, GoBinary: brewDir + "/bin/go"},
		},
		{
			name: "Homebrew replacing an unrecognized Go",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.27.5"}, local: managed("darwin", brewDir, devel, "brew"),
				command: "brew upgrade go"},
			want: checkDoc{Installed: true, CurrentVersion: devel, TargetVersion: "go1.27.5", Action: "replace", OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", GOROOT: brewDir, GoBinary: brewDir + "/bin/go"},
		},
		{
			// A version manager's command names the version: it is given whatever the action.
			name: "version manager downgrade",
			inv: invocation{args: []string{"check", "--json", "--go-version", "1.26.9"}, goos: "linux",
				local: managed("linux", asdfDir, "go1.27.5", "asdf"), command: "asdf install golang <version> && asdf set -u golang <version>"},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.26.9", Action: "downgrade", OS: "linux", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "asdf", SuggestedCommand: "asdf install golang 1.26.9 && asdf set -u golang 1.26.9", GOROOT: asdfDir, GoBinary: asdfDir + "/bin/go"},
		},
		{
			name: "version manager up to date",
			inv: invocation{args: []string{"check", "--json"}, goos: "linux",
				local: managed("linux", asdfDir, "go1.27.5", "asdf"), command: "asdf install golang <version> && asdf set -u golang <version>"},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "none", OS: "linux", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "asdf", SuggestedCommand: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", GOROOT: asdfDir, GoBinary: asdfDir + "/bin/go"},
		},
		{
			// The manager of the target GOROOT is the one to use there.
			name: "--goroot managed by another manager than the active Go",
			inv: invocation{args: []string{"check", "--json", "--goroot", asdfDir}, goos: "linux", local: managed("linux", "/home/u/sdk/go1.26.0", "go1.26.0", "golang.org/dl"),
				targets: map[string]detect.Result{asdfDir: managed("linux", asdfDir, "go1.26.0", "asdf")}},
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "asdf", GOROOT: asdfDir, GoBinary: asdfDir + "/bin/go"},
		},
		{
			// A managed Go is reported before the mode is checked, as the installation refuses it first.
			name: "--goroot of the macOS package while the active Go is managed",
			inv: invocation{args: []string{"check", "--json", "--goroot", "/usr/local/go"}, local: managed("darwin", brewDir, "go1.26.0", "brew"),
				targets: map[string]detect.Result{"/usr/local/go": installed("darwin", "/usr/local/go", "go1.27.5", detect.ModeInstaller)}},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "none", OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go"},
		},
		{
			name: "macOS package",
			inv:  invocation{args: []string{"check", "--json"}, goarch: "arm64", local: installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "darwin", Arch: "arm64",
				DetectedMode: "installer", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: file("go1.27.5.darwin-arm64.pkg", "installer", pkgSize)},
		},
		{
			name: "macOS package with the installer mode",
			inv: invocation{args: []string{"check", "--json", "-m", "installer"}, goarch: "arm64",
				local: installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "darwin", Arch: "arm64",
				DetectedMode: "installer", GOROOT: "/usr/local/go", GoBinary: "/usr/local/go/bin/go", Artifact: file("go1.27.5.darwin-arm64.pkg", "installer", pkgSize)},
		},
		{
			name: "Windows MSI",
			inv: invocation{args: []string{"check", "--json"}, goos: "windows",
				local: installed("windows", `C:\Program Files\Go`, "go1.27.0", detect.ModeInstaller)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "windows", Arch: "amd64",
				DetectedMode: "installer", GOROOT: `C:\Program Files\Go`, GoBinary: `C:\Program Files\Go\bin\go.exe`, Artifact: file("go1.27.5.windows-amd64.msi", "installer", msiSize)},
		},
		{
			name: "Windows MSI in another location",
			inv:  invocation{args: []string{"check", "--json"}, goos: "windows", local: installed("windows", `D:\Go`, "go1.27.5", detect.ModeInstaller)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.5", TargetVersion: "go1.27.5", Action: "none", OS: "windows", Arch: "amd64",
				DetectedMode: "installer", GOROOT: `D:\Go`, GoBinary: `D:\Go\bin\go.exe`},
		},
		{
			name: "Windows archive",
			inv:  invocation{args: []string{"check", "--json"}, goos: "windows", local: installed("windows", `C:\go`, "go1.27.0", detect.ModeArchive)},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "windows", Arch: "amd64",
				DetectedMode: "archive", GOROOT: `C:\go`, GoBinary: `C:\go\bin\go.exe`, Artifact: file("go1.27.5.windows-amd64.zip", "archive", archiveSize)},
		},
		{
			name: "fresh install on macOS",
			inv:  invocation{args: []string{"check", "--json"}},
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "darwin", Arch: "amd64", DetectedMode: "not_installed",
				GOROOT: "/usr/local/go", Artifact: file("go1.27.5.darwin-amd64.pkg", "installer", pkgSize)},
		},
		{
			name: "fresh install on Windows",
			inv:  invocation{args: []string{"check", "--json"}, goos: "windows", goarch: "arm64"},
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "windows", Arch: "arm64", DetectedMode: "not_installed",
				GOROOT: `C:\Program Files\Go`, Artifact: file("go1.27.5.windows-arm64.msi", "installer", msiSize)},
		},
		{
			name: "fresh archive install on macOS",
			inv:  invocation{args: []string{"check", "--json", "--mode", "archive"}},
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "darwin", Arch: "amd64", DetectedMode: "not_installed",
				GOROOT: "/usr/local/go", Artifact: file("go1.27.5.darwin-amd64.tar.gz", "archive", archiveSize)},
		},
		{
			name: "fresh installer install on Windows",
			inv:  invocation{args: []string{"check", "--json", "--mode", "installer"}, goos: "windows"},
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "windows", Arch: "amd64", DetectedMode: "not_installed",
				GOROOT: `C:\Program Files\Go`, Artifact: file("go1.27.5.windows-amd64.msi", "installer", msiSize)},
		},
		{
			name: "--goroot with a Go",
			inv: invocation{args: []string{"check", "--json", "--goroot", "/opt/go"}, goos: "linux",
				local:   installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive),
				targets: map[string]detect.Result{"/opt/go": installed("linux", "/opt/go", "go1.26.0", detect.ModeArchive)}},
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "amd64",
				DetectedMode: "archive", GOROOT: "/opt/go", GoBinary: "/opt/go/bin/go", Artifact: linuxArchive},
		},
		{
			name: "--goroot without a Go",
			inv: invocation{args: []string{"check", "--json", "--goroot=/opt/go"}, goarch: "arm64",
				local: installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller)},
			want: checkDoc{TargetVersion: "go1.27.5", Action: "install", UpdateAvailable: true, OS: "darwin", Arch: "arm64", DetectedMode: "not_installed",
				GOROOT: "/opt/go", Artifact: file("go1.27.5.darwin-arm64.tar.gz", "archive", archiveSize)},
		},
		{
			name: "--goroot in a manager's tree",
			inv: invocation{args: []string{"check", "--json", "--goroot", asdfDir}, goos: "linux", command: "asdf install golang <version>",
				targets: map[string]detect.Result{asdfDir: managed("linux", asdfDir, "go1.26.0", "asdf")}},
			want: checkDoc{Installed: true, CurrentVersion: "go1.26.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "linux", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "asdf", SuggestedCommand: "asdf install golang 1.27.5", GOROOT: asdfDir, GoBinary: asdfDir + "/bin/go"},
		},
		{
			// The guard applies to the active Go too (DESIGN §3.3).
			name: "--goroot while the active Go is managed",
			inv: invocation{args: []string{"check", "--json", "--goroot", "/opt/go"}, local: managed("darwin", brewDir, "go1.26.0", "brew"), command: "brew upgrade go",
				targets: map[string]detect.Result{"/opt/go": installed("darwin", "/opt/go", "go1.27.0", detect.ModeArchive)}},
			want: checkDoc{Installed: true, CurrentVersion: "go1.27.0", TargetVersion: "go1.27.5", Action: "upgrade", UpdateAvailable: true, OS: "darwin", Arch: "amd64",
				DetectedMode: "managed", PackageManager: "brew", SuggestedCommand: "brew upgrade go", GOROOT: "/opt/go", GoBinary: "/opt/go/bin/go"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := tc.inv.run(t)
			if code != tc.code || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want %d and nothing", code, stderr, tc.code)
			}
			var got checkDoc
			decodeOne(t, stdout, &got)
			if !equalCheck(got, tc.want) {
				t.Errorf("document = %+v (artifact %+v)\nwant       %+v (artifact %+v)", got, got.Artifact, tc.want, tc.want.Artifact)
			}
		})
	}
}

func equalCheck(a, b checkDoc) bool {
	if (a.Artifact == nil) != (b.Artifact == nil) || a.Artifact != nil && *a.Artifact != *b.Artifact {
		return false
	}
	a.Artifact, b.Artifact = nil, nil
	return a == b
}

// TestCheckJSONMembers checks the names and the order of the members of CLI.md §5.1, and that a
// document without a file to install has a null artifact.
func TestCheckJSONMembers(t *testing.T) {
	t.Parallel()

	members := func(t *testing.T, value jsontext.Value) []string {
		t.Helper()
		dec := jsontext.NewDecoder(bytes.NewReader(value))
		if tok, err := dec.ReadToken(); err != nil || tok.Kind() != '{' {
			t.Fatalf("%s is not an object", value)
		}
		var names []string
		for dec.PeekKind() != '}' {
			name, err := dec.ReadToken()
			if err != nil {
				t.Fatal(err)
			}
			names = append(names, name.String())
			if err := dec.SkipValue(); err != nil {
				t.Fatal(err)
			}
		}
		return names
	}

	_, stdout, _ := invocation{args: []string{"check", "--json"}, goos: "linux"}.run(t)
	var doc struct {
		Artifact jsontext.Value `json:"artifact"`
	}
	if err := json.Unmarshal([]byte(stdout), &doc); err != nil {
		t.Fatal(err)
	}
	want := []string{"installed", "current_version", "target_version", "action", "update_available", "os", "arch", "detected_mode",
		"package_manager", "suggested_command", "goroot", "go_binary", "artifact"}
	if got := members(t, jsontext.Value(stdout)); !slices.Equal(got, want) {
		t.Errorf("members = %q, want %q", got, want)
	}
	if got, want := members(t, doc.Artifact), []string{"filename", "kind", "size", "sha256", "url"}; !slices.Equal(got, want) {
		t.Errorf("artifact members = %q, want %q", got, want)
	}

	_, stdout, _ = invocation{args: []string{"check", "--json"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)}.run(t)
	if !strings.Contains(stdout, `"artifact": null`) {
		t.Errorf("document without a file to install:\n%s\nwant a null artifact", stdout)
	}
}

func TestCheckText(t *testing.T) {
	t.Parallel()

	unreadable := installed("linux", "", "", detect.ModeArchive)
	unreadable.GoBinary = "/home/u/bin/go"
	tests := []struct {
		name string
		inv  invocation
		code int
		want string
	}{
		{
			name: "archive upgrade (CLI.md §6, scenario A)",
			inv:  invocation{args: []string{"check"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive)},
			want: `Checking official Go releases...
Installed Go: go1.27.0 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)
Artifact:     go1.27.5.linux-amd64.tar.gz (67.5 MiB)

Go can be updated from go1.27.0 to go1.27.5.
`,
		},
		{
			name: "archive upgrade in Spanish",
			inv:  invocation{args: []string{"--check", "-l", "es"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive)},
			want: `Consultando las versiones oficiales de Go...
Go instalado:   go1.27.0 (/usr/local/go, modo: archivo)
Última versión: go1.27.5 (linux/amd64)
Paquete:        go1.27.5.linux-amd64.tar.gz (67.5 MiB)

Go se puede actualizar de go1.27.0 a go1.27.5.
`,
		},
		{
			name: "fresh install (CLI.md §6, scenario B)",
			inv:  invocation{args: []string{"check", "--exit-code"}, goos: "windows"},
			code: ExitUpdateAvailable,
			want: `Checking official Go releases...
No existing Go installation was found on this system.
Latest Go: go1.27.5 (windows/amd64)
Mode:      installer (go1.27.5.windows-amd64.msi, 63.3 MiB)

Go go1.27.5 can be installed.
`,
		},
		{
			name: "fresh install in Spanish",
			inv:  invocation{args: []string{"check"}, goos: "windows", env: map[string]string{"LANG": "es_MX.UTF-8"}},
			want: `Consultando las versiones oficiales de Go...
No se encontró una instalación previa de Go en este sistema.
Última versión: go1.27.5 (windows/amd64)
Modo:           instalador (go1.27.5.windows-amd64.msi, 63.3 MiB)

Se puede instalar Go go1.27.5.
`,
		},
		{
			name: "fresh archive install",
			inv:  invocation{args: []string{"check"}, goos: "linux", goarch: "arm64"},
			want: `Checking official Go releases...
No existing Go installation was found on this system.
Latest Go: go1.27.5 (linux/arm64)
Mode:      archive (go1.27.5.linux-arm64.tar.gz, 67.5 MiB)

Go go1.27.5 can be installed.
`,
		},
		{
			name: "up to date",
			inv:  invocation{args: []string{"check"}, local: installed("darwin", "/usr/local/go", "go1.27.5", detect.ModeInstaller)},
			want: `Checking official Go releases...
Installed Go: go1.27.5 (/usr/local/go, mode: installer)
Latest Go:    go1.27.5 (darwin/amd64)

Go is up to date.
`,
		},
		{
			name: "requested downgrade",
			inv: invocation{args: []string{"check", "--go-version", "1.27.5", "-l", "es"}, goarch: "arm64",
				local: installed("darwin", "/usr/local/go", "go1.28rc1", detect.ModeInstaller)},
			want: `Consultando las versiones oficiales de Go...
Go instalado:       go1.28rc1 (/usr/local/go, modo: instalador)
Versión solicitada: go1.27.5 (darwin/arm64)
Paquete:            go1.27.5.darwin-arm64.pkg (65.8 MiB)

Go se puede cambiar de go1.28rc1 a la versión anterior go1.27.5.
`,
		},
		{
			name: "unrecognized replaced",
			inv:  invocation{args: []string{"check", "--go-version", "1.27.5"}, goos: "linux", local: installed("linux", "/usr/local/go", devel, detect.ModeArchive)},
			want: `Checking official Go releases...
Installed Go: ` + devel + ` (/usr/local/go, mode: archive)
Requested Go: go1.27.5 (linux/amd64)
Artifact:     go1.27.5.linux-amd64.tar.gz (67.5 MiB)

The unrecognized Go (` + devel + `) can be replaced with go1.27.5.
`,
		},
		{
			name: "unrecognized",
			inv:  invocation{args: []string{"check"}, goos: "linux", local: installed("linux", "/usr/local/go", devel, detect.ModeArchive)},
			want: `Checking official Go releases...
Installed Go: ` + devel + ` (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)

The installed Go (` + devel + `) is not a release that go-up recognizes; to replace it, choose a version with --go-version.
`,
		},
		{
			name: "version that cannot be read",
			inv:  invocation{args: []string{"check"}, goos: "linux", local: unreadable},
			want: `Checking official Go releases...
Installed Go: unknown version (/home/u/bin/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)

The installed Go (unknown version) is not a release that go-up recognizes; to replace it, choose a version with --go-version.
`,
		},
		{
			name: "Homebrew",
			inv:  invocation{args: []string{"check"}, goarch: "arm64", local: managed("darwin", brewDir, "go1.26.0", "brew"), command: "brew upgrade go"},
			want: `Checking official Go releases...
Installed Go: go1.26.0 (` + brewDir + `, managed by brew)
Latest Go:    go1.27.5 (darwin/arm64)

Go go1.27.5 is available.
Go on this system is managed by brew, and go-up does not install over it. To get Go go1.27.5, run:
  brew upgrade go
`,
		},
		{
			name: "Homebrew versioned formula in Spanish",
			inv:  invocation{args: []string{"check", "-l", "es-419"}, local: managed("darwin", brewDir, "go1.26.0", "brew")},
			want: `Consultando las versiones oficiales de Go...
Go instalado:   go1.26.0 (` + brewDir + `, administrado por brew)
Última versión: go1.27.5 (darwin/amd64)

Go go1.27.5 está disponible.
Go está administrado por brew en este sistema y go-up no instala sobre él; use brew para cambiarlo.
`,
		},
		{
			name: "managed and up to date",
			inv:  invocation{args: []string{"check"}, local: managed("darwin", brewDir, "go1.27.5", "brew"), command: "brew upgrade go"},
			want: `Checking official Go releases...
Installed Go: go1.27.5 (` + brewDir + `, managed by brew)
Latest Go:    go1.27.5 (darwin/amd64)

Go is up to date.
`,
		},
		{
			name: "managed development build",
			inv:  invocation{args: []string{"check"}, goos: "linux", local: managed("linux", "/home/u/sdk/gotip", devel, "golang.org/dl")},
			want: `Checking official Go releases...
Installed Go: ` + devel + ` (/home/u/sdk/gotip, managed by golang.org/dl)
Latest Go:    go1.27.5 (linux/amd64)

The installed Go (` + devel + `) is not a release that go-up recognizes.
Go on this system is managed by golang.org/dl, and go-up does not install over it; use golang.org/dl to change it.
`,
		},
		{
			name: "--goroot without a Go",
			inv:  invocation{args: []string{"check", "--goroot", "/opt/go"}, goos: "linux", local: managed("linux", asdfDir, "go1.26.0", "asdf")},
			want: `Checking official Go releases...
No Go installation was found in /opt/go.
Latest Go: go1.27.5 (linux/amd64)

Go go1.27.5 is available.
Go on this system is managed by asdf, and go-up does not install over it; use asdf to change it.
`,
		},
		{
			name: "--goroot without a Go, unmanaged",
			inv:  invocation{args: []string{"check", "--goroot", "/opt/go"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)},
			want: `Checking official Go releases...
No Go installation was found in /opt/go.
Latest Go: go1.27.5 (linux/amd64)
Mode:      archive (go1.27.5.linux-amd64.tar.gz, 67.5 MiB)

Go go1.27.5 can be installed.
`,
		},
		{
			name: "newer than the latest release",
			inv:  invocation{args: []string{"check", "--exit-code"}, goos: "linux", local: installed("linux", "/usr/local/go", "go1.28rc1", detect.ModeArchive)},
			want: `Checking official Go releases...
Installed Go: go1.28rc1 (/usr/local/go, mode: archive)
Latest Go:    go1.27.5 (linux/amd64)

The installed Go (go1.28rc1) is newer than the latest release (go1.27.5); no change is needed.
`,
		},
		{
			name: "newer than the latest release in Spanish",
			inv:  invocation{args: []string{"check", "-l", "es"}, local: managed("darwin", brewDir, "go1.28rc1", "brew"), command: "brew upgrade go"},
			want: `Consultando las versiones oficiales de Go...
Go instalado:   go1.28rc1 (` + brewDir + `, administrado por brew)
Última versión: go1.27.5 (darwin/amd64)

El Go instalado (go1.28rc1) es más reciente que la última versión (go1.27.5); no se requiere ningún cambio.
`,
		},
		{
			name: "managed downgrade",
			inv:  invocation{args: []string{"check", "--go-version", "1.26.9"}, local: managed("darwin", brewDir, "go1.27.5", "brew"), command: "brew upgrade go"},
			want: `Checking official Go releases...
Installed Go: go1.27.5 (` + brewDir + `, managed by brew)
Requested Go: go1.26.9 (darwin/amd64)

Go go1.26.9 was requested; the installed Go is go1.27.5.
Go on this system is managed by brew, and go-up does not install over it; use brew to change it.
`,
		},
		{
			name: "managed replacement in Spanish",
			inv: invocation{args: []string{"check", "--go-version", "1.26.9", "-l", "es"}, goos: "linux",
				local: managed("linux", asdfDir, devel, "asdf"), command: "asdf install golang <version> && asdf set -u golang <version>"},
			want: `Consultando las versiones oficiales de Go...
Go instalado:       ` + devel + ` (` + asdfDir + `, administrado por asdf)
Versión solicitada: go1.26.9 (linux/amd64)

Se solicitó Go go1.26.9; el Go instalado es ` + devel + `.
Go está administrado por asdf en este sistema y go-up no instala sobre él. Para obtener Go go1.26.9, ejecute:
  asdf install golang 1.26.9 && asdf set -u golang 1.26.9
`,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := tc.inv.run(t)
			if code != tc.code || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want %d and nothing", code, stderr, tc.code)
			}
			if stdout != tc.want {
				t.Errorf("stdout:\n%s\nwant:\n%s", stdout, tc.want)
			}
		})
	}
}

// TestCheckCommandAndFlag runs go-up check and go-up --check, which are the same.
func TestCheckCommandAndFlag(t *testing.T) {
	t.Parallel()

	local := installed("linux", "/usr/local/go", "go1.27.0", detect.ModeArchive)
	for _, asJSON := range []bool{false, true} {
		command, flag := []string{"check", "-m", "archive"}, []string{"-c", "--mode", "archive"}
		if asJSON {
			command, flag = append(command, "--json"), append(flag, "--json")
		}
		_, fromCommand, _ := invocation{args: command, goos: "linux", local: local}.run(t)
		_, fromFlag, _ := invocation{args: flag, goos: "linux", local: local}.run(t)
		if fromCommand != fromFlag || fromCommand == "" {
			t.Errorf("check wrote %q, --check wrote %q; want the same report", fromCommand, fromFlag)
		}
	}
}

func TestCheckErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		inv  invocation
		code string
		want string
	}{
		{
			name: "requested version that is not published",
			inv:  invocation{args: []string{"check", "--go-version", "1.99.0"}},
			code: "version_not_found", want: "The requested Go version is not published on go.dev: go1.99.0",
		},
		{
			name: "no file for this system",
			inv:  invocation{args: []string{"check"}, goos: "linux", goarch: "riscv64"},
			code: "artifact_not_found", want: "No official Go file is available for this system and installation mode: go1.27.5 has no archive for linux/riscv64",
		},
		{
			name: "network failure",
			inv:  invocation{args: []string{"check"}, feed: feed{err: errors.New("dial tcp: no route to host")}},
			code: "network", want: "Could not reach go.dev or download the file: ",
		},
		{
			// go.dev is not queried: the request fails offline.
			name: "archive mode over the macOS package",
			inv: invocation{args: []string{"check", "--mode=archive"}, local: installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller),
				feed: feed{err: errors.New("offline")}},
			code: "unsupported_mode", want: "/usr/local/go belongs to the official installer (.pkg or .msi)",
		},
		{
			name: "--goroot of the Windows MSI",
			inv: invocation{args: []string{"check", "--goroot", `C:\Program Files\Go`}, goos: "windows", feed: feed{err: errors.New("offline")},
				targets: map[string]detect.Result{`C:\Program Files\Go`: installed("windows", `C:\Program Files\Go`, "go1.27.0", detect.ModeInstaller)}},
			code: "unsupported_mode", want: `C:\Program Files\Go belongs to the official installer (.pkg or .msi)`,
		},
		{
			name: "archive mode over the package in Spanish",
			inv:  invocation{args: []string{"check", "-m", "archive", "-l", "es"}, local: installed("darwin", "/usr/local/go", "go1.27.0", detect.ModeInstaller)},
			code: "unsupported_mode", want: "/usr/local/go pertenece al instalador oficial (.pkg o .msi)",
		},
	}

	for _, tc := range tests {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%v", tc.name, asJSON), func(t *testing.T) {
				t.Parallel()
				inv := tc.inv
				if asJSON {
					inv.args = append(slices.Clone(inv.args), "--json")
				}
				code, stdout, stderr := inv.run(t)
				if code != ExitError {
					t.Fatalf("exit code = %d, want 1 (stdout %q, stderr %q)", code, stdout, stderr)
				}
				if !asJSON {
					if !strings.Contains(stderr, tc.want) {
						t.Errorf("stderr = %q, want %q", stderr, tc.want)
					}
					return
				}
				var doc errorDoc
				decodeOne(t, stdout, &doc)
				if doc.Status != "error" || doc.Code != tc.code || !strings.Contains(doc.Message, tc.want) || stderr != "" {
					t.Errorf("document = %+v, stderr = %q; want code %q and message %q", doc, stderr, tc.code, tc.want)
				}
			})
		}
	}
}

func TestCheckInterrupted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		inv  invocation
		// signal cancels the run while go.dev is queried.
		signal bool
	}{
		{name: "detection", inv: invocation{args: []string{"check", "--json"}, detectErr: context.Canceled}},
		{name: "--goroot inspection", inv: invocation{args: []string{"check", "--json", "--goroot", "/opt/go"}, inspectErr: context.Canceled}},
		{name: "query", inv: invocation{args: []string{"check", "--json"}}, signal: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.signal {
				tc.inv.feed = cancelling{cancel: cancel}
			}
			code, stdout, stderr := tc.inv.runContext(t, ctx)
			var doc errorDoc
			decodeOne(t, stdout, &doc)
			if code != ExitError || doc.Code != "interrupted" || stderr != "" {
				t.Errorf("exit code = %d, document = %+v, stderr = %q; want interrupted", code, doc, stderr)
			}
		})
	}
}

// cancelling cancels the run when go.dev is queried, as a signal does.
type cancelling struct{ cancel context.CancelFunc }

func (c cancelling) RoundTrip(r *http.Request) (*http.Response, error) {
	c.cancel()
	return nil, r.Context().Err()
}

func TestCheckWarnings(t *testing.T) {
	t.Parallel()

	envConflict := installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)
	envConflict.Warnings = []detect.Warning{{Code: detect.WarnGOROOTEnvConflict, Detail: "/other/go"}}
	queryFailed := detect.Warning{Code: detect.WarnOwnershipQueryFailed, Detail: "rpm -qf /opt/go: database locked"}
	target := installed("linux", "/opt/go", "go1.27.0", detect.ModeArchive)
	target.Warnings = []detect.Warning{queryFailed, {Code: detect.WarnNoVersionFile, Detail: "/opt/go"}}
	active := installed("linux", "/usr/local/go", "go1.27.5", detect.ModeArchive)
	active.Warnings = []detect.Warning{{Code: detect.WarnGOROOTEnvConflict, Detail: "/other/go"}, queryFailed}

	sudo := "Warning: go-up is running as root through sudo, so it inspects root's PATH and environment instead of yours."
	tests := []struct {
		name string
		inv  invocation
		want []string
	}{
		{
			name: "detection",
			inv:  invocation{args: []string{"check"}, goos: "linux", local: envConflict},
			want: []string{"Warning: The GOROOT environment variable (/other/go) names another Go than the one detected; go-up does not use it."},
		},
		{
			name: "detection in Spanish",
			inv:  invocation{args: []string{"check", "-l", "es"}, goos: "linux", local: envConflict},
			want: []string{"Advertencia: La variable de entorno GOROOT (/other/go) indica un Go distinto del detectado; go-up no la usa."},
		},
		{
			name: "active Go and --goroot, each once",
			inv:  invocation{args: []string{"check", "--goroot=/opt/go"}, goos: "linux", local: active, targets: map[string]detect.Result{"/opt/go": target}},
			want: []string{
				"Warning: The GOROOT environment variable (/other/go)",
				"Warning: Could not check whether a package manager owns Go: rpm -qf /opt/go: database locked",
				"Warning: /opt/go has no VERSION file, so it may not be a Go installation.",
			},
		},
		{
			name: "sudo",
			inv:  invocation{args: []string{"check"}, goos: "linux", env: map[string]string{"SUDO_USER": "u"}, elevated: true},
			want: []string{sudo},
		},
		{
			name: "sudo on macOS",
			inv:  invocation{args: []string{"check"}, env: map[string]string{"SUDO_USER": "u"}, elevated: true},
			want: []string{sudo},
		},
		{
			name: "root without sudo",
			inv:  invocation{args: []string{"check"}, goos: "linux", elevated: true},
		},
		{
			name: "sudo to another user",
			inv:  invocation{args: []string{"check"}, goos: "linux", env: map[string]string{"SUDO_USER": "u"}},
		},
		{
			name: "elevated Windows",
			inv:  invocation{args: []string{"check"}, goos: "windows", env: map[string]string{"SUDO_USER": "u"}, elevated: true},
		},
	}

	for _, tc := range tests {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%v", tc.name, asJSON), func(t *testing.T) {
				t.Parallel()
				inv := tc.inv
				if asJSON {
					inv.args = append(slices.Clone(inv.args), "--json")
				}
				code, stdout, stderr := inv.run(t)
				if code != ExitOK {
					t.Fatalf("exit code = %d, stderr = %q", code, stderr)
				}
				var lines []string
				for line := range strings.Lines(stderr) {
					lines = append(lines, strings.TrimSuffix(line, "\n"))
				}
				if len(lines) != len(tc.want) {
					t.Fatalf("stderr = %q, want %d lines", stderr, len(tc.want))
				}
				for i, want := range tc.want {
					if !strings.HasPrefix(lines[i], want) {
						t.Errorf("stderr line %d = %q, want %q", i, lines[i], want)
					}
				}
				if asJSON {
					var doc checkDoc
					decodeOne(t, stdout, &doc)
				} else if strings.Contains(stdout, "Warning") || strings.Contains(stdout, "Advertencia") {
					t.Errorf("stdout = %q, want no warning", stdout)
				}
			})
		}
	}
}

// TestDetectionWarningMessages checks that every warning of detection has a message.
func TestDetectionWarningMessages(t *testing.T) {
	t.Parallel()

	codes := []detect.WarningCode{
		detect.WarnGOROOTEnvConflict, detect.WarnGOROOTUnresolved, detect.WarnVersionUnreadable, detect.WarnNoVersionFile,
		detect.WarnInstallerQueryFailed, detect.WarnOwnershipQueryFailed, detect.WarnInstallerLocationMissing,
	}
	for _, lang := range []string{"en", "es-419"} {
		local := installed("windows", `C:\go`, "go1.27.5", detect.ModeArchive)
		for _, code := range codes {
			local.Warnings = append(local.Warnings, detect.Warning{Code: code, Detail: "DETAIL"})
		}
		_, _, stderr := invocation{args: []string{"check", "-l", lang}, goos: "windows", local: local}.run(t)
		if got := strings.Count(stderr, "DETAIL"); got != len(codes) || strings.Contains(stderr, "not found") {
			t.Errorf("%s: stderr = %q, want one message for each of %d warnings", lang, stderr, len(codes))
		}
	}
}

// TestCheckGuard runs the guard of the installation (install.GuardGOROOT) on the GOROOT given
// with --goroot, before go.dev is queried: the feed fails if it is.
func TestCheckGuard(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	goExe := "go"
	if runtime.GOOS == "windows" {
		goExe = "go.exe"
	}
	// tree creates the files of a GOROOT below dir; a name ending in / is a directory.
	tree := func(name string, files map[string]string) string {
		root := filepath.Join(dir, name)
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		for file, content := range files {
			p := filepath.Join(root, filepath.FromSlash(file))
			if strings.HasSuffix(file, "/") {
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				continue
			}
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return root
	}
	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	offline := feed{err: errors.New("offline")}

	const unsafe = "The target directory must be absent, empty or a Go installation: "
	refused := []struct {
		name, goroot, reason string
		// code is unsafe_goroot, with the message unsafe, unless set.
		code, message string
	}{
		{name: "filesystem root", goroot: string(filepath.Separator), reason: "it is a filesystem root"},
		{name: "home directory", goroot: home, reason: "it is the home directory"},
		{name: "regular file", goroot: file, reason: "it is not a directory"},
		{name: "directory that is not a Go root", goroot: tree("notes", map[string]string{"readme": "notes"}), reason: "VERSION: it does not exist"},
		{name: "source checkout", goroot: tree("src", map[string]string{".git/": "", "VERSION": "go1.27.5\n", "bin/" + goExe: "go"}), reason: "it is a source checkout"},
		{name: "VERSION that is not a Go release", goroot: tree("other", map[string]string{"VERSION": "1.0\n", "bin/" + goExe: "go"}), reason: "its VERSION file does not start with a go version"},
		{
			// As for the installation, a path that cannot be resolved is not reported as unsafe.
			name: "absent directory without a parent", goroot: filepath.Join(dir, "missing", "go"), reason: "locate the parent directory of",
			code: "install_failed", message: "The installation failed: ",
		},
	}
	for _, tc := range refused {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/json=%v", tc.name, asJSON), func(t *testing.T) {
				t.Parallel()
				inv := invocation{args: []string{"check", "--goroot", tc.goroot}, guard: install.GuardGOROOT, feed: offline}
				if asJSON {
					inv.args = append(inv.args, "--json")
				}
				code, stdout, stderr := inv.run(t)
				if code != ExitError {
					t.Fatalf("exit code = %d, want 1 (stdout %q, stderr %q)", code, stdout, stderr)
				}
				wantCode, want := cmp.Or(tc.code, "unsafe_goroot"), cmp.Or(tc.message, unsafe)
				if !asJSON {
					if stdout != "" || !strings.HasPrefix(stderr, want) || !strings.Contains(stderr, tc.reason) {
						t.Errorf("stdout = %q, stderr = %q; want nothing and %q with %q", stdout, stderr, want, tc.reason)
					}
					return
				}
				var doc errorDoc
				decodeOne(t, stdout, &doc)
				if doc.Code != wantCode || !strings.HasPrefix(doc.Message, want) || !strings.Contains(doc.Message, tc.reason) || stderr != "" {
					t.Errorf("document = %+v, stderr = %q; want %s with %q", doc, stderr, wantCode, tc.reason)
				}
			})
		}
	}

	accepted := []struct {
		name   string
		inv    invocation
		action string
	}{
		{name: "absent directory", inv: invocation{args: []string{"check", "--json", "--goroot", filepath.Join(dir, "go")}}, action: "install"},
		{name: "empty directory", inv: invocation{args: []string{"check", "--json", "--goroot", tree("empty", nil)}}, action: "install"},
		{name: "Go root", inv: invocation{args: []string{"check", "--json", "--goroot", tree("goroot", map[string]string{"VERSION": "go1.26.0\n", "bin/" + goExe: "go"})}}, action: "install"},
		{
			// Nothing is installed into a manager's tree, so its guard is the manager's.
			name: "manager's tree", action: "upgrade",
			inv: invocation{args: []string{"check", "--json", "--goroot", file}, targets: map[string]detect.Result{file: managed("darwin", file, "go1.26.0", "asdf")}},
		},
		{
			// Only the installation guards the GOROOT that an archive replaces.
			name: "no --goroot", action: "install",
			inv: invocation{args: []string{"check", "--json"}, goos: "linux", guard: func(path, _ string) (string, install.GOROOTState, error) {
				return "", 0, fmt.Errorf("%w: %s: refused", install.ErrUnsafeGOROOT, path)
			}},
		},
	}
	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			inv := tc.inv
			if inv.guard == nil {
				inv.guard = install.GuardGOROOT
			}
			code, stdout, stderr := inv.run(t)
			if code != ExitOK || stderr != "" {
				t.Fatalf("exit code = %d, stderr = %q; want 0 and nothing", code, stderr)
			}
			var doc checkDoc
			decodeOne(t, stdout, &doc)
			if doc.Action != tc.action {
				t.Errorf("action = %q, want %q", doc.Action, tc.action)
			}
		})
	}
}
