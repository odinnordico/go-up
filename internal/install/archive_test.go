package install

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// archiveTrace records what an installation does, in order, through the installer's seams.
type archiveTrace struct {
	events []string
}

func (a *archiveTrace) add(event string) { a.events = append(a.events, event) }

// collapsed returns the events with each run of "extract" reduced to one.
func (a *archiveTrace) collapsed() []string {
	return slices.CompactFunc(slices.Clone(a.events), func(x, y string) bool { return x == "extract" && y == "extract" })
}

// renameKind names a rename of the installation: moving GOROOT aside, moving the staged tree
// in, or putting the backup back.
func (f *archiveFixture) renameKind(oldpath, newpath string) string {
	switch {
	case oldpath == f.goroot && strings.HasPrefix(filepath.Base(newpath), backupPrefix):
		return "aside"
	case newpath == f.goroot && strings.HasPrefix(filepath.Base(filepath.Dir(oldpath)), stagingPrefix):
		return "install"
	case newpath == f.goroot && strings.HasPrefix(filepath.Base(oldpath), backupPrefix):
		return "restore"
	}
	return "other"
}

func (f *archiveFixture) removeKind(path string) string {
	switch {
	case path == f.goroot:
		return "goroot"
	case strings.HasPrefix(filepath.Base(path), backupPrefix):
		return "backup"
	case strings.HasPrefix(filepath.Base(path), stagingPrefix):
		return "staging"
	}
	return "other"
}

// archiveFaults says which operations fail. Each function receives the kind of the operation
// ("aside", "install", "restore" for renames; "goroot", "backup", "staging" for removals) and
// returns the error to fail with, or nil to let it proceed.
type archiveFaults struct {
	rename func(kind string) error
	remove func(kind string) error
}

// trace connects the installer's operations to a trace, applying faults.
func (f *archiveFixture) trace(i *archiveInstaller, faults archiveFaults) *archiveTrace {
	tr := &archiveTrace{}
	i.afterEntry = func(string) { tr.add("extract") }
	i.holdSignals = func() func() os.Signal {
		tr.add("hold")
		return func() os.Signal { tr.add("release"); return nil }
	}
	i.syncDisks = func() { tr.add("sync") }
	i.rename = func(oldpath, newpath string) error {
		kind := f.renameKind(oldpath, newpath)
		tr.add("rename:" + kind)
		if faults.rename != nil {
			if err := faults.rename(kind); err != nil {
				return err
			}
		}
		return os.Rename(oldpath, newpath)
	}
	i.removeAll = func(path string) error {
		kind := f.removeKind(path)
		tr.add("remove:" + kind)
		if faults.remove != nil {
			if err := faults.remove(kind); err != nil {
				return err
			}
		}
		return os.RemoveAll(path)
	}
	return tr
}

// failOn returns a fault function that fails the listed kinds.
func failOn(kinds ...string) func(string) error {
	return func(kind string) error {
		if slices.Contains(kinds, kind) {
			return errors.New("refused by the test: " + kind)
		}
		return nil
	}
}

// archiveTarget prepares what is at GOROOT before an installation.
type archiveTarget string

const (
	targetAbsent archiveTarget = "absent"
	targetEmpty  archiveTarget = "empty"
	targetRoot   archiveTarget = "root"
)

func (f *archiveFixture) prepare(t *testing.T, target archiveTarget) {
	t.Helper()
	switch target {
	case targetEmpty:
		if err := os.Mkdir(f.goroot, 0o755); err != nil {
			t.Fatal(err)
		}
	case targetRoot:
		f.writeGoRoot(t, f.goroot, "go1.20")
	}
}

var archiveNewFiles = []string{"VERSION", "bin/" + archiveGoName, "pkg/tool/vet", "src/main.go"}

func TestArchiveInstallSucceeds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		target archiveTarget
		events []string
	}{
		{
			name: "absent target", target: targetAbsent,
			events: []string{"extract", "hold", "rename:install", "version", "release", "remove:staging"},
		},
		{
			name: "empty target", target: targetEmpty,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "sync", "remove:backup", "release", "remove:staging"},
		},
		{
			name: "recognized Go root", target: targetRoot,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "sync", "remove:backup", "release", "remove:staging"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			archiveFormats(t, archiveGoEntries("go1.27.5"), func(t *testing.T, format ArchiveFormat, data []byte) {
				t.Parallel()
				f := newArchiveFixture(t)
				f.prepare(t, tc.target)
				i := f.installer()
				tr := f.trace(i, archiveFaults{})
				opts := f.options(f.artifact(t, data), format, "go1.27.5")
				var binary string
				opts.RunGoVersion = func(_ context.Context, goBinary string) (string, error) {
					tr.add("version")
					binary = goBinary
					return "go1.27.5", nil
				}

				res, err := i.install(t.Context(), opts)
				if err != nil {
					t.Fatalf("install failed: %v", err)
				}
				if res.GOROOT != f.goroot || res.BackupPath != "" || len(res.Warnings) != 0 || res.Signal != nil {
					t.Errorf("result = %+v, want only GOROOT %q", res, f.goroot)
				}
				if want := i.goBinary(f.goroot); binary != want {
					t.Errorf("go was run as %q, want %q", binary, want)
				}
				if got := tr.collapsed(); !slices.Equal(got, tc.events) {
					t.Errorf("operations = %q, want %q", got, tc.events)
				}
				if got := archiveFiles(t, f.goroot); !slices.Equal(got, archiveNewFiles) {
					t.Errorf("installed files = %q, want %q (stale files must be gone)", got, archiveNewFiles)
				}
				if got := archiveLeftovers(t, f.parent); len(got) != 0 {
					t.Errorf("left behind: %q", got)
				}
				if body, _ := os.ReadFile(filepath.Join(f.base, "canary.txt")); string(body) != "canary" {
					t.Errorf("a file outside the installation changed")
				}
			})
		})
	}
}

// TestArchiveInstallThroughSymbolicLink checks that a link at GOROOT stays a link to the
// replaced tree.
func TestArchiveInstallThroughSymbolicLink(t *testing.T) {
	t.Parallel()
	f := newArchiveFixture(t)
	real := filepath.Join(f.base, "real-go")
	f.writeGoRoot(t, real, "go1.20")
	archiveMakeLink(t, real, f.goroot)

	res, err := f.installer().install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))
	if err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if res.GOROOT != real {
		t.Errorf("GOROOT = %q, want the resolved %q", res.GOROOT, real)
	}
	if target, err := os.Readlink(f.goroot); err != nil || target != real {
		t.Errorf("link = (%q, %v), want a link to %q", target, err, real)
	}
	if got := archiveFiles(t, real); !slices.Equal(got, archiveNewFiles) {
		t.Errorf("installed files = %q, want %q", got, archiveNewFiles)
	}
	if got := archiveLeftovers(t, f.base); len(got) != 0 {
		t.Errorf("left behind: %q", got)
	}
}

