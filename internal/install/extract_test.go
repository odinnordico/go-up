package install

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func archiveFile(name, body string) archiveEntry { return archiveEntry{name: name, body: body} }
func archiveDirEntry(name string) archiveEntry   { return archiveEntry{name: name, kind: archiveDir} }
func archiveOther(name string, kind archiveKind) archiveEntry {
	return archiveEntry{name: name, kind: kind}
}

func TestArchiveCleanEntryName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		raw  string
		dir  bool
		want string // empty means the name is rejected
		msg  string // part of the error message of a rejected name, when set
	}{
		{name: "top-level directory", raw: "go", dir: true, want: "go"},
		{name: "top-level directory with a slash", raw: "go/", dir: true, want: "go"},
		{name: "file", raw: "go/bin/go", want: "go/bin/go"},
		{name: "directory with a slash", raw: "go/src/", dir: true, want: "go/src"},
		{name: "directory without a slash", raw: "go/src", dir: true, want: "go/src"},
		{name: "non-ASCII name", raw: "go/test/fixedbugs/issue27836.dir/Þmain.go", want: "go/test/fixedbugs/issue27836.dir/Þmain.go"},
		{name: "space inside a name", raw: "go/a b/c d", want: "go/a b/c d"},
		{name: "hidden file", raw: "go/.gitignore", want: "go/.gitignore"},
		{name: "dots inside a name", raw: "go/a..b", want: "go/a..b"},
		{name: "device name as a prefix", raw: "go/console.go", want: "go/console.go"},
		{name: "device name with extra letters", raw: "go/nullable", want: "go/nullable"},
		{name: "COM with two digits", raw: "go/com10", want: "go/com10"},
		{name: "COM without a digit", raw: "go/com", want: "go/com"},
		{name: "name of 255 bytes", raw: "go/" + strings.Repeat("a", 255), want: "go/" + strings.Repeat("a", 255)},
		{name: "path of 4096 bytes", raw: archiveLongName(4096), want: archiveLongName(4096)},
		{name: "path of 64 components", raw: archiveDeepName(64), want: archiveDeepName(64)},
		{name: "directory of 64 components", raw: archiveDeepName(64) + "/", dir: true, want: archiveDeepName(64)},

		{name: "empty", raw: ""},
		{name: "only a slash", raw: "/", dir: true},
		{name: "absolute", raw: "/etc/passwd"},
		{name: "absolute below go", raw: "/go/bin/go"},
		{name: "empty element", raw: "go//x"},
		{name: "dot element", raw: "go/./x", msg: "a dot or two dots"},
		{name: "leading dot element", raw: "./go/x"},
		{name: "parent element", raw: "go/../x", msg: "a dot or two dots"},
		{name: "starts with parent", raw: "../go/x"},
		{name: "ends with parent", raw: "go/..", dir: true},
		{name: "only the parent", raw: "..", dir: true},
		{name: "backslash separator", raw: `go\x`},
		{name: "backslash inside a path", raw: `go/a\b`},
		{name: "backslash traversal", raw: `go\..\..\x`},
		{name: "drive letter", raw: "C:/x"},
		{name: "drive letter below go", raw: "go/c:/x"},
		{name: "alternate data stream", raw: "go/file:stream"},
		{name: "less-than", raw: "go/a<b"},
		{name: "greater-than", raw: "go/a>b"},
		{name: "double quote", raw: `go/a"b`},
		{name: "pipe", raw: "go/a|b"},
		{name: "question mark", raw: "go/a?b"},
		{name: "asterisk", raw: "go/a*b"},
		{name: "NUL", raw: "go/a\x00b"},
		{name: "control character", raw: "go/a\x01b"},
		{name: "unit separator, the last control character", raw: "go/a\x1fb"},
		{name: "line break", raw: "go/a\nb"},
		{name: "DEL", raw: "go/a\x7fb"},
		{name: "trailing dot", raw: "go/a."},
		{name: "trailing space", raw: "go/a "},
		{name: "invalid UTF-8", raw: "go/\xff\xfe"},
		{name: "element of 256 bytes", raw: "go/" + strings.Repeat("a", 256)},
		{name: "path of 4097 bytes", raw: archiveLongName(4097), msg: "longer than 4096 bytes"},
		{name: "path of 65 components", raw: archiveDeepName(65), msg: "more than 64 components"},
		{name: "directory of 65 components", raw: archiveDeepName(65) + "/", dir: true, msg: "more than 64 components"},
		{name: "path of thousands of components", raw: "go/" + strings.Repeat("a/", 8000) + "f", msg: "longer than 4096 bytes"},
		{name: "directory trailing slash on a file", raw: "go/a/"},
		{name: "CON", raw: "go/CON"},
		{name: "con with an extension", raw: "go/con.txt"},
		{name: "Nul with a double extension", raw: "go/Nul.tar.gz"},
		{name: "PRN", raw: "go/prn"},
		{name: "AUX", raw: "go/aux.x"},
		{name: "COM0", raw: "go/COM0"},
		{name: "COM1", raw: "go/COM1"},
		{name: "COM9 with an extension", raw: "go/com9.log"},
		{name: "LPT1", raw: "go/lpt1"},
		{name: "LPT9 with an extension", raw: "go/Lpt9.x"},
		{name: "COM with a superscript one", raw: "go/COM¹"},
		{name: "COM with a superscript two", raw: "go/COM²"},
		{name: "COM with a superscript three", raw: "go/COM³"},
		{name: "LPT with a superscript digit and an extension", raw: "go/lpt²"},
		{name: "device name followed by a space", raw: "go/con .txt"},
		{name: "CONIN$", raw: "go/CONIN$"},
		{name: "CONOUT$ with an extension", raw: "go/conout$.x"},
		{name: "device name as a directory", raw: "go/nul/x"},
		{name: "outside go", raw: "evil/x"},
		{name: "directory next to go", raw: "go2/x"},
		{name: "top-level file", raw: "x"},
		{name: "go in another case", raw: "Go/x"},
		{name: "go as a file", raw: "go"},
		{name: "go as a file with a slash", raw: "go/"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := cleanEntryName(tc.raw, tc.dir)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("cleanEntryName(%q, %v) = %q, want an error", tc.raw, tc.dir, got)
				}
				if tc.msg != "" && !strings.Contains(err.Error(), tc.msg) {
					t.Errorf("cleanEntryName(%q, %v) error = %v, want it to mention %q", tc.raw, tc.dir, err, tc.msg)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Errorf("cleanEntryName(%q, %v) = (%q, %v), want %q", tc.raw, tc.dir, got, err, tc.want)
			}
		})
	}
}

