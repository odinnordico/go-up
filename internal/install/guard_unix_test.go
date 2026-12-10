//go:build unix

package install

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestArchiveGuardParentTrust checks the extra care taken when the installation runs as root:
// the directory that holds GOROOT is where the staging directory and the backup live, so
// another user who can write there could swap them for their own. A run by a user is not
// subject to it, since a parent shared with a group is normal there. The mode is the real mode
// of a directory; who is root and who owns it are injected.
func TestArchiveGuardParentTrust(t *testing.T) {
	t.Parallel()

	const (
		root  = 0
		other = 1000
	)
	tests := []struct {
		name    string
		euid    int
		owner   int
		unknown bool // the owner cannot be told
		mode    os.FileMode
		wantErr bool
		msg     string
	}{
		{name: "root, owned by root, private", euid: root, owner: root, mode: 0o700},
		{name: "root, owned by root, readable by all", euid: root, owner: root, mode: 0o755},
		{name: "root, owned by root, writable by the group", euid: root, owner: root, mode: 0o775, wantErr: true, msg: "writable by its group or by others"},
		{name: "root, owned by root, writable only by the group", euid: root, owner: root, mode: 0o720, wantErr: true, msg: "writable by its group or by others"},
		{name: "root, owned by root, writable by others", euid: root, owner: root, mode: 0o757, wantErr: true, msg: "writable by its group or by others"},
		{name: "root, owned by root, writable only by others", euid: root, owner: root, mode: 0o702, wantErr: true, msg: "writable by its group or by others"},
		{name: "root, owned by root, writable by all and sticky", euid: root, owner: root, mode: 0o777 | os.ModeSticky},
		{name: "root, owned by root, writable by the group and sticky", euid: root, owner: root, mode: 0o775 | os.ModeSticky},
		{name: "root, owned by a user, private", euid: root, owner: other, mode: 0o700, wantErr: true, msg: "owned by user 1000"},
		{name: "root, owned by a user, readable by all", euid: root, owner: other, mode: 0o755, wantErr: true, msg: "owned by user 1000"},
		{name: "root, owner not known", euid: root, unknown: true, mode: 0o777},
		{name: "a user, owned by a user, writable by all", euid: other, owner: other, mode: 0o777},
		{name: "a user, owned by another user, writable by the group", euid: other, owner: 2000, mode: 0o775},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, target := range []archiveTarget{targetAbsent, targetRoot} {
				f := newArchiveFixture(t)
				f.prepare(t, target)
				if err := os.Chmod(f.parent, tc.mode); err != nil {
					t.Fatal(err)
				}
				i := f.installer()
				i.euid = func() int { return tc.euid }
				i.ownerOf = func(fs.FileInfo) (int, bool) { return tc.owner, !tc.unknown }
				i.lstat = lstatTrustingAbove(f.parent)

				_, _, err := i.guard(f.goroot, "")

				if !tc.wantErr {
					if err != nil {
						t.Errorf("%s: guard failed: %v", target, err)
					}
					continue
				}
				if !errors.Is(err, ErrUnsafeGOROOT) || !strings.Contains(err.Error(), tc.msg) || !strings.Contains(err.Error(), f.parent) {
					t.Errorf("%s: guard error = %v, want ErrUnsafeGOROOT naming %s and saying %q", target, err, f.parent, tc.msg)
				}
			}
		})
	}
}