func TestArchiveInstallFailures(t *testing.T) {
	t.Parallel()

	mismatch := func(context.Context, string) (string, error) { return "go1.26.0", nil }
	cannotRun := errors.New("cannot run")
	tests := []struct {
		name       string
		target     archiveTarget
		faults     archiveFaults
		run        func(context.Context, string) (string, error) // nil reports the target version
		wantErrs   []error
		unchanged  bool // the tree is exactly as before
		backupKept bool // the previous installation is left in a backup
		events     []string
		message    string // part of the error message, when set
	}{
		{
			name: "moving GOROOT aside fails", target: targetRoot, faults: archiveFaults{rename: failOn("aside")},
			wantErrs: []error{ErrInstallFailed}, unchanged: true,
			events: []string{"extract", "hold", "rename:aside", "release", "remove:staging"},
		},
		{
			name: "moving the new tree in fails", target: targetRoot, faults: archiveFaults{rename: failOn("install")},
			wantErrs: []error{ErrInstallFailed}, unchanged: true,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "rename:restore", "release", "remove:staging"},
		},
		{
			name: "moving the new tree into an absent target fails", target: targetAbsent, faults: archiveFaults{rename: failOn("install")},
			wantErrs: []error{ErrInstallFailed}, unchanged: true,
			events: []string{"extract", "hold", "rename:install", "release", "remove:staging"},
		},
		{
			name: "moving the new tree in and restoring both fail", target: targetRoot, faults: archiveFaults{rename: failOn("install", "restore")},
			wantErrs: []error{ErrRollbackFailed, ErrInstallFailed}, backupKept: true, message: "refused by the test: restore",
			events: []string{"extract", "hold", "rename:aside", "rename:install", "rename:restore", "release", "remove:staging"},
		},
		{
			name: "another version", target: targetRoot, run: mismatch,
			wantErrs: []error{ErrVerificationFailed}, unchanged: true, message: `"go1.26.0"`,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "remove:goroot", "rename:restore", "release", "remove:staging"},
		},
		{
			name: "another version over an empty directory", target: targetEmpty, run: mismatch,
			wantErrs: []error{ErrVerificationFailed}, unchanged: true,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "remove:goroot", "rename:restore", "release", "remove:staging"},
		},
		{
			name: "another version without a previous tree", target: targetAbsent, run: mismatch,
			wantErrs: []error{ErrVerificationFailed}, unchanged: true,
			events: []string{"extract", "hold", "rename:install", "version", "remove:goroot", "release", "remove:staging"},
		},
		{
			name: "go cannot run", target: targetRoot,
			run:      func(context.Context, string) (string, error) { return "", cannotRun },
			wantErrs: []error{ErrVerificationFailed, cannotRun}, unchanged: true,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "remove:goroot", "rename:restore", "release", "remove:staging"},
		},
		{
			name: "another version and the restore fails", target: targetRoot, run: mismatch, faults: archiveFaults{rename: failOn("restore")},
			wantErrs: []error{ErrRollbackFailed, ErrVerificationFailed}, backupKept: true,
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "remove:goroot", "rename:restore", "release", "remove:staging"},
		},
		{
			name: "another version and the new tree cannot be removed", target: targetRoot, run: mismatch, faults: archiveFaults{remove: failOn("goroot")},
			wantErrs: []error{ErrRollbackFailed, ErrVerificationFailed}, backupKept: true, message: "refused by the test: goroot",
			events: []string{"extract", "hold", "rename:aside", "rename:install", "version", "remove:goroot", "release", "remove:staging"},
		},
		{
			name: "another version, nothing to restore and the new tree cannot be removed", target: targetAbsent, run: mismatch, faults: archiveFaults{remove: failOn("goroot")},
			wantErrs: []error{ErrRollbackFailed, ErrVerificationFailed},
			events:   []string{"extract", "hold", "rename:install", "version", "remove:goroot", "release", "remove:staging"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			f.prepare(t, tc.target)
			i := f.installer()
			tr := f.trace(i, tc.faults)
			opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
			run := tc.run
			if run == nil {
				run = archiveReports("go1.27.5")
			}
			opts.RunGoVersion = func(ctx context.Context, bin string) (string, error) {
				tr.add("version")
				return run(ctx, bin)
			}
			before := f.snapshot(t)

			res, err := i.install(t.Context(), opts)

			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Errorf("error = %v, want it to wrap %v", err, want)
				}
			}
			if tc.message != "" && (err == nil || !strings.Contains(err.Error(), tc.message)) {
				t.Errorf("error = %v, want it to mention %q", err, tc.message)
			}
			if got := tr.collapsed(); !slices.Equal(got, tc.events) {
				t.Errorf("operations = %q, want %q", got, tc.events)
			}
			if tc.unchanged {
				archiveCompareSnapshots(t, before, f.snapshot(t))
			}
			if tc.backupKept {
				backups := archiveLeftovers(t, f.parent)
				if len(backups) != 1 || !strings.HasPrefix(backups[0], backupPrefix) {
					t.Fatalf("directories next to GOROOT = %q, want exactly the backup", backups)
				}
				if want := filepath.Join(f.parent, backups[0]); res.BackupPath != want {
					t.Errorf("BackupPath = %q, want %q", res.BackupPath, want)
				}
				if err != nil && !strings.Contains(err.Error(), res.BackupPath) {
					t.Errorf("error = %v, want it to name the backup %q", err, res.BackupPath)
				}
				if got := archiveFiles(t, res.BackupPath); !slices.Contains(got, "VERSION") {
					t.Errorf("the backup holds %q, want the previous installation", got)
				}
			} else if res.BackupPath != "" {
				t.Errorf("BackupPath = %q, want none", res.BackupPath)
			}
			if res.GOROOT != f.goroot {
				t.Errorf("GOROOT = %q, want %q", res.GOROOT, f.goroot)
			}
		})
	}
}

// TestArchiveInstallVersionComparison checks that the version go reports has to be the target
// exactly, apart from the line break and the spaces around it.
func TestArchiveInstallVersionComparison(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		reported string
		wantErr  bool
	}{
		{name: "exact", reported: "go1.27.5"},
		{name: "with a line break", reported: "go1.27.5\n"},
		{name: "with spaces", reported: "  go1.27.5 \r\n"},
		{name: "a longer version", reported: "go1.27.50", wantErr: true},
		{name: "a release candidate", reported: "go1.27.5rc1", wantErr: true},
		{name: "a shorter version", reported: "go1.27", wantErr: true},
		{name: "another case", reported: "Go1.27.5", wantErr: true},
		{name: "go version output", reported: "go version go1.27.5 linux/amd64", wantErr: true},
		{name: "nothing", reported: "", wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			f.prepare(t, targetRoot)
			opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
			opts.RunGoVersion = archiveReports(tc.reported)

			_, err := f.installer().install(t.Context(), opts)

			if tc.wantErr != errors.Is(err, ErrVerificationFailed) || (!tc.wantErr && err != nil) {
				t.Errorf("error = %v, want a verification failure: %v", err, tc.wantErr)
			}
		})
	}
}

