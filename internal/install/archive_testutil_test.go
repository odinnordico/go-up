package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// archiveKind is the type of an entry of a test archive.
type archiveKind int

const (
	archiveReg archiveKind = iota
	archiveDir
	archiveSymlink
	archiveHardlink
	archiveChar
	archiveBlock
	archiveFifo
	archiveGlobal // a PAX global header; tar only
)

// archiveEntry describes one entry of a test archive.
type archiveEntry struct {
	name string
	kind archiveKind
	body string
	mode int64 // 0 picks 0644 for files and 0755 for directories
}

// archiveGoName is the name of the go command on the system the tests run on.
var archiveGoName = map[bool]string{true: "go.exe", false: "go"}[runtime.GOOS == "windows"]

// archiveGoEntries is a minimal Go distribution for the given version, with some
// directories listed and others implied by their files, as in the official archives.
func archiveGoEntries(version string) []archiveEntry {
	return []archiveEntry{
		{name: "go/", kind: archiveDir},
		{name: "go/VERSION", body: version + "\ntime 2026-01-01T00:00:00Z\n"},
		{name: "go/bin/" + archiveGoName, body: "go " + version, mode: 0o755},
		{name: "go/src/main.go", body: "package main\n"},
		{name: "go/pkg/tool/vet", body: "vet " + version, mode: 0o755},
	}
}

// archiveTarGz packs entries into a .tar.gz.
func archiveTarGz(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(zw)
	for _, e := range entries {
		h := &tar.Header{Name: e.name, Mode: e.mode, Format: tar.FormatPAX}
		switch e.kind {
		case archiveReg:
			h.Typeflag, h.Size = tar.TypeReg, int64(len(e.body))
			if h.Mode == 0 {
				h.Mode = 0o644
			}
		case archiveDir:
			h.Typeflag = tar.TypeDir
			if h.Mode == 0 {
				h.Mode = 0o755
			}
		case archiveSymlink:
			h.Typeflag, h.Linkname, h.Mode = tar.TypeSymlink, "/etc/passwd", 0o777
		case archiveHardlink:
			h.Typeflag, h.Linkname, h.Mode = tar.TypeLink, "go/VERSION", 0o644
		case archiveChar:
			h.Typeflag, h.Devmajor, h.Devminor, h.Mode = tar.TypeChar, 1, 3, 0o666
		case archiveBlock:
			h.Typeflag, h.Devmajor, h.Devminor, h.Mode = tar.TypeBlock, 7, 0, 0o660
		case archiveFifo:
			h.Typeflag, h.Mode = tar.TypeFifo, 0o644
		case archiveGlobal:
			h.Typeflag, h.PAXRecords = tar.TypeXGlobalHeader, map[string]string{"comment": "test"}
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatalf("write tar header %q: %v", e.name, err)
		}
		if e.kind == archiveReg {
			if _, err := tw.Write([]byte(e.body)); err != nil {
				t.Fatalf("write tar body %q: %v", e.name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	return buf.Bytes()
}

// archiveZip packs entries into a .zip. Hard links and global headers do not exist in zip
// and are not supported here.
func archiveZip(t *testing.T, entries []archiveEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		perm := fs.FileMode(e.mode)
		switch e.kind {
		case archiveReg:
			if perm == 0 {
				perm = 0o644
			}
			h.SetMode(perm)
		case archiveDir:
			if perm == 0 {
				perm = 0o755
			}
			h.SetMode(fs.ModeDir | perm)
		case archiveSymlink:
			h.SetMode(fs.ModeSymlink | 0o777)
		case archiveChar:
			h.SetMode(fs.ModeDevice | fs.ModeCharDevice | 0o666)
		case archiveBlock:
			h.SetMode(fs.ModeDevice | 0o660)
		case archiveFifo:
			h.SetMode(fs.ModeNamedPipe | 0o644)
		default:
			t.Fatalf("zip does not support entry kind %d", e.kind)
		}
		w, err := zw.CreateHeader(h)
		if err != nil {
			t.Fatalf("create zip entry %q: %v", e.name, err)
		}
		body := e.body
		if e.kind == archiveSymlink {
			body = "/etc/passwd"
		}
		if e.kind == archiveReg || e.kind == archiveSymlink {
			if _, err := w.Write([]byte(body)); err != nil {
				t.Fatalf("write zip entry %q: %v", e.name, err)
			}
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("close zip: %v", err)
	}
	return buf.Bytes()
}

// archiveFormats runs fn for the tar.gz and the zip form of entries, so that the rules every
// format must follow are tested once for both.
func archiveFormats(t *testing.T, entries []archiveEntry, fn func(t *testing.T, format ArchiveFormat, data []byte)) {
	t.Helper()
	t.Run("tar.gz", func(t *testing.T) { fn(t, ArchiveFormatTarGz, archiveTarGz(t, entries)) })
	t.Run("zip", func(t *testing.T) { fn(t, ArchiveFormatZip, archiveZip(t, entries)) })
}

// archiveFixture is a directory layout for one installation test:
//
//	base/canary.txt   something outside the installation that must never change
//	base/home         the user's home directory
//	base/work/go      the target GOROOT, whose parent holds staging and backups
type archiveFixture struct {
	base   string
	home   string
	parent string
	goroot string
}

func newArchiveFixture(t *testing.T) *archiveFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatalf("resolve temporary directory: %v", err)
	}
	f := &archiveFixture{
		base:   base,
		home:   filepath.Join(base, "home"),
		parent: filepath.Join(base, "work"),
	}
	f.goroot = filepath.Join(f.parent, "go")
	for _, dir := range []string{f.home, f.parent} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	archiveWrite(t, filepath.Join(base, "canary.txt"), "canary", 0o644)
	return f
}

// installer returns an installer whose home directory is the fixture's.
func (f *archiveFixture) installer() *archiveInstaller {
	i := newArchiveInstaller()
	i.homeDir = func() (string, error) { return f.home, nil }
	// Whoever runs the tests, the installation is by an ordinary user.
	i.euid = func() int { return 1000 }
	// Nothing is flushed system-wide or tried twice unless a test says so, whatever the system.
	i.syncDisks = func() {}
	i.attempts = 1
	i.sleep = func(time.Duration) {}
	return i
}

// artifact writes data to a file outside the fixture and returns its path.
func (f *archiveFixture) artifact(t *testing.T, data []byte) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "go.archive")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// options returns the options to install the archive at artifact as version.
func (f *archiveFixture) options(artifact string, format ArchiveFormat, version string) ArchiveOptions {
	return ArchiveOptions{
		Artifact:     artifact,
		Format:       format,
		GOROOT:       f.goroot,
		Version:      version,
		RunGoVersion: archiveReports(version),
	}
}

// writeGoRoot creates a recognized Go root at dir, with a stale file that a new tree must not
// inherit.
func (f *archiveFixture) writeGoRoot(t *testing.T, dir, version string) {
	t.Helper()
	archiveWrite(t, filepath.Join(dir, "VERSION"), version+"\n", 0o644)
	archiveWrite(t, filepath.Join(dir, "bin", archiveGoName), "go "+version, 0o755)
	archiveWrite(t, filepath.Join(dir, "src", "stale.go"), "package stale\n", 0o644)
}

// snapshot records the type, permissions and content of everything below the fixture.
func (f *archiveFixture) snapshot(t *testing.T) map[string]string {
	t.Helper()
	return archiveSnapshot(t, f.base)
}

// archiveReports returns a RunGoVersion that reports version.
func archiveReports(version string) func(context.Context, string) (string, error) {
	return func(context.Context, string) (string, error) { return version, nil }
}

func archiveWrite(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

// archiveMakeLink creates a symbolic link, skipping the test where the system forbids it.
func archiveMakeLink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symbolic links here: %v", err)
	}
	// Removing the directory that holds a link to a directory fails on some Windows setups
	// unless the link is removed on its own first.
	t.Cleanup(func() { _ = os.Remove(link) })
}