// archiveLongName returns a valid name of exactly n bytes below go, made of elements of at
// most 200 bytes.
func archiveLongName(n int) string {
	name := "go"
	for len(name) < n {
		name += "/" + strings.Repeat("a", min(200, n-len(name)-1))
	}
	return name
}

// archiveDeepName returns a valid name of exactly n components, go included.
func archiveDeepName(n int) string {
	return "go" + strings.Repeat("/a", n-1)
}

// archiveStage is where an extraction test extracts into, with files around it that must stay
// as they are.
type archiveStage struct {
	base    string
	staging string
}

func newArchiveStage(t *testing.T) *archiveStage {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := &archiveStage{base: base, staging: filepath.Join(base, "work", "stage")}
	if err := os.MkdirAll(s.staging, 0o755); err != nil {
		t.Fatal(err)
	}
	archiveWrite(t, filepath.Join(base, "canary.txt"), "canary", 0o644)
	archiveWrite(t, filepath.Join(base, "work", "canary.txt"), "canary", 0o644)
	return s
}

// outside snapshots everything except the staging directory.
func (s *archiveStage) outside(t *testing.T) map[string]string {
	t.Helper()
	snap := archiveSnapshot(t, s.base)
	for k := range snap {
		if k == "work/stage" || strings.HasPrefix(k, "work/stage/") {
			delete(snap, k)
		}
	}
	return snap
}