func TestArchiveInstallKeepsWhatCannotBeDeleted(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		kind     string
		wantCode ArchiveWarningCode
	}{
		{name: "backup", kind: "backup", wantCode: ArchiveWarnBackupNotRemoved},
		{name: "staging directory", kind: "staging", wantCode: ArchiveWarnStagingNotRemoved},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			f.prepare(t, targetRoot)
			i := f.installer()
			f.trace(i, archiveFaults{remove: failOn(tc.kind)})

			res, err := i.install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))
			if err != nil {
				t.Fatalf("install failed: %v, want success with a warning", err)
			}
			kept := archiveLeftovers(t, f.parent)
			if len(kept) != 1 {
				t.Fatalf("directories next to GOROOT = %q, want the one that could not be deleted", kept)
			}
			path := filepath.Join(f.parent, kept[0])
			if len(res.Warnings) != 1 || res.Warnings[0] != (ArchiveWarning{Code: tc.wantCode, Detail: path}) {
				t.Errorf("warnings = %+v, want %v for %s", res.Warnings, tc.wantCode, path)
			}
			if wantBackup := tc.kind == "backup"; (res.BackupPath == path) != wantBackup {
				t.Errorf("BackupPath = %q, want it to be the kept backup only when the backup is kept", res.BackupPath)
			}
			if got := archiveFiles(t, f.goroot); !slices.Equal(got, archiveNewFiles) {
				t.Errorf("installed files = %q, want %q", got, archiveNewFiles)
			}
		})
	}
}

func TestArchiveInstallRejectsArchives(t *testing.T) {
	t.Parallel()

	noBinary := []archiveEntry{{name: "go/VERSION", body: "go1.27.5\n"}, {name: "go/src/main.go", body: "x"}}
	withGit := append(archiveGoEntries("go1.27.5"), archiveFile("go/.git/HEAD", "ref: x"))
	wrongVersionFile := []archiveEntry{{name: "go/VERSION", body: "node-v20\n"}, {name: "go/bin/" + archiveGoName, body: "x", mode: 0o755}}
	tests := []struct {
		name    string
		entries []archiveEntry
		limits  *archiveLimits
	}{
		{name: "traversal", entries: append(archiveGoEntries("go1.27.5"), archiveFile("go/../../evil", "x"))},
		{name: "absolute path", entries: append(archiveGoEntries("go1.27.5"), archiveFile("/tmp/go-up-evil", "x"))},
		{name: "symbolic link", entries: append(archiveGoEntries("go1.27.5"), archiveOther("go/link", archiveSymlink))},
		{name: "device", entries: append(archiveGoEntries("go1.27.5"), archiveOther("go/null", archiveChar))},
		{name: "too many entries", entries: archiveGoEntries("go1.27.5"), limits: &archiveLimits{entries: 3, bytes: 1 << 20, entryBytes: 1 << 20, nameBytes: 1 << 20}},
		{name: "too many bytes", entries: archiveGoEntries("go1.27.5"), limits: &archiveLimits{entries: 100, bytes: 20, entryBytes: 20, nameBytes: 1 << 20}},
		{name: "no go binary", entries: noBinary},
		{name: "source checkout", entries: withGit},
		{name: "VERSION that is not Go's", entries: wrongVersionFile},
		{name: "no entries", entries: nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, target := range []archiveTarget{targetAbsent, targetRoot} {
				f := newArchiveFixture(t)
				f.prepare(t, target)
				i := f.installer()
				if tc.limits != nil {
					i.limits = *tc.limits
				}
				tr := f.trace(i, archiveFaults{})
				before := f.snapshot(t)

				res, err := i.install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, tc.entries)), ArchiveFormatTarGz, "go1.27.5"))

				if !errors.Is(err, ErrInstallFailed) || !errors.Is(err, ErrInvalidArchive) {
					t.Errorf("%s: error = %v, want ErrInstallFailed and ErrInvalidArchive", target, err)
				}
				archiveCompareSnapshots(t, before, f.snapshot(t))
				if slices.Contains(tr.events, "hold") || slices.Contains(tr.events, "rename:aside") {
					t.Errorf("%s: the installation was touched before the archive was accepted: %q", target, tr.collapsed())
				}
				if res.BackupPath != "" {
					t.Errorf("%s: BackupPath = %q, want none", target, res.BackupPath)
				}
			}
		})
	}
}

func TestArchiveInstallRejectsTargets(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		target  func(f *archiveFixture) string
		home    func(t *testing.T, f *archiveFixture) string // the Home option
		noHome  bool                                         // the home directory of the process is not known
		wantErr error
	}{
		{name: "home directory", target: func(f *archiveFixture) string { return f.home }, wantErr: ErrUnsafeGOROOT},
		{
			name: "Home option", noHome: true, wantErr: ErrUnsafeGOROOT,
			target: func(f *archiveFixture) string { return f.home }, home: func(_ *testing.T, f *archiveFixture) string { return f.home },
		},
		{
			name: "Home option spelled through a link", noHome: true, wantErr: ErrUnsafeGOROOT,
			target: func(f *archiveFixture) string { return f.home },
			home: func(t *testing.T, f *archiveFixture) string {
				link := filepath.Join(f.base, "home-link")
				archiveMakeLink(t, f.home, link)
				return link
			},
		},
		{
			name: "directory that is not Go", wantErr: ErrUnsafeGOROOT,
			target: func(f *archiveFixture) string { return f.base },
		},
		{name: "missing parent", target: func(f *archiveFixture) string { return filepath.Join(f.base, "missing", "go") }, wantErr: ErrInstallFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			i := f.installer()
			if tc.noHome {
				i.homeDir = func() (string, error) { return "", errors.New("$HOME is not defined") }
			}
			tr := f.trace(i, archiveFaults{})
			opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
			opts.GOROOT = tc.target(f)
			if tc.home != nil {
				opts.Home = tc.home(t, f)
			}
			before := f.snapshot(t)

			_, err := i.install(t.Context(), opts)

			if !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want %v", err, tc.wantErr)
			}
			archiveCompareSnapshots(t, before, f.snapshot(t))
			if len(tr.events) != 0 {
				t.Errorf("operations = %q, want none before the target is accepted", tr.events)
			}
		})
	}
}

func TestArchiveInstallOptions(t *testing.T) {
	t.Parallel()

	valid := ArchiveOptions{
		Artifact: "go.tar.gz", Format: ArchiveFormatTarGz, GOROOT: "/x/go", Version: "go1.27.5",
		RunGoVersion: archiveReports("go1.27.5"),
	}
	with := func(change func(*ArchiveOptions)) ArchiveOptions {
		o := valid
		change(&o)
		return o
	}
	tests := []struct {
		name string
		opts ArchiveOptions
		want error // nil means any error but not a sentinel
	}{
		{name: "no archive", opts: with(func(o *ArchiveOptions) { o.Artifact = "" })},
		{name: "no format", opts: with(func(o *ArchiveOptions) { o.Format = "" })},
		{name: "unknown format", opts: with(func(o *ArchiveOptions) { o.Format = "rar" })},
		{name: "no target", opts: with(func(o *ArchiveOptions) { o.GOROOT = "" }), want: ErrUnsafeGOROOT},
		{name: "no version", opts: with(func(o *ArchiveOptions) { o.Version = " " })},
		{name: "no version check", opts: with(func(o *ArchiveOptions) { o.RunGoVersion = nil })},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.opts.validate()
			if err == nil {
				t.Fatal("validate accepted the options")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want %v", err, tc.want)
			}
			if _, err := newArchiveInstaller().install(t.Context(), tc.opts); err == nil {
				t.Error("install accepted the options")
			}
		})
	}
	if err := valid.validate(); err != nil {
		t.Errorf("validate rejected valid options: %v", err)
	}
}

