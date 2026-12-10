package install

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// archiveLimits bounds what an archive may hold, so that a small file cannot fill the disk.
type archiveLimits struct {
	entries    int   // files and directories created, the implied ones included
	bytes      int64 // total uncompressed size of the files
	entryBytes int64 // size of a single file
	// nameBytes bounds the total length of the entry names, and with it the memory spent
	// tracking them: the directories above an entry are kept as substrings of its name.
	nameBytes int64
}

const (
	// maxNameBytes is the longest entry name accepted. A longer path could not be created on
	// Linux anyway (PATH_MAX is 4096), and the work done for a name grows with its length.
	maxNameBytes = 4096
	// maxNameComponents is the deepest an entry may be, go included, which bounds the work done
	// for the directories above it.
	maxNameComponents = 64
	// streamAllowance is how much of the decompressed tar stream, for each entry the limits
	// allow, may be something other than file data: headers, PAX records and padding.
	streamAllowance = 8 << 10
)

// defaultArchiveLimits leaves generous room above the official releases. Measured when this
// was written, on ten releases from go1.4.3 to go1.27.0 (see DESIGN §3.5.B): at most 17,350
// entries (go1.27.5), 403 MiB unpacked (the go1.17.13 Windows zip) and a biggest file of
// 27.4 MiB (the go1.27.0 zip), in names of at most 115 bytes (go1.9.7) and 15 components
// (go1.26.12, go1.27.0).
var defaultArchiveLimits = archiveLimits{entries: 100_000, bytes: 1 << 30, entryBytes: 256 << 20, nameBytes: 16 << 20}

// extract unpacks the archive into the existing directory staging. Everything is written
// through an os.Root on staging, so nothing outside it can be created even by a name that
// slipped through the checks. The caller removes staging when extraction fails.
func (i *archiveInstaller) extract(ctx context.Context, staging string, opts ArchiveOptions) error {
	root, err := os.OpenRoot(staging)
	if err != nil {
		return installFailed("open the staging directory", err)
	}
	defer func() { _ = root.Close() }()
	f, err := os.Open(opts.Artifact)
	if err != nil {
		return installFailed("open the archive", err)
	}
	defer func() { _ = f.Close() }()

	x := &extractor{
		ctx:        ctx,
		root:       root,
		limits:     i.limits,
		afterEntry: i.afterEntry,
		seen:       map[string]string{},
		dirs:       map[string]string{},
		files:      map[string]bool{},
	}
	if opts.Format == ArchiveFormatTarGz {
		err = x.tarGz(f)
	} else {
		err = x.zip(f)
	}
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return fmt.Errorf("install: extract %s: %w", opts.Artifact, ctxErr)
		}
		return err
	}
	return nil
}

// extractor creates the entries of one archive below root. The maps are keyed by lower-cased
// names: two entries that differ only in case would be the same file on Windows and, by
// default, on macOS, so they are never accepted.
type extractor struct {
	ctx        context.Context
	root       *os.Root
	limits     archiveLimits
	afterEntry func(name string)

	seen    map[string]string // entries by key, as named in the archive
	dirs    map[string]string // directories that exist, as created
	files   map[string]bool   // regular files that exist
	entries int
	written int64
	names   int64 // bytes of the entry names seen so far
}

func (x *extractor) tarGz(r io.Reader) error {
	zr, err := gzip.NewReader(&ctxReader{ctx: x.ctx, r: r})
	if err != nil {
		return invalidArchive("not a gzip file: %v", err)
	}
	// Headers and PAX records are not file data, so the limits on file sizes do not bound
	// them: the stream is capped as a whole.
	tr := tar.NewReader(&capReader{r: zr, left: x.limits.bytes + int64(x.limits.entries)*streamAllowance})
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return invalidArchive("cannot read the tar stream: %v", err)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			err = x.directory(h.Name)
		case tar.TypeReg:
			err = x.file(h.Name, uint64(h.Size), h.Mode&0o111 != 0, tr)
		default:
			err = invalidArchive("%q has the entry type %q, and only files and directories are accepted", h.Name, h.Typeflag)
		}
		if err != nil {
			return err
		}
	}
}

