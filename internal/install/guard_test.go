package install

import (
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestArchiveGuard(t *testing.T) {
	t.Parallel()

	goRoot := func(t *testing.T, f *archiveFixture) string {
		f.writeGoRoot(t, f.goroot, "go1.27.5")
		return f.goroot
	}
	// withFile adds a file below the Go root that setup creates.
	withFile := func(name, content string) func(*testing.T, *archiveFixture) string {
		return func(t *testing.T, f *archiveFixture) string {
			f.writeGoRoot(t, f.goroot, "go1.27.5")
			archiveWrite(t, filepath.Join(f.goroot, name), content, 0o644)
			return f.goroot
		}
	}
	// version creates a tree whose only files are VERSION and bin/go.
	version := func(content string) func(*testing.T, *archiveFixture) string {
		return func(t *testing.T, f *archiveFixture) string {
			archiveWrite(t, filepath.Join(f.goroot, "VERSION"), content, 0o644)
			archiveWrite(t, filepath.Join(f.goroot, "bin", archiveGoName), "go", 0o755)
			return f.goroot
		}
	}
	rootOf := func(t *testing.T, f *archiveFixture) string {
		return filepath.VolumeName(f.base) + string(filepath.Separator)
	}

	tests := []struct {
		name  string
		goos  string
		setup func(t *testing.T, f *archiveFixture) string
		// home replaces the home directory lookup when set.
		home func(f *archiveFixture) (string, error)
		// optHome is the Home option, empty when nil.
		optHome func(t *testing.T, f *archiveFixture) string
		// resolved is the expected resolved path; the fixture's GOROOT when nil.
		resolved func(f *archiveFixture) string
		want     GOROOTState
		wantErr  error  // nil means the target is accepted
		msg      string // part of the error message, when set
	}{
		{name: "absent", want: GOROOTAbsent, setup: func(t *testing.T, f *archiveFixture) string { return f.goroot }},
		{name: "absent with a trailing separator", want: GOROOTAbsent, setup: func(t *testing.T, f *archiveFixture) string {
			return f.goroot + string(filepath.Separator)
		}},
		{name: "absent with dot segments", want: GOROOTAbsent, setup: func(t *testing.T, f *archiveFixture) string {
			return filepath.Join(f.parent, "x", "..", ".", "go")
		}},
		{
			name: "absent below a symbolic link", want: GOROOTAbsent,
			setup: func(t *testing.T, f *archiveFixture) string {
				link := filepath.Join(f.base, "alias")
				archiveMakeLink(t, f.parent, link)
				return filepath.Join(link, "go")
			},
		},
		{
			name: "absent with a missing parent", wantErr: ErrInstallFailed,
			setup: func(t *testing.T, f *archiveFixture) string { return filepath.Join(f.base, "missing", "go") },
		},
		{
			name: "empty directory", want: GOROOTEmpty,
			setup: func(t *testing.T, f *archiveFixture) string {
				if err := os.Mkdir(f.goroot, 0o755); err != nil {
					t.Fatal(err)
				}
				return f.goroot
			},
		},
		{name: "recognized Go root", want: GOROOTRecognized, setup: goRoot},
		{name: "VERSION without a line break", want: GOROOTRecognized, setup: version("go1.20")},
		{name: "release candidate", want: GOROOTRecognized, setup: version("go1.28rc1\ntime x\n")},
		{name: "a major version with the highest digit", want: GOROOTRecognized, setup: version("go9.0\n")},
		{
			name: "recognized Go root through a symbolic link", want: GOROOTRecognized,
			setup: func(t *testing.T, f *archiveFixture) string {
				real := filepath.Join(f.base, "real-go")
				f.writeGoRoot(t, real, "go1.27.5")
				archiveMakeLink(t, real, f.goroot)
				return f.goroot
			},
			resolved: func(f *archiveFixture) string { return filepath.Join(f.base, "real-go") },
		},
		{
			name: "directory that is not Go", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "documents", "taxes.txt"), "x", 0o644)
				return f.goroot
			},
		},
		{
			name: "regular file", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, f.goroot, "x", 0o644)
				return f.goroot
			},
		},
		{name: "VERSION of another tool", wantErr: ErrUnsafeGOROOT, setup: version("node-v20.1.0\n")},
		{name: "VERSION that only starts with go", wantErr: ErrUnsafeGOROOT, setup: version("gopher\n")},
		{name: "VERSION with a symbol after go", wantErr: ErrUnsafeGOROOT, setup: version("go-1\n")},
		{name: "VERSION that ends in o and a digit", wantErr: ErrUnsafeGOROOT, setup: version("xo1.2\n")},
		{name: "VERSION that starts with g and a digit", wantErr: ErrUnsafeGOROOT, setup: version("gx1.2\n")},
		{
			name: "symbolic link loop", wantErr: ErrUnsafeGOROOT, msg: "cannot be resolved",
			setup: func(t *testing.T, f *archiveFixture) string {
				a, b := filepath.Join(f.base, "loop-a"), filepath.Join(f.base, "loop-b")
				archiveMakeLink(t, b, a)
				archiveMakeLink(t, a, b)
				return a
			},
		},
		{name: "VERSION that is only go", wantErr: ErrUnsafeGOROOT, setup: version("go")},
		{name: "empty VERSION", wantErr: ErrUnsafeGOROOT, setup: version("")},
		{
			name: "VERSION is a directory", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "bin", archiveGoName), "go", 0o755)
				if err := os.MkdirAll(filepath.Join(f.goroot, "VERSION"), 0o755); err != nil {
					t.Fatal(err)
				}
				return f.goroot
			},
		},
		{
			name: "no VERSION", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "bin", archiveGoName), "go", 0o755)
				return f.goroot
			},
		},
		{
			name: "no go binary", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "VERSION"), "go1.27.5\n", 0o644)
				return f.goroot
			},
		},
		{
			name: "go binary is a directory", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "VERSION"), "go1.27.5\n", 0o644)
				if err := os.MkdirAll(filepath.Join(f.goroot, "bin", archiveGoName), 0o755); err != nil {
					t.Fatal(err)
				}
				return f.goroot
			},
		},
		{name: "source checkout", wantErr: ErrUnsafeGOROOT, setup: withFile(".git/HEAD", "ref: refs/heads/master\n")},
		{name: "source worktree", wantErr: ErrUnsafeGOROOT, setup: withFile(".git", "gitdir: /elsewhere\n")},
		{
			name: "windows binary", goos: "windows", want: GOROOTRecognized,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "VERSION"), "go1.27.5\n", 0o644)
				archiveWrite(t, filepath.Join(f.goroot, "bin", "go.exe"), "go", 0o755)
				return f.goroot
			},
		},
		{
			name: "windows needs go.exe", goos: "windows", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "VERSION"), "go1.27.5\n", 0o644)
				archiveWrite(t, filepath.Join(f.goroot, "bin", "go"), "go", 0o755)
				return f.goroot
			},
		},
		{
			name: "unix needs go, not go.exe", goos: "linux", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveWrite(t, filepath.Join(f.goroot, "VERSION"), "go1.27.5\n", 0o644)
				archiveWrite(t, filepath.Join(f.goroot, "bin", "go.exe"), "go", 0o755)
				return f.goroot
			},
		},
		{name: "filesystem root", wantErr: ErrUnsafeGOROOT, msg: "filesystem root", setup: rootOf},
		{
			name: "home directory", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "home directory that holds a Go root", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				f.writeGoRoot(t, f.home, "go1.27.5")
				return f.home
			},
		},
		{
			name: "home directory through a symbolic link", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveMakeLink(t, f.home, f.goroot)
				return f.goroot
			},
		},
		{
			name: "home directory not known for an existing Go root", want: GOROOTRecognized,
			home:  func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			setup: goRoot,
		},
		{
			name: "Home option", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home:    func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			optHome: func(t *testing.T, f *archiveFixture) string { return f.home },
			setup:   func(t *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "Home option that differs from the home directory", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home:    func(f *archiveFixture) (string, error) { return f.parent, nil },
			optHome: func(t *testing.T, f *archiveFixture) string { return f.home },
			setup:   func(t *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "home directory that differs from the Home option", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home:    func(f *archiveFixture) (string, error) { return f.home, nil },
			optHome: func(t *testing.T, f *archiveFixture) string { return f.parent },
			setup:   func(t *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "Home option spelled through a symbolic link", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home: func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			optHome: func(t *testing.T, f *archiveFixture) string {
				link := filepath.Join(f.base, "home-link")
				archiveMakeLink(t, f.home, link)
				return link
			},
			setup: func(t *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "Home option spelled with dot segments", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home: func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			optHome: func(t *testing.T, f *archiveFixture) string {
				return filepath.Join(f.parent, "..", ".", "home") + string(filepath.Separator)
			},
			setup: func(t *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "target that is a symbolic link to the Home option", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home:    func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			optHome: func(t *testing.T, f *archiveFixture) string { return f.home },
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveMakeLink(t, f.home, f.goroot)
				return f.goroot
			},
		},
		{
			name: "Home option that holds a Go root", wantErr: ErrUnsafeGOROOT, msg: "home directory",
			home:    func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			optHome: func(t *testing.T, f *archiveFixture) string { return f.home },
			setup: func(t *testing.T, f *archiveFixture) string {
				f.writeGoRoot(t, f.home, "go1.27.5")
				return f.home
			},
		},
		{
			name: "Home option that does not exist", want: GOROOTRecognized,
			home:    func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			optHome: func(t *testing.T, f *archiveFixture) string { return filepath.Join(f.base, "nowhere") },
			setup:   goRoot,
		},
		{
			name: "Home option of another directory", want: GOROOTRecognized,
			optHome: func(t *testing.T, f *archiveFixture) string { return f.parent },
			setup: func(t *testing.T, f *archiveFixture) string {
				f.writeGoRoot(t, f.goroot, "go1.27.5")
				return f.goroot
			},
		},
		{
			name: "home directory not known", want: GOROOTAbsent,
			home:  func(*archiveFixture) (string, error) { return "", errors.New("$HOME is not defined") },
			setup: func(t *testing.T, f *archiveFixture) string { return f.goroot },
		},
		{
			name: "dangling symbolic link", wantErr: ErrUnsafeGOROOT,
			setup: func(t *testing.T, f *archiveFixture) string {
				archiveMakeLink(t, filepath.Join(f.base, "gone"), f.goroot)
				return f.goroot
			},
		},
		{name: "empty path", wantErr: ErrUnsafeGOROOT, msg: "the path is empty", setup: func(*testing.T, *archiveFixture) string { return "" }},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			i := f.installer()
			if tc.goos != "" {
				i.goos = tc.goos
			}
			if tc.home != nil {
				i.homeDir = func() (string, error) { return tc.home(f) }
			}
			path := tc.setup(t, f)
			var home string
			if tc.optHome != nil {
				home = tc.optHome(t, f)
			}

			got, state, err := i.guard(path, home)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("guard(%q) error = %v, want %v", path, err, tc.wantErr)
				}
				if tc.msg != "" && !strings.Contains(err.Error(), tc.msg) {
					t.Errorf("guard(%q) error = %v, want it to mention %q", path, err, tc.msg)
				}
				if tc.wantErr == ErrInstallFailed && errors.Is(err, ErrUnsafeGOROOT) {
					t.Errorf("guard(%q) error = %v, want an error that is not ErrUnsafeGOROOT", path, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("guard(%q) failed: %v", path, err)
			}
			want := f.goroot
			if tc.resolved != nil {
				want = tc.resolved(f)
			}
			if got != want || state != tc.want {
				t.Errorf("guard(%q) = (%q, %v), want (%q, %v)", path, got, state, want, tc.want)
			}
		})
	}
}