func TestArchiveInstallCancellation(t *testing.T) {
	t.Parallel()

	t.Run("before starting", func(t *testing.T) {
		t.Parallel()
		f := newArchiveFixture(t)
		f.prepare(t, targetRoot)
		i := f.installer()
		tr := f.trace(i, archiveFaults{})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		before := f.snapshot(t)

		_, err := i.install(ctx, f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) {
			t.Errorf("error = %v, want context.Canceled and not ErrInstallFailed", err)
		}
		archiveCompareSnapshots(t, before, f.snapshot(t))
		if len(tr.events) != 0 {
			t.Errorf("operations = %q, want none", tr.events)
		}
	})

	t.Run("during extraction", func(t *testing.T) {
		t.Parallel()
		f := newArchiveFixture(t)
		f.prepare(t, targetRoot)
		i := f.installer()
		tr := f.trace(i, archiveFaults{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		extracted := 0
		trace := i.afterEntry
		i.afterEntry = func(name string) {
			trace(name)
			if extracted++; extracted == 3 {
				cancel()
			}
		}
		before := f.snapshot(t)

		_, err := i.install(ctx, f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

		if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) {
			t.Errorf("error = %v, want context.Canceled and not ErrInstallFailed", err)
		}
		archiveCompareSnapshots(t, before, f.snapshot(t))
		if want := []string{"extract", "remove:staging"}; !slices.Equal(tr.collapsed(), want) {
			t.Errorf("operations = %q, want %q: the swap must not start and the staging directory must go", tr.collapsed(), want)
		}
	})
}

// TestArchiveInstallCompletesOnceSwapping checks that a context canceled while the trees are
// swapped does not interrupt the swap or the verification, which could leave GOROOT half done.
func TestArchiveInstallCompletesOnceSwapping(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.prepare(t, targetRoot)
	i := f.installer()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	f.trace(i, archiveFaults{rename: func(kind string) error {
		if kind == "aside" {
			cancel()
		}
		return nil
	}})
	opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
	var verifyErr error
	opts.RunGoVersion = func(ctx context.Context, _ string) (string, error) {
		verifyErr = ctx.Err()
		return "go1.27.5", nil
	}

	if _, err := i.install(ctx, opts); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if verifyErr != nil {
		t.Errorf("the context of the version check was canceled: %v", verifyErr)
	}
	if got := archiveFiles(t, f.goroot); !slices.Equal(got, archiveNewFiles) {
		t.Errorf("installed files = %q, want %q", got, archiveNewFiles)
	}
}

func TestArchiveInstallVerificationTimeout(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.prepare(t, targetRoot)
	i := f.installer()
	i.verifyTimeout = 20 * time.Millisecond
	opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
	var remaining time.Duration
	opts.RunGoVersion = func(ctx context.Context, _ string) (string, error) {
		deadline, ok := ctx.Deadline()
		if !ok {
			return "", errors.New("the context of the check has no deadline")
		}
		remaining = time.Until(deadline)
		<-ctx.Done()
		return "", ctx.Err()
	}
	before := f.snapshot(t)

	_, err := i.install(t.Context(), opts)

	if !errors.Is(err, ErrVerificationFailed) || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("error = %v, want ErrVerificationFailed wrapping context.DeadlineExceeded", err)
	}
	if remaining <= 0 || remaining > i.verifyTimeout {
		t.Errorf("the check was given %v, want what verifyTimeout allows, up to %v", remaining, i.verifyTimeout)
	}
	archiveCompareSnapshots(t, before, f.snapshot(t))
}

// TestArchiveInstallPanicInVerification checks that a panic in the check does not leave the
// new tree in place without having been checked: the previous installation comes back, nothing
// is left behind, and the panic goes on.
func TestArchiveInstallPanicInVerification(t *testing.T) {
	t.Parallel()

	for _, target := range []archiveTarget{targetAbsent, targetEmpty, targetRoot} {
		t.Run(string(target), func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			f.prepare(t, target)
			i := f.installer()
			tr := f.trace(i, archiveFaults{})
			opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
			opts.RunGoVersion = func(context.Context, string) (string, error) {
				tr.add("version")
				panic("go version exploded")
			}
			before := f.snapshot(t)

			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_, _ = i.install(t.Context(), opts)
			}()

			if recovered != "go version exploded" {
				t.Errorf("recovered %v, want the panic of the check", recovered)
			}
			archiveCompareSnapshots(t, before, f.snapshot(t))
			want := []string{"extract", "hold", "rename:aside", "rename:install", "version", "remove:goroot", "rename:restore", "release", "remove:staging"}
			if target == targetAbsent {
				want = []string{"extract", "hold", "rename:install", "version", "remove:goroot", "release", "remove:staging"}
			}
			if got := tr.collapsed(); !slices.Equal(got, want) {
				t.Errorf("operations = %q, want %q", got, want)
			}
		})
	}
}