func (x *extractor) zip(f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return installFailed("inspect the archive", err)
	}
	zr, err := zip.NewReader(f, info.Size())
	if err != nil {
		return invalidArchive("not a zip file: %v", err)
	}
	for _, zf := range zr.File {
		mode := zf.Mode()
		switch {
		case mode.IsDir():
			err = x.directory(zf.Name)
		case mode.IsRegular():
			err = x.zipFile(zf, mode.Perm()&0o111 != 0)
		default:
			err = invalidArchive("%q has the type %v, and only files and directories are accepted", zf.Name, mode.Type())
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (x *extractor) zipFile(zf *zip.File, executable bool) error {
	rc, err := zf.Open()
	if err != nil {
		return invalidArchive("cannot read %q: %v", zf.Name, err)
	}
	defer func() { _ = rc.Close() }()
	return x.file(zf.Name, zf.UncompressedSize64, executable, &ctxReader{ctx: x.ctx, r: rc})
}

// begin validates and registers an entry, returning its clean name.
func (x *extractor) begin(raw string, dir bool) (string, error) {
	if err := x.ctx.Err(); err != nil {
		return "", err
	}
	name, err := cleanEntryName(raw, dir)
	if err != nil {
		return "", invalidArchive("%q: %v", raw, err)
	}
	x.names += int64(len(name))
	if x.names > x.limits.nameBytes {
		return "", invalidArchive("the entry names take more than %d bytes", x.limits.nameBytes)
	}
	key := strings.ToLower(name)
	if prev, dup := x.seen[key]; dup {
		if prev == name {
			return "", invalidArchive("%q appears twice", name)
		}
		return "", invalidArchive("%q and %q differ only in case", prev, name)
	}
	x.seen[key] = name
	return name, nil
}

func (x *extractor) directory(raw string) error {
	name, err := x.begin(raw, true)
	if err != nil {
		return err
	}
	if err := x.mkdirs(name); err != nil {
		return err
	}
	x.done(name)
	return nil
}

func (x *extractor) file(raw string, size uint64, executable bool, src io.Reader) error {
	name, err := x.begin(raw, false)
	if err != nil {
		return err
	}
	if err := x.count(); err != nil {
		return err
	}
	if size > uint64(x.limits.entryBytes) {
		return invalidArchive("%q is %d bytes, more than the limit of %d", name, size, x.limits.entryBytes)
	}
	if uint64(x.written)+size > uint64(x.limits.bytes) {
		return invalidArchive("%q takes the archive past the limit of %d bytes", name, x.limits.bytes)
	}
	key := strings.ToLower(name)
	if _, isDir := x.dirs[key]; isDir {
		return invalidArchive("%q is both a file and a directory", name)
	}
	if err := x.mkdirs(path.Dir(name)); err != nil {
		return err
	}

	f, err := x.root.OpenFile(filepath.FromSlash(name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return installFailed("create "+name, err)
	}
	err = fill(f, name, size, executable, src)
	if closeErr := f.Close(); err == nil && closeErr != nil {
		err = installFailed("write "+name, closeErr)
	}
	if err != nil {
		return err
	}
	x.written += int64(size)
	x.files[key] = true
	x.done(name)
	return nil
}

// fill copies exactly size bytes of src into f and sets its permissions. A failure to write is
// the disk's, whereas one to read or a body of another length is the archive's.
func fill(f *os.File, name string, size uint64, executable bool, src io.Reader) error {
	w := &recordingWriter{w: f}
	n, err := io.Copy(w, io.LimitReader(src, int64(size)+1))
	switch {
	case w.err != nil:
		return installFailed("write "+name, w.err)
	case err != nil:
		return invalidArchive("cannot read %q: %v", name, err)
	case uint64(n) != size:
		return invalidArchive("%q has %d bytes, and its header says %d", name, n, size)
	}
	// The permissions are set explicitly because creation honors the umask, which could make
	// the tree unreadable to other users, and because the archive's bits (setuid, group and
	// world write) are not to be trusted.
	mode := os.FileMode(0o644)
	if executable {
		mode = 0o755
	}
	if err := f.Chmod(mode); err != nil {
		return installFailed("set the permissions of "+name, err)
	}
	return nil
}

// count registers one more file or directory created and enforces the limit on them.
func (x *extractor) count() error {
	x.entries++
	if x.entries > x.limits.entries {
		return invalidArchive("more than %d files and directories", x.limits.entries)
	}
	return nil
}

// mkdirs creates dir and the directories above it that do not exist yet, each with mode 0755.
// The elements are walked by offsets into dir and into its lower-cased copy, so that a name
// costs time in proportion to its length and its depth, and no string is joined again.
func (x *extractor) mkdirs(dir string) error {
	lower := strings.ToLower(dir)
	// ToLower keeps the separators, so the elements of both strings correspond.
	start, lowerStart := 0, 0
	for start < len(dir) {
		end, lowerEnd := len(dir), len(lower)
		if n := strings.IndexByte(dir[start:], '/'); n >= 0 {
			end = start + n
		}
		if n := strings.IndexByte(lower[lowerStart:], '/'); n >= 0 {
			lowerEnd = lowerStart + n
		}
		cur, key := dir[:end], lower[:lowerEnd]
		start, lowerStart = end+1, lowerEnd+1

		if x.files[key] {
			return invalidArchive("%q is both a file and a directory", cur)
		}
		if prev, ok := x.dirs[key]; ok {
			if prev != cur {
				return invalidArchive("%q and %q differ only in case", prev, cur)
			}
			continue
		}
		if err := x.count(); err != nil {
			return err
		}
		native := filepath.FromSlash(cur)
		if err := x.root.Mkdir(native, 0o755); err != nil {
			return installFailed("create "+cur, err)
		}
		if err := x.root.Chmod(native, 0o755); err != nil {
			return installFailed("set the permissions of "+cur, err)
		}
		x.dirs[key] = cur
	}
	return nil
}

func (x *extractor) done(name string) {
	if x.afterEntry != nil {
		x.afterEntry(name)
	}
}

// cleanEntryName validates the name of an archive entry and returns it without the trailing
// slash of a directory. A valid name is made of plain elements below the top-level go
// directory. The rules of Windows apply on every system, so that an archive that is not safe
// to extract there is not extracted here either.
func cleanEntryName(raw string, dir bool) (string, error) {
	name := raw
	if dir {
		name = strings.TrimSuffix(name, "/")
	}
	// The cheap checks come first, so that a hostile name costs as little as possible.
	if len(name) > maxNameBytes {
		return "", fmt.Errorf("the name is longer than %d bytes", maxNameBytes)
	}
	if strings.Count(name, "/")+1 > maxNameComponents {
		return "", fmt.Errorf("the name has more than %d components", maxNameComponents)
	}
	if !utf8.ValidString(name) {
		return "", errors.New("the name is not valid UTF-8")
	}
	elems := strings.Split(name, "/")
	for _, elem := range elems {
		if err := validElement(elem); err != nil {
			return "", err
		}
	}
	if elems[0] != topDir {
		return "", errors.New("the entry is not below the go directory")
	}
	if len(elems) == 1 && !dir {
		return "", errors.New("go must be a directory")
	}
	// The element rules above already reject everything IsLocal would (empty and dot elements,
	// colons, backslashes, a leading separator), so this cannot fire today. It stays as defense
	// in depth, since os.Root is then the only other barrier.
	if !filepath.IsLocal(filepath.FromSlash(name)) {
		return "", errors.New("the path is not local")
	}
	return name, nil
}

// validElement checks one element of an entry name.
func validElement(elem string) error {
	switch {
	case elem == "":
		return errors.New("a path element is empty")
	case elem == "." || elem == "..":
		return errors.New("a path element is a dot or two dots")
	case len(elem) > 255:
		return errors.New("a path element is longer than 255 bytes")
	case strings.HasSuffix(elem, ".") || strings.HasSuffix(elem, " "):
		return errors.New("a path element ends in a dot or a space")
	}
	for _, r := range elem {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*\`, r) {
			return fmt.Errorf("a path element has the character %q", r)
		}
	}
	if isDeviceName(elem) {
		return errors.New("a path element is a Windows device name")
	}
	return nil
}

// isDeviceName reports whether Windows treats elem as a device, which it does for the part
// before the first dot, whatever the case.
func isDeviceName(elem string) bool {
	base, _, _ := strings.Cut(elem, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	if strings.HasPrefix(base, "COM") || strings.HasPrefix(base, "LPT") {
		n := base[len("COM"):]
		return (len(n) == 1 && n[0] >= '0' && n[0] <= '9') || n == "¹" || n == "²" || n == "³"
	}
	return false
}

// ctxReader fails reads once ctx is done, so that cancellation also stops a large file.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// recordingWriter remembers the error of the writer it wraps, to tell it from a read error.
type recordingWriter struct {
	w   io.Writer
	err error
}

func (r *recordingWriter) Write(p []byte) (int, error) {
	n, err := r.w.Write(p)
	if err != nil && r.err == nil {
		r.err = err
	}
	return n, err
}

// errStreamTooLarge is what a capReader fails with.
var errStreamTooLarge = errors.New("the decompressed data exceeds the limit")

// capReader fails once more than left bytes have been read from r.
type capReader struct {
	r    io.Reader
	left int64
}

func (c *capReader) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, errStreamTooLarge
	}
	if int64(len(p)) > c.left+1 {
		p = p[:c.left+1] // one byte past the cap is enough to tell
	}
	n, err := c.r.Read(p)
	c.left -= int64(n)
	if c.left < 0 {
		return 0, errStreamTooLarge
	}
	return n, err
}