// extract runs the extraction of data and returns its error.
func (s *archiveStage) extract(t *testing.T, i *archiveInstaller, format ArchiveFormat, data []byte) error {
	t.Helper()
	artifact := filepath.Join(t.TempDir(), "go.archive")
	if err := os.WriteFile(artifact, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return i.extract(t.Context(), s.staging, ArchiveOptions{Artifact: artifact, Format: format})
}

func TestArchiveExtract(t *testing.T) {
	t.Parallel()

	entries := append(archiveGoEntries("go1.27.5"),
		archiveFile("go/test/Þmain.go", "package main\n"),
		archiveFile("go/a/b/c/deep.txt", "deep"),
		archiveFile("go/empty.txt", ""),
		// Lower-casing İ gives a shorter string, so the offsets of an element in a name and in its
		// lower-cased copy are not the same.
		archiveFile("go/İİ/sub/İ/f.txt", "x"),
		archiveDirEntry("go/emptydir/"),
		// A directory listed after the files it holds, as zip does not order entries.
		archiveDirEntry("go/a/b/"),
	)
	want := []string{
		"go/VERSION", "go/a/b/c/deep.txt", "go/bin/" + archiveGoName, "go/empty.txt", "go/pkg/tool/vet",
		"go/src/main.go", "go/test/Þmain.go", "go/İİ/sub/İ/f.txt",
	}
	// Every entry, directories included, is reported once it exists.
	wantEntries := []string{
		"go", "go/VERSION", "go/a/b", "go/a/b/c/deep.txt", "go/bin/" + archiveGoName, "go/empty.txt",
		"go/emptydir", "go/pkg/tool/vet", "go/src/main.go", "go/test/Þmain.go", "go/İİ/sub/İ/f.txt",
	}
	archiveFormats(t, entries, func(t *testing.T, format ArchiveFormat, data []byte) {
		t.Parallel()
		s := newArchiveStage(t)
		before := s.outside(t)
		i := newArchiveInstaller()
		var entries []string
		i.afterEntry = func(name string) { entries = append(entries, name) }
		if err := s.extract(t, i, format, data); err != nil {
			t.Fatalf("extract failed: %v", err)
		}
		if slices.Sort(entries); !slices.Equal(entries, wantEntries) {
			t.Errorf("reported entries = %q, want %q", entries, wantEntries)
		}
		if got := archiveFiles(t, s.staging); !slices.Equal(got, want) {
			t.Errorf("extracted files = %q, want %q", got, want)
		}
		if body, err := os.ReadFile(filepath.Join(s.staging, "go", "VERSION")); err != nil || !strings.HasPrefix(string(body), "go1.27.5\n") {
			t.Errorf("VERSION = %q, %v", body, err)
		}
		if info, err := os.Stat(filepath.Join(s.staging, "go", "emptydir")); err != nil || !info.IsDir() {
			t.Errorf("empty directory entry was not created: %v", err)
		}
		archiveCompareSnapshots(t, before, s.outside(t))
	})
}

func TestArchiveExtractRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		entries []archiveEntry
		tarOnly bool   // the entry cannot be expressed in a zip
		msg     string // part of the error message, when set
	}{
		{name: "absolute path", entries: []archiveEntry{archiveFile("/etc/go-up-evil", "x")}},
		{name: "parent traversal", entries: []archiveEntry{archiveFile("../evil", "x")}},
		{name: "traversal from inside go", entries: []archiveEntry{archiveFile("go/../../evil", "x")}},
		{name: "deep traversal", entries: []archiveEntry{archiveFile("go/a/../../../evil", "x")}},
		{name: "traversal to a sibling directory", entries: []archiveEntry{archiveFile("go/../go2/evil", "x")}},
		{name: "traversal as a directory", entries: []archiveEntry{archiveDirEntry("../evil/")}},
		{name: "backslash traversal", entries: []archiveEntry{archiveFile(`go\..\..\evil`, "x")}},
		{name: "drive letter", entries: []archiveEntry{archiveFile("C:/evil", "x")}},
		{name: "alternate data stream", entries: []archiveEntry{archiveFile("go/a:evil", "x")}},
		{name: "outside the go directory", entries: []archiveEntry{archiveFile("evil/x", "x")}},
		{name: "after valid entries", entries: append(archiveGoEntries("go1.27.5"), archiveFile("other/x", "x"))},
		{name: "top-level file", entries: []archiveEntry{archiveFile("x", "x")}},
		{name: "go is a file", entries: []archiveEntry{archiveFile("go", "x")}},
		{name: "reserved device name", entries: []archiveEntry{archiveFile("go/nul.txt", "x")}},
		{name: "control character", entries: []archiveEntry{archiveFile("go/a\x01", "x")}},
		{name: "symbolic link", entries: []archiveEntry{archiveOther("go/link", archiveSymlink)}},
		{name: "symbolic link first", entries: []archiveEntry{archiveOther("go", archiveSymlink), archiveFile("go/evil", "x")}},
		{name: "hard link", entries: []archiveEntry{archiveFile("go/VERSION", "go1.27.5"), archiveOther("go/hard", archiveHardlink)}, tarOnly: true},
		{name: "character device", entries: []archiveEntry{archiveOther("go/null", archiveChar)}},
		{name: "block device", entries: []archiveEntry{archiveOther("go/disk", archiveBlock)}},
		{name: "named pipe", entries: []archiveEntry{archiveOther("go/pipe", archiveFifo)}},
		{name: "PAX global header", entries: []archiveEntry{archiveOther("go/global", archiveGlobal), archiveFile("go/VERSION", "go1.27.5")}, tarOnly: true},
		{name: "duplicate file", entries: []archiveEntry{archiveFile("go/a", "1"), archiveFile("go/a", "2")}, msg: "appears twice"},
		{name: "duplicate directory", entries: []archiveEntry{archiveDirEntry("go/a/"), archiveDirEntry("go/a/")}},
		{name: "directory then file", entries: []archiveEntry{archiveDirEntry("go/a/"), archiveFile("go/a", "x")}},
		{name: "file then directory", entries: []archiveEntry{archiveFile("go/a", "x"), archiveDirEntry("go/a/")}},
		{name: "file used as a directory", entries: []archiveEntry{archiveFile("go/a", "x"), archiveFile("go/a/b", "y")}},
		{name: "file used as a deep directory", entries: []archiveEntry{archiveFile("go/a", "x"), archiveFile("go/a/b/c/d", "y")}},
		{name: "file after the directory it implies", entries: []archiveEntry{archiveFile("go/a/b", "x"), archiveFile("go/a", "y")}},
		{name: "case collision of files", entries: []archiveEntry{archiveFile("go/Readme", "1"), archiveFile("go/README", "2")}, msg: "differ only in case"},
		{name: "file named like an implied directory in another case", entries: []archiveEntry{archiveFile("go/dir/a", "1"), archiveFile("go/DIR", "2")}},
		{name: "case collision of a file and a directory", entries: []archiveEntry{archiveDirEntry("go/Dir/"), archiveFile("go/dir", "x")}},
		{name: "case collision through a directory", entries: []archiveEntry{archiveFile("go/Dir/a", "1"), archiveFile("go/dir/a", "2")}},
		{name: "case collision of implied directories", entries: []archiveEntry{archiveFile("go/Dir/a", "1"), archiveFile("go/dir/b", "2")}},
		{name: "case collision of a directory above a new one", entries: []archiveEntry{archiveDirEntry("go/Dir/"), archiveFile("go/dir/sub/deeper/b", "2")}, msg: "differ only in case"},
		{name: "case collision below a directory", entries: []archiveEntry{archiveFile("go/d/Sub/a", "1"), archiveFile("go/d/sub/b", "2")}, msg: "differ only in case"},
		// Lower-casing İ gives i, which is shorter: the elements after it are found at other offsets.
		{name: "case collision after a name that changes length", entries: []archiveEntry{archiveFile("go/İ/Sub/a", "1"), archiveFile("go/i/sub/b", "2")}, msg: "differ only in case"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check := func(t *testing.T, format ArchiveFormat, data []byte) {
				t.Parallel()
				s := newArchiveStage(t)
				before := s.outside(t)
				err := s.extract(t, newArchiveInstaller(), format, data)
				if !errors.Is(err, ErrInvalidArchive) || !errors.Is(err, ErrInstallFailed) {
					t.Errorf("extract error = %v, want ErrInvalidArchive and ErrInstallFailed", err)
				}
				if tc.msg != "" && (err == nil || !strings.Contains(err.Error(), tc.msg)) {
					t.Errorf("extract error = %v, want it to mention %q", err, tc.msg)
				}
				archiveCompareSnapshots(t, before, s.outside(t))
			}
			if tc.tarOnly {
				t.Run("tar.gz", func(t *testing.T) { check(t, ArchiveFormatTarGz, archiveTarGz(t, tc.entries)) })
				return
			}
			archiveFormats(t, tc.entries, check)
		})
	}
}