// TestArchiveInstallChecksTheContextOnceHeld checks that a context canceled while the signals
// were being taken over still stops the installation before GOROOT is touched.
func TestArchiveInstallChecksTheContextOnceHeld(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.prepare(t, targetRoot)
	i := f.installer()
	tr := f.trace(i, archiveFaults{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	hold := i.holdSignals
	i.holdSignals = func() func() os.Signal {
		release := hold()
		cancel()
		return release
	}
	before := f.snapshot(t)

	_, err := i.install(ctx, f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) {
		t.Errorf("error = %v, want context.Canceled and not ErrInstallFailed", err)
	}
	archiveCompareSnapshots(t, before, f.snapshot(t))
	if want := []string{"extract", "hold", "release", "remove:staging"}; !slices.Equal(tr.collapsed(), want) {
		t.Errorf("operations = %q, want %q: GOROOT must not be touched", tr.collapsed(), want)
	}
}

// failFirst returns a fault function that fails the first n calls for each kind in counts.
func failFirst(counts map[string]int) func(string) error {
	var mu sync.Mutex
	return func(kind string) error {
		mu.Lock()
		defer mu.Unlock()
		if counts[kind] > 0 {
			counts[kind]--
			return errors.New("busy, refused by the test: " + kind)
		}
		return nil
	}
}

// TestArchiveInstallRetries checks that the operations that antivirus software and indexers
// make fail for a moment on Windows are tried again, with a pause that doubles. The pauses are
// recorded and not slept, and the installer is set to the policy of Windows.
func TestArchiveInstallRetries(t *testing.T) {
	t.Parallel()

	pauses := func(n int) []time.Duration {
		all := []time.Duration{100 * time.Millisecond, 200 * time.Millisecond, 400 * time.Millisecond, 800 * time.Millisecond}
		return all[:n]
	}
	forever := 100
	tests := []struct {
		name      string
		attempts  int
		failures  map[string]int // the first calls that fail, by operation
		wantErrs  []error
		wantCalls map[string]int
		wantSlept []time.Duration
		wantWarn  bool
		unchanged bool
		reports   string // what go version reports, the target when empty
	}{
		{
			name: "the first rename works at the third try", attempts: 5, failures: map[string]int{"rename:aside": 2},
			wantCalls: map[string]int{"rename:aside": 3, "rename:install": 1}, wantSlept: pauses(2),
		},
		{
			name: "the second rename works at the third try", attempts: 5, failures: map[string]int{"rename:install": 2},
			wantCalls: map[string]int{"rename:aside": 1, "rename:install": 3}, wantSlept: pauses(2),
		},
		{
			name: "the removal of the backup works at the fourth try", attempts: 5, failures: map[string]int{"remove:backup": 3},
			wantCalls: map[string]int{"remove:backup": 4}, wantSlept: pauses(3),
		},
		{
			name: "the first rename never works", attempts: 5, failures: map[string]int{"rename:aside": forever},
			wantErrs: []error{ErrInstallFailed}, wantCalls: map[string]int{"rename:aside": 5, "rename:install": 0}, wantSlept: pauses(4), unchanged: true,
		},
		{
			name: "the second rename never works and the old tree comes back", attempts: 5, failures: map[string]int{"rename:install": forever},
			wantErrs: []error{ErrInstallFailed}, wantCalls: map[string]int{"rename:install": 5, "rename:restore": 1}, wantSlept: pauses(4), unchanged: true,
		},
		{
			name: "the old tree comes back at the third try", attempts: 5, failures: map[string]int{"rename:install": forever, "rename:restore": 2},
			wantErrs: []error{ErrInstallFailed}, wantCalls: map[string]int{"rename:install": 5, "rename:restore": 3}, wantSlept: append(pauses(4), pauses(2)...), unchanged: true,
		},
		{
			name: "the new tree goes at the third try after a failed check", attempts: 5, failures: map[string]int{"remove:goroot": 2}, reports: "go1.26.0",
			wantErrs: []error{ErrVerificationFailed}, wantCalls: map[string]int{"remove:goroot": 3, "rename:restore": 1}, wantSlept: pauses(2), unchanged: true,
		},
		{
			name: "the new tree never goes after a failed check", attempts: 5, failures: map[string]int{"remove:goroot": forever}, reports: "go1.26.0",
			wantErrs: []error{ErrRollbackFailed, ErrVerificationFailed}, wantCalls: map[string]int{"remove:goroot": 5, "rename:restore": 0}, wantSlept: pauses(4),
		},
		{
			name: "the backup never goes", attempts: 5, failures: map[string]int{"remove:backup": forever},
			wantCalls: map[string]int{"remove:backup": 5}, wantSlept: pauses(4), wantWarn: true,
		},
		{
			name: "other systems try once", attempts: 1, failures: map[string]int{"rename:aside": forever},
			wantErrs: []error{ErrInstallFailed}, wantCalls: map[string]int{"rename:aside": 1}, unchanged: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			f.prepare(t, targetRoot)
			i := f.installer()
			calls := map[string]int{}
			var slept []time.Duration
			failing := map[string]int{}
			for op, n := range tc.failures {
				failing[op] = n
			}
			faults := failFirst(failing)
			tr := f.trace(i, archiveFaults{
				rename: func(kind string) error { calls["rename:"+kind]++; return faults("rename:" + kind) },
				remove: func(kind string) error { calls["remove:"+kind]++; return faults("remove:" + kind) },
			})
			_ = tr
			i.attempts = tc.attempts
			i.sleep = func(d time.Duration) { slept = append(slept, d) }
			before := f.snapshot(t)
			opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
			if tc.reports != "" {
				opts.RunGoVersion = archiveReports(tc.reports)
			}

			res, err := i.install(t.Context(), opts)

			if len(tc.wantErrs) == 0 && err != nil {
				t.Errorf("install failed: %v", err)
			}
			for _, want := range tc.wantErrs {
				if !errors.Is(err, want) {
					t.Errorf("error = %v, want %v", err, want)
				}
			}
			for op, want := range tc.wantCalls {
				if calls[op] != want {
					t.Errorf("%s was tried %d times, want %d", op, calls[op], want)
				}
			}
			if !slices.Equal(slept, tc.wantSlept) {
				t.Errorf("pauses = %v, want %v", slept, tc.wantSlept)
			}
			if tc.wantWarn != (len(res.Warnings) == 1 && res.Warnings[0].Code == ArchiveWarnBackupNotRemoved) {
				t.Errorf("warnings = %+v, want the backup warning: %v", res.Warnings, tc.wantWarn)
			}
			if tc.unchanged {
				archiveCompareSnapshots(t, before, f.snapshot(t))
			}
		})
	}
}

// TestArchiveDefaultRetries pins the policy: five tries on Windows, one elsewhere, with a first
// pause of 100 ms.
func TestArchiveDefaultRetries(t *testing.T) {
	t.Parallel()
	for goos, want := range map[string]int{"windows": 5, "linux": 1, "darwin": 1} {
		if got := defaultAttempts(goos); got != want {
			t.Errorf("defaultAttempts(%q) = %d, want %d", goos, got, want)
		}
	}
	i := newArchiveInstaller()
	if i.attempts != defaultAttempts(runtime.GOOS) || i.backoff != 100*time.Millisecond {
		t.Errorf("a new installer retries %d times from %v, want %d times from 100ms", i.attempts, i.backoff, defaultAttempts(runtime.GOOS))
	}
}

// TestArchiveInstallerDefaults checks that a new installer does the real thing. The tests
// replace these operations, so nothing else would notice one that is not wired.
func TestArchiveInstallerDefaults(t *testing.T) {
	t.Parallel()

	i := newArchiveInstaller()
	tests := []struct {
		name      string
		got, want any
	}{
		{"homeDir", i.homeDir, os.UserHomeDir},
		{"euid", i.euid, os.Geteuid},
		{"ownerOf", i.ownerOf, ownerOf},
		{"rename", i.rename, os.Rename},
		{"removeAll", i.removeAll, os.RemoveAll},
		{"syncDisks", i.syncDisks, syncDisks},
		{"sleep", i.sleep, time.Sleep},
		{"holdSignals", i.holdSignals, holdSignals},
	}
	for _, tc := range tests {
		if reflect.ValueOf(tc.got).Pointer() != reflect.ValueOf(tc.want).Pointer() {
			t.Errorf("%s of a new installer is not the real one", tc.name)
		}
	}
	if i.goos != runtime.GOOS {
		t.Errorf("goos = %q, want %q", i.goos, runtime.GOOS)
	}
}

func TestArchiveInstallLeftovers(t *testing.T) {
	t.Parallel()

	// The leftovers of GOROOT ".../go" carry its name; those of other GOROOTs next to it must
	// never get in its way.
	backup, staging := backupPrefix+"go+111", stagingPrefix+"go+222"
	otherBackup, otherStaging := backupPrefix+"go1.27+333", stagingPrefix+"other+444"
	tests := []struct {
		name         string
		base         string // the name of GOROOT, "go" when empty
		target       archiveTarget
		leftovers    []string // directories created next to GOROOT
		files        []string // regular files created next to GOROOT
		wantErr      bool
		wantWarnings []ArchiveWarning
	}{
		{name: "GOROOT missing and a backup left", target: targetAbsent, leftovers: []string{backup}, wantErr: true},
		{name: "GOROOT empty and a backup left", target: targetEmpty, leftovers: []string{backup}, wantErr: true},
		{name: "GOROOT missing and several backups left", target: targetAbsent, leftovers: []string{backup, backupPrefix + "go+555"}, wantErr: true},
		{
			name: "GOROOT present", target: targetRoot, leftovers: []string{backup, staging},
			wantWarnings: []ArchiveWarning{{ArchiveWarnLeftoverBackup, backup}, {ArchiveWarnLeftoverStaging, staging}},
		},
		{name: "GOROOT missing and only staging left", target: targetAbsent, leftovers: []string{staging}, wantWarnings: []ArchiveWarning{{ArchiveWarnLeftoverStaging, staging}}},
		{name: "files with the prefix are not ours", target: targetAbsent, files: []string{backup, staging}},
		{name: "GOROOT missing and the backups of other GOROOTs left", target: targetAbsent, leftovers: []string{otherBackup, backupPrefix + "go-beta+1", backupPrefix + "g+2", backupPrefix + "666"}},
		{name: "GOROOT present and the leftovers of other GOROOTs", target: targetRoot, leftovers: []string{otherBackup, otherStaging, stagingPrefix + "go-beta+3"}},
		{
			name: "the backup of another version does not block this one", base: "go1.28", target: targetAbsent,
			leftovers: []string{backupPrefix + "go1.27+7"},
		},
		{
			name: "the backup of this version blocks it", base: "go1.27", target: targetAbsent,
			leftovers: []string{backupPrefix + "go1.27+7"}, wantErr: true,
		},
		{
			name: "a name that extends this one", base: "go1.27", target: targetAbsent,
			leftovers: []string{backupPrefix + "go1.27-beta+7"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			if tc.base != "" {
				f.goroot = filepath.Join(f.parent, tc.base)
			}
			f.prepare(t, tc.target)
			for _, name := range tc.leftovers {
				f.writeGoRoot(t, filepath.Join(f.parent, name), "go1.19")
			}
			for _, name := range tc.files {
				archiveWrite(t, filepath.Join(f.parent, name), "x", 0o644)
			}
			i := f.installer()
			f.trace(i, archiveFaults{})
			before := f.snapshot(t)

			res, err := i.install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

			if tc.wantErr {
				if !errors.Is(err, ErrLeftoverBackup) {
					t.Fatalf("error = %v, want ErrLeftoverBackup", err)
				}
				for _, name := range tc.leftovers {
					if strings.HasPrefix(name, backupPrefix) && !strings.Contains(err.Error(), filepath.Join(f.parent, name)) {
						t.Errorf("error = %v, want it to name the backup %s", err, name)
					}
				}
				archiveCompareSnapshots(t, before, f.snapshot(t))
				return
			}
			if err != nil {
				t.Fatalf("install failed: %v", err)
			}
			var want []ArchiveWarning
			for _, w := range tc.wantWarnings {
				want = append(want, ArchiveWarning{Code: w.Code, Detail: filepath.Join(f.parent, w.Detail)})
			}
			if !slices.Equal(res.Warnings, want) {
				t.Errorf("warnings = %+v, want %+v", res.Warnings, want)
			}
			// Leftovers are never deleted automatically.
			for _, name := range append(slices.Clone(tc.leftovers), tc.files...) {
				if _, err := os.Lstat(filepath.Join(f.parent, name)); err != nil {
					t.Errorf("%s was removed: %v", name, err)
				}
			}
		})
	}
}

// TestArchiveInstallThroughALink checks that GOROOT being a link to the real installation, as
// ~/go is for many setups, installs into the real directory, keeps the link, and looks for
// leftovers next to the real directory, under its name, not next to the link.
func TestArchiveInstallThroughALink(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	realParent := filepath.Join(f.base, "sdk")
	real := filepath.Join(realParent, "go1.27")
	f.writeGoRoot(t, real, "go1.19")
	f.leftovers(t, realParent, "go1.27", "a")
	// What is next to the link, under the name of the link, is not its business.
	f.leftovers(t, f.parent, "go", "decoy")
	archiveMakeLink(t, real, f.goroot)
	i := f.installer()
	f.trace(i, archiveFaults{})
	if resolved, err := filepath.EvalSymlinks(realParent); err == nil {
		realParent = resolved
	}

	res, err := i.install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

	if err != nil {
		t.Fatalf("install failed: %v", err)
	}
	want := []ArchiveWarning{
		{ArchiveWarnLeftoverBackup, filepath.Join(realParent, backupPrefix+"go1.27+a")},
		{ArchiveWarnLeftoverStaging, filepath.Join(realParent, stagingPrefix+"go1.27+s")},
	}
	if !slices.Equal(res.Warnings, want) {
		t.Errorf("warnings = %+v, want %+v", res.Warnings, want)
	}
	if res.GOROOT != filepath.Join(realParent, "go1.27") {
		t.Errorf("GOROOT = %q, want the real directory", res.GOROOT)
	}
	if got := archiveFiles(t, real); !slices.Equal(got, archiveNewFiles) {
		t.Errorf("installed files = %q, want %q", got, archiveNewFiles)
	}
	if info, err := os.Lstat(f.goroot); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		t.Errorf("the link was replaced: %v, %v", info, err)
	}
}