// archiveRootConfines skips the test where os.Root itself does not refuse to go through a
// symbolic link to a directory, which is the case of the emulation under Wine, where links are
// not reparse points. What is tested then is the confinement of the system and not ours.
func archiveRootConfines(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	outside := filepath.Join(dir, "outside")
	inside := filepath.Join(dir, "inside")
	for _, d := range []string{outside, inside} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	archiveMakeLink(t, outside, filepath.Join(inside, "link"))
	root, err := os.OpenRoot(inside)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	f, err := root.Create(filepath.Join("link", "probe"))
	if err == nil {
		_ = f.Close()
		t.Skip("os.Root does not refuse symbolic links to directories on this system")
	}
}

// archiveSnapshot describes every entry below root, so that two snapshots are equal exactly
// when nothing was created, removed or modified in between.
func archiveSnapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	snap := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		desc := fmt.Sprintf("%s %v", d.Type(), info.Mode().Perm())
		if runtime.GOOS == "windows" {
			desc = d.Type().String() // permission bits mean little there
		}
		switch {
		case d.Type().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(data)
			desc += " " + hex.EncodeToString(sum[:8])
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(path)
			if err != nil {
				return err
			}
			desc += " -> " + target
		}
		snap[filepath.ToSlash(rel)] = desc
		return nil
	})
	if err != nil {
		t.Fatalf("snapshot %s: %v", root, err)
	}
	return snap
}

// archiveCompareSnapshots reports every difference between two snapshots.
func archiveCompareSnapshots(t *testing.T, before, after map[string]string) {
	t.Helper()
	if maps.Equal(before, after) {
		return
	}
	var diffs []string
	for _, k := range slices.Sorted(maps.Keys(before)) {
		if a, ok := after[k]; !ok {
			diffs = append(diffs, "removed: "+k)
		} else if a != before[k] {
			diffs = append(diffs, fmt.Sprintf("changed: %s: %q -> %q", k, before[k], a))
		}
	}
	for _, k := range slices.Sorted(maps.Keys(after)) {
		if _, ok := before[k]; !ok {
			diffs = append(diffs, "added: "+k)
		}
	}
	t.Errorf("the tree changed:\n%s", strings.Join(diffs, "\n"))
}

// archiveFiles lists the regular files below dir, relative and slash-separated.
func archiveFiles(t *testing.T, dir string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			rel, _ := filepath.Rel(dir, path)
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(files)
	return files
}

// archiveLeftovers lists the staging and backup directories next to GOROOT.
func archiveLeftovers(t *testing.T, parent string) []string {
	t.Helper()
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), stagingPrefix) || strings.HasPrefix(e.Name(), backupPrefix) {
			names = append(names, e.Name())
		}
	}
	return names
}