// TestArchiveGuardRelativePath checks that relative paths are made absolute against the
// working directory, which is why the test cannot run in parallel.
func TestArchiveGuardRelativePath(t *testing.T) {
	f := newArchiveFixture(t)
	f.writeGoRoot(t, f.goroot, "go1.27.5")
	t.Chdir(f.parent)

	for _, path := range []string{"go", "./go/", "../work/go", "x/../go"} {
		got, state, err := f.installer().guard(path, "")
		if err != nil || got != f.goroot || state != GOROOTRecognized {
			t.Errorf("guard(%q) = (%q, %v, %v), want (%q, recognized, nil)", path, got, state, err, f.goroot)
		}
	}
}

// TestGuardGOROOT covers the exported entry point, which uses the real home directory.
func TestGuardGOROOT(t *testing.T) {
	f := newArchiveFixture(t)
	got, state, err := GuardGOROOT(f.goroot, "")
	if err != nil || got != f.goroot || state != GOROOTAbsent {
		t.Errorf("GuardGOROOT(%q) = (%q, %v, %v), want (%q, absent, nil)", f.goroot, got, state, err, f.goroot)
	}
	if _, _, err := GuardGOROOT("", ""); !errors.Is(err, ErrUnsafeGOROOT) {
		t.Errorf("GuardGOROOT(\"\") error = %v, want ErrUnsafeGOROOT", err)
	}
	if _, _, err := GuardGOROOT(f.home, f.home); !errors.Is(err, ErrUnsafeGOROOT) {
		t.Errorf("GuardGOROOT(home, home) error = %v, want ErrUnsafeGOROOT", err)
	}
}

