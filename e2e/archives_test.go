//go:build e2e

package e2e

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The two official releases that the test installs, consecutive ones, with the digests and sizes
// that go.dev's feed lists for them. CI caches the files by the hash of this file: change them
// here only.
var (
	oldRelease = archive{
		version:  "go1.27.4",
		filename: "go1.27.4.linux-amd64.tar.gz",
		sha256:   "7226736c2339719cda28fbf3a54d71aa63bcefe376e98cef00034268dab24840",
		size:     70680823,
	}
	newRelease = archive{
		version:  "go1.27.5",
		filename: "go1.27.5.linux-amd64.tar.gz",
		sha256:   "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91",
		size:     70771336,
	}
)

// archive is an official linux-amd64 release file.
type archive struct {
	version, filename, sha256 string
	size                      int64
}

// cacheDir is where the release files are kept between runs: $GO_UP_E2E_CACHE, or go-up-e2e in
// the user's cache directory. It is absolute, as docker needs it to mount it.
func cacheDir(t *testing.T) string {
	dir := os.Getenv("GO_UP_E2E_CACHE")
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			t.Fatal("no cache directory; set GO_UP_E2E_CACHE:", err)
		}
		dir = filepath.Join(cache, "go-up-e2e")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// fetchArchives returns the directory that holds the files of oldRelease and newRelease,
// downloading from go.dev those that it does not hold already. Every file is checked against
// its SHA-256, the cached ones too.
func fetchArchives(t *testing.T) string {
	dir := cacheDir(t)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, a := range []archive{oldRelease, newRelease} {
		p := filepath.Join(dir, a.filename)
		err := checkFile(p, a)
		if errors.Is(err, os.ErrNotExist) {
			t.Logf("downloading %s into %s", a.filename, dir)
			err = download(t.Context(), p, a)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// checkFile reports whether the file at p is a, by its size and SHA-256.
func checkFile(p string, a archive) error {
	f, err := os.Open(p)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return err
	}
	if sum := hex.EncodeToString(h.Sum(nil)); n != a.size || sum != a.sha256 {
		return fmt.Errorf("%s: %d bytes with SHA-256 %s, want %d bytes with %s; remove it to download it again", p, n, sum, a.size, a.sha256)
	}
	return nil
}

// download writes a, from go.dev, to p once it is checked.
func download(ctx context.Context, p string, a archive) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://go.dev/dl/"+a.filename, nil)
	if err != nil {
		return err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: %s", req.URL, resp.Status)
	}

	tmp, err := os.CreateTemp(filepath.Dir(p), a.filename+".*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	// One byte more than the file, so that a longer one does not pass for it.
	_, err = io.Copy(tmp, io.LimitReader(resp.Body, a.size+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("download %s: %w", a.filename, err)
	}
	if err := checkFile(tmp.Name(), a); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}

// contents returns what go-up installs from the archive at p, what it holds below its go
// directory, in the form of env.contents: its directories, "d 755 ./<path>"; the mode of each
// file, "755 ./<path>" when the archive makes it executable and "644 ./<path>" otherwise; then
// the SHA-256 of each file, as sha256sum prints it ("<digest>  ./<path>"). Each part is sorted.
func contents(t *testing.T, p string) string {
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dirs := map[string]bool{}
	var (
		modes []string // "<mode> ./<path>"
		files []string // "./<path>\x00<digest>", which sorts by path
	)
	tr := tar.NewReader(gz)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		rel, ok := strings.CutPrefix(strings.TrimSuffix(hdr.Name, "/"), "go/")
		if !ok {
			continue
		}
		for dir := path.Dir(rel); dir != "."; dir = path.Dir(dir) {
			dirs[dir] = true
		}
		switch hdr.Typeflag {
		case tar.TypeDir:
			dirs[rel] = true
		case tar.TypeReg:
			h := sha256.New()
			if _, err := io.Copy(h, tr); err != nil {
				t.Fatal(err)
			}
			files = append(files, "./"+rel+"\x00"+hex.EncodeToString(h.Sum(nil)))
			mode := "644"
			if hdr.Mode&0o111 != 0 {
				mode = "755"
			}
			modes = append(modes, mode+" ./"+rel)
		default:
			t.Fatalf("%s: %s is neither a file nor a directory", p, hdr.Name)
		}
	}

	var b strings.Builder
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		b.WriteString("d 755 ./" + dir + "\n")
	}
	slices.Sort(modes)
	for _, m := range modes {
		b.WriteString(m + "\n")
	}
	slices.Sort(files)
	for _, f := range files {
		name, digest, _ := strings.Cut(f, "\x00")
		b.WriteString(digest + "  " + name + "\n")
	}
	return b.String()
}