// TestArchiveExtractRejectsInvalidUTF8 covers a zip name that is not UTF-8, which the tar
// writer cannot produce.
func TestArchiveExtractRejectsInvalidUTF8(t *testing.T) {
	t.Parallel()
	s := newArchiveStage(t)
	data := archiveZip(t, []archiveEntry{archiveFile("go/\xff\xfe", "x")})
	if err := s.extract(t, newArchiveInstaller(), ArchiveFormatZip, data); !errors.Is(err, ErrInvalidArchive) {
		t.Errorf("extract error = %v, want ErrInvalidArchive", err)
	}
}

func TestArchiveExtractCorrupt(t *testing.T) {
	t.Parallel()

	good := archiveTarGz(t, archiveGoEntries("go1.27.5"))
	goodZip := archiveZip(t, archiveGoEntries("go1.27.5"))
	flipped := slices.Clone(good)
	flipped[len(flipped)/2] ^= 0xff
	// A zip whose directory claims a size that the data does not have.
	lying := new(bytes.Buffer)
	zw := zip.NewWriter(lying)
	raw := new(bytes.Buffer)
	fw, _ := flate.NewWriter(raw, flate.DefaultCompression)
	_, _ = fw.Write([]byte("tiny"))
	_ = fw.Close()
	w, err := zw.CreateRaw(&zip.FileHeader{Name: "go/big", Method: zip.Deflate, CompressedSize64: uint64(raw.Len()), UncompressedSize64: 1 << 40})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write(raw.Bytes())
	_ = zw.Close()
	// A zip entry that uses a compression method nobody supports.
	exotic := new(bytes.Buffer)
	zw = zip.NewWriter(exotic)
	w, err = zw.CreateRaw(&zip.FileHeader{Name: "go/x", Method: 99, CompressedSize64: 4, UncompressedSize64: 4})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte("data"))
	_ = zw.Close()

	// An archive cut off in the middle of a file that does not compress.
	noise := make([]byte, 64<<10)
	for i, g := 0, rand.New(rand.NewPCG(1, 2)); i < len(noise); i++ {
		noise[i] = byte(g.Uint32())
	}
	big := archiveTarGz(t, []archiveEntry{archiveFile("go/VERSION", "go1.27.5\n"), archiveFile("go/big", string(noise))})
	bigZip := archiveZip(t, []archiveEntry{archiveFile("go/VERSION", "go1.27.5\n"), archiveFile("go/big", string(noise))})

	tests := []struct {
		name   string
		format ArchiveFormat
		data   []byte
	}{
		{name: "empty file as tar.gz", format: ArchiveFormatTarGz},
		{name: "empty file as zip", format: ArchiveFormatZip},
		{name: "text as tar.gz", format: ArchiveFormatTarGz, data: []byte("not an archive")},
		{name: "zip declared as tar.gz", format: ArchiveFormatTarGz, data: goodZip},
		{name: "tar.gz declared as zip", format: ArchiveFormatZip, data: good},
		{name: "truncated tar.gz", format: ArchiveFormatTarGz, data: good[:len(good)/2]},
		{name: "tar.gz cut inside a file", format: ArchiveFormatTarGz, data: big[:len(big)*3/4]},
		{name: "corrupted tar.gz", format: ArchiveFormatTarGz, data: flipped},
		{name: "truncated zip", format: ArchiveFormatZip, data: goodZip[:len(goodZip)/2]},
		{name: "zip whose data was cut", format: ArchiveFormatZip, data: corruptZipData(t, bigZip)},
		{name: "zip that declares an enormous size", format: ArchiveFormatZip, data: lying.Bytes()},
		{name: "zip with an unsupported method", format: ArchiveFormatZip, data: exotic.Bytes()},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newArchiveStage(t)
			before := s.outside(t)
			err := s.extract(t, newArchiveInstaller(), tc.format, tc.data)
			if !errors.Is(err, ErrInvalidArchive) || !errors.Is(err, ErrInstallFailed) {
				t.Errorf("extract error = %v, want ErrInvalidArchive and ErrInstallFailed", err)
			}
			archiveCompareSnapshots(t, before, s.outside(t))
		})
	}
}

