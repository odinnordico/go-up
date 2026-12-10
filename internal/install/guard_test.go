package install

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