// TestArchiveInstallRefusesAParentOthersCanWrite replays the attack the check is for: someone
// who can write in the parent of GOROOT replaces the staging directory after it was extracted
// and before it is moved into place, so that what runs as root is theirs. The installation as
// root must refuse before it extracts anything.
func TestArchiveInstallRefusesAParentOthersCanWrite(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.writeGoRoot(t, f.goroot, "go1.20")
	if err := os.Chmod(f.parent, 0o777); err != nil {
		t.Fatal(err)
	}
	i := f.installer()
	i.euid = func() int { return 0 }
	i.ownerOf = func(fs.FileInfo) (int, bool) { return 0, true }
	extracted, ran := false, false
	i.afterEntry = func(string) { extracted = true }
	opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
	opts.RunGoVersion = func(context.Context, string) (string, error) { ran = true; return "go1.27.5", nil }
	before := f.snapshot(t)

	_, err := i.install(t.Context(), opts)

	if !errors.Is(err, ErrUnsafeGOROOT) {
		t.Errorf("install error = %v, want ErrUnsafeGOROOT", err)
	}
	if extracted || ran {
		t.Errorf("the installation went on (extracted %v, ran go %v) in a directory others can write", extracted, ran)
	}
	archiveCompareSnapshots(t, before, f.snapshot(t))
}

// TestArchiveInstallAsAUserInASharedParent checks that the same parent is fine for a user.
func TestArchiveInstallAsAUserInASharedParent(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.writeGoRoot(t, f.goroot, "go1.20")
	if err := os.Chmod(f.parent, 0o777); err != nil {
		t.Fatal(err)
	}
	i := f.installer()
	i.euid = func() int { return 1000 }
	i.ownerOf = func(fs.FileInfo) (int, bool) { return 0, true }

	if _, err := i.install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")); err != nil {
		t.Errorf("install failed: %v", err)
	}
}

// TestArchiveGuardResolveFailures checks that a path that cannot be resolved because of the
// system, as opposed to what the path is, is a failure of the installation that keeps the
// system's error: whoever elevates on fs.ErrPermission depends on it.
func TestArchiveGuardResolveFailures(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		wantPerm bool
		skipRoot bool
		setup    func(t *testing.T, f *archiveFixture) string
	}{
		{
			name: "an ancestor that cannot be entered", wantPerm: true, skipRoot: true,
			setup: func(t *testing.T, f *archiveFixture) string {
				outer := filepath.Join(f.base, "locked")
				inner := filepath.Join(outer, "work")
				if err := os.MkdirAll(inner, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(outer, 0o000); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(outer, 0o755) })
				return filepath.Join(inner, "go")
			},
		},
		{
			name: "a path below a regular file",
			setup: func(t *testing.T, f *archiveFixture) string {
				file := filepath.Join(f.base, "plain")
				archiveWrite(t, file, "x", 0o644)
				return filepath.Join(file, "go")
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.skipRoot && os.Geteuid() == 0 {
				t.Skip("root ignores directory permissions")
			}
			f := newArchiveFixture(t)
			path := tc.setup(t, f)

			_, _, guardErr := f.installer().guard(path, "")
			_, leftoversErr := FindLeftovers(path)

			for name, err := range map[string]error{"guard": guardErr, "FindLeftovers": leftoversErr} {
				if !errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrUnsafeGOROOT) {
					t.Errorf("%s error = %v, want ErrInstallFailed and not ErrUnsafeGOROOT", name, err)
				}
				if tc.wantPerm && !errors.Is(err, fs.ErrPermission) {
					t.Errorf("%s error = %v, want it to wrap fs.ErrPermission", name, err)
				}
			}
		})
	}
}

// lstatTrustingAbove returns an lstat that describes the directories above dir as directories
// of root that only root can write, whatever they really are, and everything else as it is: a
// test then decides the trust of what it creates, whatever the system's temporary directory.
func lstatTrustingAbove(dir string) func(string) (fs.FileInfo, error) {
	above := map[string]bool{}
	for d := filepath.Dir(dir); ; d = filepath.Dir(d) {
		above[d] = true
		if filepath.Dir(d) == d {
			break
		}
	}
	return func(name string) (fs.FileInfo, error) {
		if above[name] {
			return statInfo{name: filepath.Base(name), mode: fs.ModeDir | 0o755}, nil
		}
		return os.Lstat(name)
	}
}