func TestArchiveExtractLimits(t *testing.T) {
	t.Parallel()

	files := func(sizes ...int) []archiveEntry {
		var entries []archiveEntry
		for n, size := range sizes {
			entries = append(entries, archiveFile("go/f"+string(rune('a'+n)), strings.Repeat("x", size)))
		}
		return entries
	}
	tests := []struct {
		name    string
		limits  archiveLimits
		entries []archiveEntry
		wantErr bool
	}{
		// The go directory the files imply is one of the entries.
		{name: "entries at the limit", limits: archiveLimits{entries: 4, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: files(1, 1, 1)},
		{name: "one entry over", limits: archiveLimits{entries: 4, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: files(1, 1, 1, 1), wantErr: true},
		{name: "implied directories at the limit", limits: archiveLimits{entries: 4, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: []archiveEntry{archiveFile("go/a/b/f", "x")}},
		{name: "implied directories over the limit", limits: archiveLimits{entries: 3, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: []archiveEntry{archiveFile("go/a/b/f", "x")}, wantErr: true},
		{name: "a shared implied directory counts once", limits: archiveLimits{entries: 4, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: []archiveEntry{archiveFile("go/d/a", "x"), archiveFile("go/d/b", "x")}},
		{name: "a shared implied directory counts once, one over", limits: archiveLimits{entries: 3, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: []archiveEntry{archiveFile("go/d/a", "x"), archiveFile("go/d/b", "x")}, wantErr: true},
		{name: "a listed directory counts once", limits: archiveLimits{entries: 2, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: []archiveEntry{archiveDirEntry("go/"), archiveDirEntry("go/a/")}},
		{name: "a directory listed after its files counts once", limits: archiveLimits{entries: 3, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}, entries: []archiveEntry{archiveFile("go/a/f", "x"), archiveDirEntry("go/a/")}},
		{
			name: "directories count as entries", wantErr: true,
			limits:  archiveLimits{entries: 2, bytes: 100, entryBytes: 100, nameBytes: 1 << 20},
			entries: []archiveEntry{archiveDirEntry("go/"), archiveDirEntry("go/a/"), archiveDirEntry("go/b/")},
		},
		{name: "directories carry no bytes", limits: archiveLimits{entries: 10, bytes: 1, entryBytes: 1, nameBytes: 1 << 20}, entries: []archiveEntry{archiveDirEntry("go/"), archiveDirEntry("go/a/"), archiveFile("go/a/f", "x")}},
		{name: "entry at the limit", limits: archiveLimits{entries: 10, bytes: 100, entryBytes: 5, nameBytes: 1 << 20}, entries: files(5)},
		{name: "entry one byte over", limits: archiveLimits{entries: 10, bytes: 100, entryBytes: 5, nameBytes: 1 << 20}, entries: files(6), wantErr: true},
		{name: "total at the limit", limits: archiveLimits{entries: 10, bytes: 10, entryBytes: 10, nameBytes: 1 << 20}, entries: files(5, 5)},
		{name: "total one byte over", limits: archiveLimits{entries: 10, bytes: 10, entryBytes: 10, nameBytes: 1 << 20}, entries: files(5, 6), wantErr: true},
		{name: "total over across many files", limits: archiveLimits{entries: 10, bytes: 10, entryBytes: 10, nameBytes: 1 << 20}, entries: files(3, 3, 3, 3), wantErr: true},
		// Names are counted as cleaned: "go/fa" is five bytes.
		{name: "names at the limit", limits: archiveLimits{entries: 10, bytes: 10, entryBytes: 10, nameBytes: 10}, entries: files(1, 1)},
		{name: "names one byte over", limits: archiveLimits{entries: 10, bytes: 10, entryBytes: 10, nameBytes: 9}, entries: files(1, 1), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			archiveFormats(t, tc.entries, func(t *testing.T, format ArchiveFormat, data []byte) {
				t.Parallel()
				s := newArchiveStage(t)
				i := newArchiveInstaller()
				i.limits = tc.limits
				err := s.extract(t, i, format, data)
				switch {
				case tc.wantErr && (!errors.Is(err, ErrInvalidArchive) || !errors.Is(err, ErrInstallFailed)):
					t.Errorf("extract error = %v, want ErrInvalidArchive and ErrInstallFailed", err)
				case !tc.wantErr && err != nil:
					t.Errorf("extract failed: %v", err)
				}
			})
		})
	}
}

// TestArchiveDefaultLimits pins the defaults, so that loosening or tightening one is a decision
// made here. They leave room above the biggest official releases (see DESIGN.md 3.5.B).
func TestArchiveDefaultLimits(t *testing.T) {
	t.Parallel()
	want := archiveLimits{entries: 100_000, bytes: 1 << 30, entryBytes: 256 << 20, nameBytes: 16 << 20}
	if defaultArchiveLimits != want {
		t.Errorf("defaultArchiveLimits = %+v, want %+v", defaultArchiveLimits, want)
	}
	i := newArchiveInstaller()
	if i.limits != want {
		t.Errorf("a new installer has the limits %+v, want the defaults", i.limits)
	}
	if defaultVerifyTimeout != time.Minute || i.verifyTimeout != time.Minute {
		t.Errorf("verify timeout = %v (default %v), want a minute", i.verifyTimeout, defaultVerifyTimeout)
	}
	if maxNameBytes != 4096 || maxNameComponents != 64 || streamAllowance != 8<<10 {
		t.Errorf("name limits = (%d bytes, %d components), stream allowance = %d, want (4096, 64, 8192)", maxNameBytes, maxNameComponents, streamAllowance)
	}
}

func TestArchiveExtractCancellation(t *testing.T) {
	t.Parallel()

	archiveFormats(t, archiveGoEntries("go1.27.5"), func(t *testing.T, format ArchiveFormat, data []byte) {
		t.Parallel()
		s := newArchiveStage(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		i := newArchiveInstaller()
		var seen []string
		i.afterEntry = func(name string) {
			seen = append(seen, name)
			if name == "go/bin/"+archiveGoName {
				cancel()
			}
		}
		artifact := filepath.Join(t.TempDir(), "go.archive")
		if err := os.WriteFile(artifact, data, 0o600); err != nil {
			t.Fatal(err)
		}
		err := i.extract(ctx, s.staging, ArchiveOptions{Artifact: artifact, Format: format})
		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) {
			t.Errorf("extract error = %v, want context.Canceled and not ErrInstallFailed", err)
		}
		if slices.Contains(seen, "go/src/main.go") {
			t.Errorf("entries kept being extracted after the cancellation: %q", seen)
		}
	})
}

// archiveCountdown is a context that is canceled after a number of calls to Err, so that the
// cancellation can land at every point of an extraction, in the middle of a file included.
type archiveCountdown struct {
	context.Context
	left atomic.Int64
}

func (c *archiveCountdown) Err() error {
	if c.left.Add(-1) < 0 {
		return context.Canceled
	}
	return nil
}

func TestArchiveExtractCancellationAnywhere(t *testing.T) {
	t.Parallel()

	noise := make([]byte, 64<<10) // does not compress, so reading it takes many reads
	for i, g := 0, rand.New(rand.NewPCG(3, 4)); i < len(noise); i++ {
		noise[i] = byte(g.Uint32())
	}
	entries := append(archiveGoEntries("go1.27.5"), archiveFile("go/big", string(noise)), archiveFile("go/z", "z"))
	archiveFormats(t, entries, func(t *testing.T, format ArchiveFormat, data []byte) {
		t.Parallel()
		canceled := 0
		for budget := int64(0); ; budget++ {
			s := newArchiveStage(t)
			ctx := &archiveCountdown{Context: t.Context()}
			ctx.left.Store(budget)
			artifact := filepath.Join(t.TempDir(), "go.archive")
			if err := os.WriteFile(artifact, data, 0o600); err != nil {
				t.Fatal(err)
			}

			err := newArchiveInstaller().extract(ctx, s.staging, ArchiveOptions{Artifact: artifact, Format: format})

			if err == nil {
				break
			}
			canceled++
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) {
				t.Fatalf("canceled after %d checks: error = %v, want context.Canceled and not ErrInstallFailed", budget, err)
			}
			if budget > 10_000 {
				t.Fatal("the extraction never completes")
			}
		}
		// Each entry checks the context once, so more points than entries means that some of
		// them fell while the data was being read.
		if canceled <= len(entries) {
			t.Errorf("the cancellation was tried at %d points for %d entries, want some inside the data", canceled, len(entries))
		}
	})
}

// TestArchiveExtractDeepName checks that one name with thousands of components is refused at
// once and writes nothing, instead of costing time and memory in proportion to its depth
// squared (8,000 components took minutes and gigabytes).
func TestArchiveExtractDeepName(t *testing.T) {
	t.Parallel()
	entries := []archiveEntry{archiveFile("go/"+strings.Repeat("a/", 8000)+"f", "x")}
	archiveFormats(t, entries, func(t *testing.T, format ArchiveFormat, data []byte) {
		t.Parallel()
		s := newArchiveStage(t)
		start := time.Now()

		err := s.extract(t, newArchiveInstaller(), format, data)

		if elapsed := time.Since(start); elapsed > 5*time.Second {
			t.Errorf("extract took %v, want an immediate refusal", elapsed)
		}
		if !errors.Is(err, ErrInvalidArchive) || !errors.Is(err, ErrInstallFailed) {
			t.Errorf("extract error = %v, want ErrInvalidArchive and ErrInstallFailed", err)
		}
		if left, _ := os.ReadDir(s.staging); len(left) != 0 {
			t.Errorf("the staging directory holds %d entries, want none", len(left))
		}
	})
}

// TestArchiveExtractCapsTheDecompressedStream checks that tar headers cannot be used to make
// the decompressed stream arbitrarily large: a PAX record of hundreds of kilobytes would be
// decompressed and discarded however small the declared file sizes are.
func TestArchiveExtractCapsTheDecompressedStream(t *testing.T) {
	t.Parallel()

	archiveWithComment := func(size int) []byte {
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		tw := tar.NewWriter(zw)
		h := &tar.Header{
			Name: "go/f", Typeflag: tar.TypeReg, Size: 1, Mode: 0o644, Format: tar.FormatPAX,
			PAXRecords: map[string]string{"comment": strings.Repeat("A", size)},
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte("x"))
		_ = tw.Close()
		_ = zw.Close()
		return buf.Bytes()
	}
	// With these limits the stream may hold 100 bytes of data and 10 headers of 8 KiB.
	limits := archiveLimits{entries: 10, bytes: 100, entryBytes: 100, nameBytes: 1 << 20}
	tests := []struct {
		name    string
		size    int
		wantErr bool
	}{
		{name: "headers within the allowance", size: 20 << 10},
		{name: "headers far beyond the allowance", size: 200 << 10, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newArchiveStage(t)
			i := newArchiveInstaller()
			i.limits = limits

			err := s.extract(t, i, ArchiveFormatTarGz, archiveWithComment(tc.size))

			switch {
			case tc.wantErr && (!errors.Is(err, ErrInvalidArchive) || !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), "decompressed")):
				t.Errorf("extract error = %v, want ErrInvalidArchive and ErrInstallFailed naming the decompressed data", err)
			case !tc.wantErr && err != nil:
				t.Errorf("extract failed: %v", err)
			}
		})
	}
}

// TestArchiveExtractNeverOverwrites checks that a file that already exists is an error and is
// left as it is. The files are planted after the directory that holds them was created, so
// that only the exclusive creation of the file can notice.
func TestArchiveExtractNeverOverwrites(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		entries []archiveEntry
		plant   string // the entry after which the file is planted, below the staging directory
		file    string
	}{
		{
			name:    "file planted below the go directory",
			entries: []archiveEntry{archiveDirEntry("go/"), archiveFile("go/VERSION", "go1.27.5")},
			plant:   "go", file: "go/VERSION",
		},
		{
			name:    "file planted below a nested directory",
			entries: []archiveEntry{archiveDirEntry("go/"), archiveDirEntry("go/a/"), archiveFile("go/a/f", "x")},
			plant:   "go/a", file: "go/a/f",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			archiveFormats(t, tc.entries, func(t *testing.T, format ArchiveFormat, data []byte) {
				t.Parallel()
				s := newArchiveStage(t)
				planted := filepath.Join(s.staging, filepath.FromSlash(tc.file))
				i := newArchiveInstaller()
				i.afterEntry = func(name string) {
					if name == tc.plant {
						archiveWrite(t, planted, "planted", 0o644)
					}
				}

				err := s.extract(t, i, format, data)

				if !errors.Is(err, ErrInstallFailed) || !errors.Is(err, fs.ErrExist) || errors.Is(err, ErrInvalidArchive) {
					t.Errorf("extract error = %v, want a disk failure wrapping fs.ErrExist", err)
				}
				if body, _ := os.ReadFile(planted); string(body) != "planted" {
					t.Errorf("the existing file was overwritten: %q", body)
				}
			})
		})
	}

	t.Run("directory that already exists", func(t *testing.T) {
		t.Parallel()
		archiveFormats(t, archiveGoEntries("go1.27.5"), func(t *testing.T, format ArchiveFormat, data []byte) {
			t.Parallel()
			s := newArchiveStage(t)
			existing := filepath.Join(s.staging, "go", "VERSION")
			archiveWrite(t, existing, "kept", 0o644)

			err := s.extract(t, newArchiveInstaller(), format, data)

			if !errors.Is(err, ErrInstallFailed) || !errors.Is(err, fs.ErrExist) {
				t.Errorf("extract error = %v, want ErrInstallFailed wrapping fs.ErrExist", err)
			}
			if body, _ := os.ReadFile(existing); string(body) != "kept" {
				t.Errorf("the existing file was overwritten: %q", body)
			}
		})
	})
}

