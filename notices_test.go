package main

import (
	"bytes"
	"flag"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// noticesFile holds the licenses of the modules that the go-up binaries contain. Release
// archives and packages ship it next to LICENSE.
const noticesFile = "THIRD_PARTY_NOTICES.txt"

var updateNotices = flag.Bool("update-notices", false, "rewrite "+noticesFile+" from the module cache")

// releaseTargets are the platforms that .goreleaser.yaml builds for. A module linked into any
// of them is listed.
var releaseTargets = []struct{ goos, goarch string }{
	{"linux", "amd64"}, {"linux", "arm64"},
	{"darwin", "amd64"}, {"darwin", "arm64"},
	{"windows", "amd64"}, {"windows", "arm64"},
}

// TestThirdPartyNotices fails when noticesFile does not hold, in full, the license files of
// the Go standard library and of every module linked into a release binary, as go-up's
// dependencies are now. After changing them, run:
//
//	go test -run TestThirdPartyNotices -update-notices .
//
// It skips when this machine cannot compute the notices: when the Go installation has no
// license file, as some distribution packages of Go keep it elsewhere, or when go list cannot
// resolve the modules, as with an incomplete module cache offline. With the CI environment
// variable set, it fails instead.
func TestThirdPartyNotices(t *testing.T) {
	// go test puts the go command that runs it first in PATH.
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Fatal("go env GOROOT:", err)
	}
	// Every binary links the standard library and the runtime. They are listed without the Go
	// version, so that a new Go release does not change the file; their license does not.
	std := linkedModule{path: "Go standard library and runtime", dir: strings.TrimSpace(string(goroot))}
	if files, err := licenseFiles(std.dir); err != nil || len(files) == 0 {
		unavailable(t, fmt.Sprintf("the Go installation in %s has no license file", std.dir))
	}

	modules := map[string]linkedModule{}
	for _, target := range releaseTargets {
		cmd := exec.Command("go", "list", "-deps",
			"-f", "{{with .Module}}{{if not .Main}}{{.Path}}\t{{.Version}}\t{{.Dir}}{{end}}{{end}}", ".")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS="+target.goos, "GOARCH="+target.goarch, "GOFLAGS=-mod=readonly")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			unavailable(t, fmt.Sprintf("go list cannot resolve the modules for %s/%s: %v\n%s", target.goos, target.goarch, err, stderr.Bytes()))
		}
		for line := range strings.Lines(string(out)) {
			fields := strings.Split(strings.TrimRight(line, "\r\n"), "\t")
			if len(fields) != 3 || fields[0] == "" {
				continue
			}
			modules[fields[0]] = linkedModule{path: fields[0], version: fields[1], dir: fields[2]}
		}
	}
	if len(modules) == 0 {
		t.Fatal("go list reported no dependency at all")
	}

	want, err := renderNotices(append([]linkedModule{std}, slices.SortedFunc(maps.Values(modules),
		func(a, b linkedModule) int { return strings.Compare(a.path, b.path) })...))
	if err != nil {
		t.Fatal(err)
	}
	if *updateNotices {
		if err := os.WriteFile(noticesFile, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(noticesFile)
	if err != nil {
		t.Fatalf("%v; run go test -run TestThirdPartyNotices -update-notices .", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s is out of date with the dependencies; run go test -run TestThirdPartyNotices -update-notices .", noticesFile)
	}
}

// unavailable ends the test when this machine cannot compute the notices: it skips, unless the
// CI environment variable is set, where the notices must be checked.
func unavailable(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("CI") != "" {
		t.Fatal(reason)
	}
	t.Skip(reason + "; with CI set, this is a failure")
}

// TestThirdPartyNoticesUnavailable runs TestThirdPartyNotices in a child process on a machine
// made unable to compute the notices, with and without CI.
func TestThirdPartyNoticesUnavailable(t *testing.T) {
	tests := []struct {
		name   string
		env    func(t *testing.T) []string
		ci     string
		want   string // the result line
		reason string
		failed bool
	}{
		{
			name:   "Go without license files",
			env:    func(t *testing.T) []string { return []string{"GOROOT=" + t.TempDir()} },
			want:   "--- SKIP: TestThirdPartyNotices",
			reason: "has no license file",
		},
		{
			name:   "Go without license files in CI",
			env:    func(t *testing.T) []string { return []string{"GOROOT=" + t.TempDir()} },
			ci:     "true",
			want:   "--- FAIL: TestThirdPartyNotices",
			reason: "has no license file",
			failed: true,
		},
		{
			name:   "modules that cannot be resolved",
			env:    func(t *testing.T) []string { return []string{"GOMODCACHE=" + t.TempDir(), "GOPROXY=off"} },
			want:   "--- SKIP: TestThirdPartyNotices",
			reason: "go list cannot resolve the modules",
		},
		{
			name:   "modules that cannot be resolved in CI",
			env:    func(t *testing.T) []string { return []string{"GOMODCACHE=" + t.TempDir(), "GOPROXY=off"} },
			ci:     "true",
			want:   "--- FAIL: TestThirdPartyNotices",
			reason: "go list cannot resolve the modules",
			failed: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(os.Args[0], "-test.run=^TestThirdPartyNotices$", "-test.v")
			cmd.Env = append(append(os.Environ(), tc.env(t)...), "CI="+tc.ci)
			out, err := cmd.CombinedOutput()
			if failed := err != nil; failed != tc.failed {
				t.Fatalf("child failed = %t (%v), want %t; output:\n%s", failed, err, tc.failed, out)
			}
			for _, want := range []string{tc.want, tc.reason} {
				if !bytes.Contains(out, []byte(want)) {
					t.Fatalf("child output does not contain %q:\n%s", want, out)
				}
			}
		})
	}
}

// linkedModule is a module whose packages a release binary contains.
type linkedModule struct {
	path, version, dir string
}

// licensePrefixes are the beginnings of the names of the files, at the root of a module, that
// hold its license or what its license asks to be shipped with it.
var licensePrefixes = []string{"COPYING", "COPYLEFT", "COPYRIGHT", "LEGAL", "LICENCE", "LICENSE", "NOTICE", "PATENTS"}

// licenseExts are the extensions that such files may have, so that source files such as
// license.go or scripts such as LICENSE.sh are not taken for them.
var licenseExts = []string{"", ".MD", ".RST", ".TXT"}

// licenseFiles returns the names of the license files at the root of dir, sorted.
func licenseFiles(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []string
	for _, e := range entries {
		name := strings.ToUpper(e.Name())
		if e.Type().IsRegular() && slices.Contains(licenseExts, filepath.Ext(name)) &&
			slices.ContainsFunc(licensePrefixes, func(p string) bool { return strings.HasPrefix(name, p) }) {
			files = append(files, e.Name())
		}
	}
	return files, nil
}

func TestLicenseFiles(t *testing.T) {
	tests := []struct {
		name string
		dir  bool
		want bool
	}{
		{name: "LICENSE", want: true},
		{name: "LICENSE.txt", want: true},
		{name: "license.md", want: true},
		{name: "LICENSE-MIT", want: true},
		{name: "LICENCE", want: true},
		{name: "COPYING", want: true},
		{name: "COPYLEFT", want: true},
		{name: "COPYRIGHT.rst", want: true},
		{name: "LEGAL", want: true},
		{name: "NOTICE", want: true},
		{name: "PATENTS", want: true},
		{name: "license.go"},
		{name: "LICENSE.sh"},
		{name: "notice_test.go"},
		{name: "README.md"},
		{name: "LICENSES", dir: true},
	}

	root := t.TempDir()
	var want []string
	for _, tc := range tests {
		path := filepath.Join(root, tc.name)
		var err error
		if tc.dir {
			err = os.Mkdir(path, 0o755)
		} else {
			err = os.WriteFile(path, []byte("text"), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
		if tc.want {
			want = append(want, tc.name)
		}
	}
	slices.Sort(want)

	got, err := licenseFiles(root)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("licenseFiles = %q, want %q", got, want)
	}
	if _, err := licenseFiles(filepath.Join(root, "missing")); err == nil {
		t.Error("licenseFiles of a missing directory succeeded")
	}
}

// renderNotices returns the notices of modules, in their order: for each module, the full text
// of every license file at its root, with line endings made "\n".
func renderNotices(modules []linkedModule) ([]byte, error) {
	rule := strings.Repeat("=", 80)
	var b bytes.Buffer
	b.WriteString("Third-party notices for go-up\n\n" +
		"go-up is licensed under the Apache License, Version 2.0 (see LICENSE). Its binaries\n" +
		"also contain the following code, each part under its own license, reproduced in full.\n")
	for _, m := range modules {
		files, err := licenseFiles(m.dir)
		if err != nil {
			return nil, fmt.Errorf("read the module %s: %w", m.path, err)
		}
		if len(files) == 0 {
			return nil, fmt.Errorf("%s has no license file in %s", m.path, m.dir)
		}
		fmt.Fprintf(&b, "\n%s\n%s\n%s\n", rule, strings.TrimSpace(m.path+" "+m.version), rule)
		for _, name := range files {
			text, err := os.ReadFile(filepath.Join(m.dir, name))
			if err != nil {
				return nil, fmt.Errorf("read the license of %s: %w", m.path, err)
			}
			text = bytes.ReplaceAll(text, []byte("\r\n"), []byte("\n"))
			fmt.Fprintf(&b, "\n--- %s ---\n\n%s\n", name, bytes.TrimRight(text, "\n"))
		}
	}
	return b.Bytes(), nil
}