func TestFindLeftovers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		setup func(t *testing.T, f *archiveFixture) (query, dir string) // dir is where the leftovers are
		// wantBackups and wantStaging are names in dir.
		wantBackups []string
		wantStaging []string
		wantErr     error
	}{
		{
			name: "GOROOT missing", wantErr: ErrLeftoverBackup,
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				f.leftovers(t, f.parent, "go", "a", "b")
				return f.goroot, f.parent
			},
			wantBackups: []string{backupPrefix + "go+a", backupPrefix + "go+b"}, wantStaging: []string{stagingPrefix + "go+s"},
		},
		{
			name: "GOROOT empty", wantErr: ErrLeftoverBackup,
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				f.prepare(t, targetEmpty)
				f.leftovers(t, f.parent, "go", "a", "b")
				return f.goroot, f.parent
			},
			wantBackups: []string{backupPrefix + "go+a", backupPrefix + "go+b"}, wantStaging: []string{stagingPrefix + "go+s"},
		},
		{
			name: "one backup is enough", wantErr: ErrLeftoverBackup,
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				f.writeGoRoot(t, filepath.Join(f.parent, backupPrefix+"go+only"), "go1.19")
				return f.goroot, f.parent
			},
			wantBackups: []string{backupPrefix + "go+only"},
		},
		{
			name: "GOROOT recognized",
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				f.prepare(t, targetRoot)
				f.leftovers(t, f.parent, "go", "a", "b")
				return f.goroot, f.parent
			},
			wantBackups: []string{backupPrefix + "go+a", backupPrefix + "go+b"}, wantStaging: []string{stagingPrefix + "go+s"},
		},
		{
			name: "the leftovers of other GOROOTs are not reported",
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				f.leftovers(t, f.parent, "go1.27", "a")
				f.leftovers(t, f.parent, "go-beta", "a")
				f.writeGoRoot(t, filepath.Join(f.parent, backupPrefix+"untagged"), "go1.19")
				return f.goroot, f.parent
			},
		},
		{
			name: "files are not leftovers",
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				archiveWrite(t, filepath.Join(f.parent, backupPrefix+"go+file"), "x", 0o644)
				return f.goroot, f.parent
			},
		},
		{
			name: "through a symbolic link",
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				// The leftovers are next to the directory the link points to, and carry its name.
				realParent := filepath.Join(f.base, "sdk")
				real := filepath.Join(realParent, "go1.27")
				f.writeGoRoot(t, real, "go1.27.5")
				f.leftovers(t, realParent, "go1.27", "a")
				// What is next to the link, with the name of the link, is not its business.
				f.leftovers(t, f.parent, "go", "decoy")
				archiveMakeLink(t, real, f.goroot)
				return f.goroot, realParent
			},
			wantBackups: []string{backupPrefix + "go1.27+a"}, wantStaging: []string{stagingPrefix + "go1.27+s"},
		},
		{
			name: "through a symbolic link to an empty directory", wantErr: ErrLeftoverBackup,
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				realParent := filepath.Join(f.base, "sdk")
				real := filepath.Join(realParent, "go1.27")
				if err := os.MkdirAll(real, 0o755); err != nil {
					t.Fatal(err)
				}
				f.leftovers(t, realParent, "go1.27", "a")
				archiveMakeLink(t, real, f.goroot)
				return f.goroot, realParent
			},
			wantBackups: []string{backupPrefix + "go1.27+a"}, wantStaging: []string{stagingPrefix + "go1.27+s"},
		},
		{
			name: "a missing parent", wantErr: ErrInstallFailed,
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				return filepath.Join(f.base, "missing", "go"), f.base
			},
		},
		{
			name: "a regular file", wantErr: ErrInstallFailed,
			setup: func(t *testing.T, f *archiveFixture) (string, string) {
				file := filepath.Join(f.parent, "plain-file")
				archiveWrite(t, file, "x", 0o644)
				return file, f.parent
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newArchiveFixture(t)
			query, dir := tc.setup(t, f)

			got, err := FindLeftovers(query)

			if tc.wantErr == nil && err != nil || tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("FindLeftovers error = %v, want %v", err, tc.wantErr)
			}
			if errors.Is(tc.wantErr, ErrInstallFailed) {
				return
			}
			join := func(names []string) []string {
				var paths []string
				for _, n := range names {
					paths = append(paths, filepath.Join(dir, n))
				}
				return paths
			}
			if !slices.Equal(got.Backups, join(tc.wantBackups)) || !slices.Equal(got.Staging, join(tc.wantStaging)) {
				t.Errorf("FindLeftovers = %+v, want backups %q and staging %q", got, join(tc.wantBackups), join(tc.wantStaging))
			}
		})
	}
}