// TestArchiveExtractStaysInsideStaging replaces a directory that was extracted with a link to
// a directory outside, as something else running on the machine could, and checks that nothing
// is created through it. The confinement is that of os.Root, so creating the files with paths
// joined to the staging directory instead would fail this test.
func TestArchiveExtractStaysInsideStaging(t *testing.T) {
	t.Parallel()
	archiveRootConfines(t)

	tests := []struct {
		name  string
		below string // the entry that is created below the replaced directory
	}{
		{name: "file below the directory", below: "go/d/f"},
		{name: "file below an implied directory", below: "go/d/sub/f"},
		{name: "file below deeper implied directories", below: "go/d/sub/deeper/f"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries := []archiveEntry{archiveDirEntry("go/"), archiveDirEntry("go/d/"), archiveFile(tc.below, "payload")}
			archiveFormats(t, entries, func(t *testing.T, format ArchiveFormat, data []byte) {
				t.Parallel()
				s := newArchiveStage(t)
				outside := filepath.Join(s.base, "outside")
				if err := os.Mkdir(outside, 0o755); err != nil {
					t.Fatal(err)
				}
				i := newArchiveInstaller()
				i.afterEntry = func(name string) {
					if name != "go/d" {
						return
					}
					dir := filepath.Join(s.staging, "go", "d")
					if err := os.Remove(dir); err != nil {
						t.Fatal(err)
					}
					archiveMakeLink(t, outside, dir)
				}
				before := s.outside(t)

				err := s.extract(t, i, format, data)

				if !errors.Is(err, ErrInstallFailed) {
					t.Errorf("extract error = %v, want ErrInstallFailed", err)
				}
				archiveCompareSnapshots(t, before, s.outside(t))
			})
		})
	}
}