// statInfo is a made-up description of a file, owned by uid unless noOwner; see statOwner.
type statInfo struct {
	name    string
	mode    fs.FileMode
	uid     int
	noOwner bool
}

func (s statInfo) Name() string       { return s.name }
func (s statInfo) Size() int64        { return 0 }
func (s statInfo) Mode() fs.FileMode  { return s.mode }
func (s statInfo) ModTime() time.Time { return time.Time{} }
func (s statInfo) IsDir() bool        { return s.mode.IsDir() }
func (s statInfo) Sys() any           { return nil }

// statOwner tells the owner of a statInfo, and of nothing else.
func statOwner(info fs.FileInfo) (int, bool) {
	s, ok := info.(statInfo)
	return s.uid, ok && !s.noOwner
}

// statTree returns an lstat that answers from tree, whose keys are Unix paths, and records the
// paths it is asked about.
func statTree(tree map[string]statInfo, asked *[]string) func(string) (fs.FileInfo, error) {
	return func(name string) (fs.FileInfo, error) {
		*asked = append(*asked, name)
		for p, info := range tree {
			if testAbs(p) == name {
				return info, nil
			}
		}
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
	}
}

// TestUntrustedDir checks the walk from a directory up to the root of the file system, with
// made-up owners and modes.
func TestUntrustedDir(t *testing.T) {
	t.Parallel()

	const user = 1000
	dir := func(uid int, mode fs.FileMode) statInfo { return statInfo{mode: fs.ModeDir | mode, uid: uid} }
	safe := map[string]statInfo{"/": dir(0, 0o755), "/usr": dir(0, 0o755), "/usr/local": dir(0, 0o755)}
	with := func(p string, info statInfo) map[string]statInfo {
		tree := maps.Clone(safe)
		tree[p] = info
		return tree
	}
	without := func(p string) map[string]statInfo {
		tree := maps.Clone(safe)
		delete(tree, p)
		return tree
	}
	tests := []struct {
		name      string
		tree      map[string]statInfo
		trusted   int
		want      string // the directory named, "" for none
		wantMsg   string
		wantErr   bool
		wantAsked []string
	}{
		{name: "everything root's", tree: safe, wantAsked: []string{"/usr/local", "/usr", "/"}},
		{name: "readable by all and private", tree: with("/usr", dir(0, 0o700)), wantAsked: []string{"/usr/local", "/usr", "/"}},
		{name: "shared and sticky", tree: with("/usr", dir(0, 0o777|fs.ModeSticky))},
		{name: "the directory itself of a user", tree: with("/usr/local", dir(user, 0o755)), want: "/usr/local", wantMsg: "owned by user 1000",
			wantAsked: []string{"/usr/local"}},
		{name: "a directory above of a user", tree: with("/usr", dir(user, 0o755)), want: "/usr", wantMsg: "owned by user 1000"},
		{name: "the root writable by its group", tree: with("/", dir(0, 0o775)), want: "/", wantMsg: "writable by its group or by others"},
		{name: "a directory above writable only by others", tree: with("/usr", dir(0, 0o702)), want: "/usr", wantMsg: "writable by its group or by others"},
		{name: "a directory above writable only by its group", tree: with("/usr", dir(0, 0o720)), want: "/usr", wantMsg: "writable by its group or by others"},
		{name: "a link above", tree: with("/usr", statInfo{mode: fs.ModeSymlink | 0o777}), want: "/usr", wantMsg: "not a directory"},
		{name: "the trusted user's", tree: with("/usr", dir(user, 0o700)), trusted: user},
		{name: "another user than the trusted one", tree: with("/usr", dir(2000, 0o700)), trusted: user, want: "/usr", wantMsg: "owned by user 2000"},
		{name: "owner unknown", tree: map[string]statInfo{"/usr/local": {mode: fs.ModeDir | 0o777, noOwner: true}}, wantAsked: []string{"/usr/local"}},
		{name: "owner unknown, not a directory", tree: map[string]statInfo{"/usr/local": {mode: 0o644, noOwner: true}}, want: "/usr/local",
			wantMsg: "not a directory", wantAsked: []string{"/usr/local"}},
		{name: "cannot be inspected", tree: without("/usr"), wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var asked []string
			reason, err := untrustedDir(testAbs("/usr/local"), statTree(tc.tree, &asked), statOwner, tc.trusted)
			switch {
			case tc.wantErr:
				if !errors.Is(err, ErrInstallFailed) || !errors.Is(err, fs.ErrNotExist) || reason != "" {
					t.Errorf("untrustedDir() = %q, %v; want ErrInstallFailed wrapping the error of lstat", reason, err)
				}
			case err != nil:
				t.Fatalf("untrustedDir() error = %v", err)
			case tc.want == "" && reason != "":
				t.Errorf("untrustedDir() = %q, want every directory trusted", reason)
			case tc.want != "" && (!strings.HasPrefix(reason, testAbs(tc.want)+" ") || !strings.Contains(reason, tc.wantMsg)):
				t.Errorf("untrustedDir() = %q, want %s named as %q", reason, testAbs(tc.want), tc.wantMsg)
			}
			if tc.wantAsked != nil {
				want := make([]string, len(tc.wantAsked))
				for i, p := range tc.wantAsked {
					want[i] = testAbs(p)
				}
				if !slices.Equal(asked, want) {
					t.Errorf("inspected %q, want %q", asked, want)
				}
			}
		})
	}
}