// leftovers creates, in dir, the backups of the GOROOT named base that end in each of tags, and
// a staging directory of it.
func (f *archiveFixture) leftovers(t *testing.T, dir, base string, tags ...string) {
	t.Helper()
	for _, tag := range tags {
		f.writeGoRoot(t, filepath.Join(dir, backupPrefix+base+"+"+tag), "go1.19")
	}
	f.writeGoRoot(t, filepath.Join(dir, stagingPrefix+base+"+s"), "go1.19")
}

func TestArchiveBackupName(t *testing.T) {
	t.Parallel()

	goroot := filepath.Join(t.TempDir(), "go1.27")
	first, second := backupName(goroot), backupName(goroot)
	if first == second {
		t.Errorf("two backup names are both %q", first)
	}
	for _, name := range []string{first, second} {
		if filepath.Dir(name) != filepath.Dir(goroot) {
			t.Errorf("backup %q is not next to %q", name, goroot)
		}
		// The random part is the 26 characters of crypto/rand.Text.
		rest, ok := strings.CutPrefix(filepath.Base(name), backupPrefix+"go1.27+")
		if !ok || len(rest) != 26 || strings.Trim(rest, "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567") != "" {
			t.Errorf("backup name %q, want %s<go1.27>+ and 26 random characters", filepath.Base(name), backupPrefix)
		}
	}
}

func TestArchiveLeftoverTag(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goroot string
		want   string
	}{
		{goroot: "/opt/go", want: "go+"},
		{goroot: "/home/a/sdk/go1.27.5", want: "go1.27.5+"},
		{goroot: "/x/Go_1-rc2", want: "Go_1-rc2+"},
		{goroot: "/x/my go", want: "my_go+"},
		{goroot: "/x/go [1.27]", want: "go__1.27_+"},
		{goroot: "/x/a*b?c", want: "a_b_c+"},
		{goroot: "/x/a+b", want: "a_b+"},
		{goroot: "/x/ñandú", want: "_and_+"},
		{goroot: "/x/" + strings.Repeat("a", 100), want: strings.Repeat("a", 64) + "+"},
		{goroot: "/x/" + strings.Repeat("a", 64), want: strings.Repeat("a", 64) + "+"},
		{goroot: "/x/" + strings.Repeat("a", 65), want: strings.Repeat("a", 64) + "+"},
	}
	for _, tc := range tests {
		if got := leftoverTag(filepath.FromSlash(tc.goroot)); got != tc.want {
			t.Errorf("leftoverTag(%q) = %q, want %q", tc.goroot, got, tc.want)
		}
	}
}

// TestArchiveInstallWithAnUnusualName checks that a GOROOT whose name has spaces, wildcards or
// non-ASCII characters works: its name is in the names of the staging directory and the backup.
func TestArchiveInstallWithAnUnusualName(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.goroot = filepath.Join(f.parent, "go 1.27 ñandú [x]")
	f.prepare(t, targetRoot)
	i := f.installer()
	i.removeAll = func(path string) error {
		// Watch what the staging directory and the backup are called when they are removed.
		if base := filepath.Base(path); strings.HasPrefix(base, backupPrefix) || strings.HasPrefix(base, stagingPrefix) {
			if !strings.Contains(base, "+") || strings.ContainsAny(base, " *[]ñ") {
				t.Errorf("%q has a name that is not safe", base)
			}
		}
		return os.RemoveAll(path)
	}

	if _, err := i.install(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")); err != nil {
		t.Fatalf("install failed: %v", err)
	}
	if got := archiveFiles(t, f.goroot); !slices.Equal(got, archiveNewFiles) {
		t.Errorf("installed files = %q, want %q", got, archiveNewFiles)
	}
}

func TestArchiveRestoreCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		goos   string
		target restoreTarget
		backup string
		goroot string
		want   string
	}{
		{name: "unix", goos: "linux", target: restoreFree, backup: "/opt/.go-up-backup-1", goroot: "/opt/go", want: `mv -- '/opt/.go-up-backup-1' '/opt/go'`},
		{name: "macOS with spaces", goos: "darwin", target: restoreFree, backup: "/Users/a b/.go-up-backup-1", goroot: "/Users/a b/go", want: `mv -- '/Users/a b/.go-up-backup-1' '/Users/a b/go'`},
		{name: "unix with a quote", goos: "linux", target: restoreFree, backup: "/o'k/.go-up-backup-1", goroot: "/o'k/go", want: `mv -- '/o'\''k/.go-up-backup-1' '/o'\''k/go'`},
		{name: "unix with shell characters", goos: "linux", target: restoreFree, backup: "/a/$HOME `x` *[1]/b", goroot: "/a/$HOME `x` *[1]/go", want: "mv -- '/a/$HOME `x` *[1]/b' '/a/$HOME `x` *[1]/go'"},
		{name: "unix with an empty directory", goos: "linux", target: restoreEmptyDir, backup: "/opt/b", goroot: "/opt/go", want: `rmdir -- '/opt/go' && mv -- '/opt/b' '/opt/go'`},
		{name: "unix with something there", goos: "linux", target: restoreOccupied, backup: "/opt/b", goroot: "/opt/go", want: `mv -- '/opt/b' '/opt/go'`},
		{name: "windows", goos: "windows", target: restoreFree, backup: `C:\Program Files\.go-up-backup-1`, goroot: `C:\Program Files\Go`, want: `Move-Item -LiteralPath 'C:\Program Files\.go-up-backup-1' -Destination 'C:\Program Files\Go'`},
		{name: "windows with an empty directory", goos: "windows", target: restoreEmptyDir, backup: `C:\b`, goroot: `C:\Go`, want: `Remove-Item -LiteralPath 'C:\Go'; Move-Item -LiteralPath 'C:\b' -Destination 'C:\Go'`},
		{name: "windows with something there", goos: "windows", target: restoreOccupied, backup: `C:\b`, goroot: `C:\Go`, want: `Move-Item -LiteralPath 'C:\b' -Destination 'C:\Go'`},
		{name: "windows with dollars, backticks and brackets", goos: "windows", target: restoreFree, backup: `C:\a$b` + "`" + `c[1]\b`, goroot: `C:\a$b` + "`" + `c[1]\Go`, want: `Move-Item -LiteralPath 'C:\a$b` + "`" + `c[1]\b' -Destination 'C:\a$b` + "`" + `c[1]\Go'`},
		{name: "windows with a quote", goos: "windows", target: restoreFree, backup: `C:\o'k\b`, goroot: `C:\o'k\Go`, want: `Move-Item -LiteralPath 'C:\o''k\b' -Destination 'C:\o''k\Go'`},
		{name: "windows with typographic quotes", goos: "windows", target: restoreFree, backup: "C:\\\u2018a\u2019b\u201ac\u201bd\\b", goroot: `C:\Go`, want: "Move-Item -LiteralPath 'C:\\\u2018\u2018a\u2019\u2019b\u201a\u201ac\u201b\u201bd\\b' -Destination 'C:\\Go'"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := restoreCommand(tc.goos, tc.backup, tc.goroot, tc.target); got != tc.want {
				t.Errorf("restoreCommand = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestRestoreCommand checks that RestoreCommand looks at what is at GOROOT.
func TestRestoreCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		setup        func(t *testing.T, goroot string)
		want         restoreTarget
		wantOccupied bool
	}{
		{name: "nothing there", setup: func(*testing.T, string) {}, want: restoreFree},
		{name: "an empty directory", setup: func(t *testing.T, goroot string) { _ = os.Mkdir(goroot, 0o755) }, want: restoreEmptyDir},
		{
			name: "a directory with files", wantOccupied: true, want: restoreOccupied,
			setup: func(t *testing.T, goroot string) { archiveWrite(t, filepath.Join(goroot, "src", "x.go"), "x", 0o644) },
		},
		{
			name: "a directory with only a directory", wantOccupied: true, want: restoreOccupied,
			setup: func(t *testing.T, goroot string) { _ = os.MkdirAll(filepath.Join(goroot, "bin"), 0o755) },
		},
		{name: "a file", wantOccupied: true, want: restoreOccupied, setup: func(t *testing.T, goroot string) { archiveWrite(t, goroot, "x", 0o644) }},
		{
			// A link is not a directory that can be removed with rmdir.
			name: "a link to an empty directory", wantOccupied: true, want: restoreOccupied,
			setup: func(t *testing.T, goroot string) {
				empty := filepath.Join(filepath.Dir(goroot), "empty")
				if err := os.Mkdir(empty, 0o755); err != nil {
					t.Fatal(err)
				}
				archiveMakeLink(t, empty, goroot)
			},
		},
		{
			name: "a link to nowhere", wantOccupied: true, want: restoreOccupied,
			setup: func(t *testing.T, goroot string) {
				archiveMakeLink(t, filepath.Join(filepath.Dir(goroot), "gone"), goroot)
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			goroot, backup := filepath.Join(dir, "go"), filepath.Join(dir, backupPrefix+"go+x")
			tc.setup(t, goroot)

			got, occupied := RestoreCommand(backup, goroot)

			if want := restoreCommand(runtime.GOOS, backup, goroot, tc.want); got != want {
				t.Errorf("RestoreCommand = %q, want %q", got, want)
			}
			if occupied != tc.wantOccupied {
				t.Errorf("occupied = %v, want %v", occupied, tc.wantOccupied)
			}
		})
	}
}

// TestInstallArchive covers the exported entry point with the real operations.
func TestInstallArchive(t *testing.T) {
	t.Parallel()

	f := newArchiveFixture(t)
	f.writeGoRoot(t, f.goroot, "go1.20")
	opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")

	res, err := InstallArchive(t.Context(), opts)
	if err != nil {
		t.Fatalf("InstallArchive failed: %v", err)
	}
	if res.GOROOT != f.goroot || res.Signal != nil || len(res.Warnings) != 0 {
		t.Errorf("result = %+v", res)
	}
	if got := archiveFiles(t, f.goroot); !slices.Equal(got, archiveNewFiles) {
		t.Errorf("installed files = %q, want %q", got, archiveNewFiles)
	}
	if got := archiveLeftovers(t, f.parent); len(got) != 0 {
		t.Errorf("left behind: %q", got)
	}
}

func TestHoldSignalsWithoutSignals(t *testing.T) {
	t.Parallel()
	if sig := holdSignals()(); sig != nil {
		t.Errorf("release returned %v without any signal", sig)
	}
}