func TestArchiveContextReader(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	r := &ctxReader{ctx: ctx, r: strings.NewReader("abcdef")}
	buf := make([]byte, 3)
	if n, err := r.Read(buf); n != 3 || err != nil {
		t.Fatalf("Read = (%d, %v), want (3, nil)", n, err)
	}
	cancel()
	if n, err := r.Read(buf); n != 0 || !errors.Is(err, context.Canceled) {
		t.Errorf("Read after cancel = (%d, %v), want (0, context.Canceled)", n, err)
	}
}

func TestArchiveExtractLocalFailures(t *testing.T) {
	t.Parallel()

	data := archiveTarGz(t, archiveGoEntries("go1.27.5"))
	tests := []struct {
		name     string
		artifact func(t *testing.T) string
		staging  func(s *archiveStage) string
		format   ArchiveFormat
	}{
		{
			name:    "missing archive",
			format:  ArchiveFormatTarGz,
			staging: func(s *archiveStage) string { return s.staging },
			artifact: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "missing")
			},
		},
		{
			name:    "missing staging directory",
			format:  ArchiveFormatTarGz,
			staging: func(s *archiveStage) string { return filepath.Join(s.base, "missing") },
			artifact: func(t *testing.T) string {
				path := filepath.Join(t.TempDir(), "go.tar.gz")
				if err := os.WriteFile(path, data, 0o600); err != nil {
					t.Fatal(err)
				}
				return path
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newArchiveStage(t)
			err := newArchiveInstaller().extract(t.Context(), tc.staging(s), ArchiveOptions{Artifact: tc.artifact(t), Format: tc.format})
			if !errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrInvalidArchive) {
				t.Errorf("extract error = %v, want ErrInstallFailed without ErrInvalidArchive", err)
			}
		})
	}
}

