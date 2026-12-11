package cli

import (
	"cmp"
	"fmt"
	"io"
	"runtime"
	"runtime/debug"
)

// The version of go-up, its commit and the date of that commit. A release sets them at link time:
//
//	-ldflags "-X github.com/odinnordico/go-up/internal/cli.version=v1.0.0
//	          -X github.com/odinnordico/go-up/internal/cli.commit=4f2c9e1d7b3a5c8e0f6d2b9a1c4e7f3a8d5b0c6e
//	          -X github.com/odinnordico/go-up/internal/cli.date=2026-12-08T00:00:00Z"
//
// A build without them reports what the Go toolchain recorded: the module version, and the
// vcs.revision and vcs.time stamps, which it records only when it builds inside a
// version-control checkout. go install module@version builds from a module zip, which has
// none, so such a build reports the version alone.
var (
	version string
	commit  string
	date    string
)

// develVersion is the version of a build that has none, as the Go toolchain names it.
const develVersion = "(devel)"

// buildInfo is what go-up version reports (CLI.md §5.4). Commit and Date are empty when
// unknown.
type buildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	Date      string `json:"date"`
	GoVersion string `json:"go_version"`
	OS        string `json:"os"`
	Arch      string `json:"arch"`
}

// readMetadata completes the values set at link time, each on its own, with the build
// information that read returns, normally debug.ReadBuildInfo.
func readMetadata(linked buildInfo, read func() (*debug.BuildInfo, bool)) buildInfo {
	info := linked
	info.GoVersion, info.OS, info.Arch = runtime.Version(), runtime.GOOS, runtime.GOARCH
	if bi, ok := read(); ok {
		info.Version = cmp.Or(info.Version, bi.Main.Version)
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				info.Commit = cmp.Or(info.Commit, s.Value)
			case "vcs.time":
				info.Date = cmp.Or(info.Date, s.Value)
			}
		}
	}
	info.Version = cmp.Or(info.Version, develVersion)
	return info
}

// printVersion writes the version of go-up to w, as text or as JSON.
func (a *app) printVersion(w io.Writer, asJSON bool) error {
	info := readMetadata(buildInfo{Version: version, Commit: commit, Date: date}, a.sys.readBuildInfo)
	if asJSON {
		return writeJSON(w, info)
	}
	unknown := a.text("version.unknown")
	_, err := fmt.Fprintln(w, a.msg("version.text", map[string]string{
		"Version":   info.Version,
		"Commit":    cmp.Or(info.Commit, unknown),
		"Date":      cmp.Or(info.Date, unknown),
		"GoVersion": info.GoVersion,
		"OS":        info.OS,
		"Arch":      info.Arch,
	}))
	return err
}