// TestArchiveGuardTrustsTheDirectoriesAbove checks that a run as root refuses a target below a
// directory that someone else can change, however far above the parent it is.
func TestArchiveGuardTrustsTheDirectoriesAbove(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		euid     int
		lstatErr error // of the directory above the parent
		wantErr  error
		wantMsg  string
	}{
		{name: "root", euid: 0, wantErr: ErrUnsafeGOROOT, wantMsg: " is owned by user 1000"},
		{name: "a user", euid: 1000},
		{name: "root, the directory above cannot be inspected", euid: 0, lstatErr: fs.ErrPermission, wantErr: fs.ErrPermission, wantMsg: ": lstat "},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			f.writeGoRoot(t, f.goroot, "go1.27.0")
			i := f.installer()
			i.euid = func() int { return tc.euid }
			// The parent is root's and private; the directory above it is a user's.
			i.ownerOf = statOwner
			i.lstat = func(name string) (fs.FileInfo, error) {
				switch name {
				case f.parent:
					return statInfo{name: "work", mode: fs.ModeDir | 0o755}, nil
				case f.base:
					if tc.lstatErr != nil {
						return nil, &fs.PathError{Op: "lstat", Path: name, Err: tc.lstatErr}
					}
					return statInfo{name: filepath.Base(f.base), mode: fs.ModeDir | 0o755, uid: 1000}, nil
				}
				return statInfo{name: filepath.Base(name), mode: fs.ModeDir | 0o755}, nil
			}

			_, _, err := i.guard(f.goroot, "")

			switch {
			case tc.wantErr == nil:
				if err != nil {
					t.Errorf("guard failed: %v", err)
				}
			case !errors.Is(err, tc.wantErr) || !strings.Contains(err.Error(), f.base+tc.wantMsg):
				t.Errorf("guard error = %v, want %v naming %s", err, tc.wantErr, f.base)
			case tc.lstatErr != nil && !errors.Is(err, ErrInstallFailed):
				t.Errorf("guard error = %v, want ErrInstallFailed", err)
			}
		})
	}
}