// TestArchiveFillWriteFailure checks that a failing disk is not blamed on the archive.
func TestArchiveFillWriteFailure(t *testing.T) {
	t.Parallel()
	f, err := os.Create(filepath.Join(t.TempDir(), "closed"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	err = fill(f, "go/x", 3, false, strings.NewReader("abc"))
	if !errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrInvalidArchive) || !errors.Is(err, os.ErrClosed) {
		t.Errorf("fill error = %v, want ErrInstallFailed wrapping os.ErrClosed and not ErrInvalidArchive", err)
	}
}

// corruptZipData damages the compressed data of a zip but not its directory, so that the zip
// opens and fails only when an entry is read.
func corruptZipData(t *testing.T, data []byte) []byte {
	t.Helper()
	damaged := slices.Clone(data)
	// The entries come first and the directory last; 1 KiB into the second entry is inside its data.
	damaged[len(damaged)/2] ^= 0xff
	damaged[len(damaged)/2+1] ^= 0xff
	return damaged
}

// TestArchiveFillLengths checks the guarantee that exactly the declared number of bytes is
// written, whatever the reader does.
func TestArchiveFillLengths(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		size    uint64
		body    string
		wantErr bool
	}{
		{name: "exact", size: 3, body: "abc"},
		{name: "empty", size: 0, body: ""},
		{name: "one byte more", size: 3, body: "abcd", wantErr: true},
		{name: "one byte fewer", size: 3, body: "ab", wantErr: true},
		{name: "empty for a larger size", size: 3, body: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, err := os.Create(filepath.Join(t.TempDir(), "out"))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = f.Close() }()
			err = fill(f, "go/x", tc.size, false, strings.NewReader(tc.body))
			if tc.wantErr != (err != nil) || (err != nil && (!errors.Is(err, ErrInvalidArchive) || !errors.Is(err, ErrInstallFailed))) {
				t.Errorf("fill error = %v, want an invalid archive: %v", err, tc.wantErr)
			}
		})
	}
}

func TestArchiveCapReader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		data     int
		cap      int64
		wantRead int
		wantErr  bool
	}{
		{name: "empty", data: 0, cap: 0, wantRead: 0},
		{name: "below the cap", data: 9, cap: 10, wantRead: 9},
		{name: "exactly the cap", data: 10, cap: 10, wantRead: 10},
		{name: "one byte over", data: 11, cap: 10, wantErr: true},
		{name: "far over", data: 1000, cap: 10, wantErr: true},
		{name: "one byte and no allowance", data: 1, cap: 0, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &capReader{r: bytes.NewReader(make([]byte, tc.data)), left: tc.cap}

			got, err := io.ReadAll(r)

			if tc.wantErr {
				if !errors.Is(err, errStreamTooLarge) {
					t.Fatalf("ReadAll error = %v, want errStreamTooLarge", err)
				}
				if int64(len(got)) > tc.cap {
					t.Errorf("%d bytes were handed over, more than the cap of %d", len(got), tc.cap)
				}
				// The failure is not forgotten if the caller reads again.
				if n, err := r.Read(make([]byte, 4)); n != 0 || !errors.Is(err, errStreamTooLarge) {
					t.Errorf("a second Read = (%d, %v), want (0, errStreamTooLarge)", n, err)
				}
				return
			}
			if err != nil || len(got) != tc.wantRead {
				t.Errorf("ReadAll = (%d bytes, %v), want (%d bytes, nil)", len(got), err, tc.wantRead)
			}
		})
	}
}
