//go:build unix

package install

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestArchivePermissions checks that the permissions of the extracted tree do not depend on the
// umask or on the bits the archive carries. It changes the process umask, so it cannot run in
// parallel.
func TestArchivePermissions(t *testing.T) {
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)

	tests := []struct {
		name string
		mode int64
		want fs.FileMode
	}{
		{name: "go/private", mode: 0o600, want: 0o644},
		{name: "go/writeonly", mode: 0o200, want: 0o644},
		{name: "go/open", mode: 0o666, want: 0o644},
		{name: "go/program", mode: 0o755, want: 0o755},
		{name: "go/wide-open-program", mode: 0o777, want: 0o755},
		{name: "go/owner-program", mode: 0o700, want: 0o755},
		{name: "go/other-program", mode: 0o001, want: 0o755},
	}
	dirs := []string{"go", "go/implicit", "go/implicit/deeper", "go/listed"}
	entry := func(fullModes bool) []archiveEntry {
		entries := []archiveEntry{{name: "go/listed/", kind: archiveDir, mode: 0o700}, archiveFile("go/implicit/deeper/f", "x")}
		for _, tc := range tests {
			entries = append(entries, archiveEntry{name: tc.name, body: "x", mode: tc.mode})
		}
		if fullModes {
			// Bits that only a tar entry can carry, and that must never be applied.
			entries = append(entries,
				archiveEntry{name: "go/setuid", body: "x", mode: 0o4755},
				archiveEntry{name: "go/sticky-dir/", kind: archiveDir, mode: 0o1777},
			)
		}
		return entries
	}

	for _, format := range []ArchiveFormat{ArchiveFormatTarGz, ArchiveFormatZip} {
		t.Run(string(format), func(t *testing.T) {
			s := newArchiveStage(t)
			var data []byte
			if format == ArchiveFormatTarGz {
				data = archiveTarGz(t, entry(true))
			} else {
				data = archiveZip(t, entry(false))
			}
			if err := s.extract(t, newArchiveInstaller(), format, data); err != nil {
				t.Fatalf("extract failed: %v", err)
			}
			check := func(rel string, want fs.FileMode) {
				t.Helper()
				info, err := os.Stat(filepath.Join(s.staging, filepath.FromSlash(rel)))
				if err != nil {
					t.Errorf("%s: %v", rel, err)
					return
				}
				if info.Mode() != want && info.Mode() != want|fs.ModeDir {
					t.Errorf("%s has the mode %v, want %v", rel, info.Mode(), want)
				}
			}
			for _, tc := range tests {
				check(tc.name, tc.want)
			}
			for _, dir := range dirs {
				check(dir, 0o755)
			}
			check("go/implicit/deeper/f", 0o644)
			if format == ArchiveFormatTarGz {
				check("go/setuid", 0o755)
				check("go/sticky-dir", 0o755)
			}
		})
	}
}

// TestArchiveExtractWriteFailure checks that a directory that cannot be written to is an
// installation failure, not a bad archive. It needs a user to whom permissions apply.
func TestArchiveExtractWriteFailure(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	s := newArchiveStage(t)
	if err := os.Chmod(s.staging, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(s.staging, 0o755) }()

	err := s.extract(t, newArchiveInstaller(), ArchiveFormatTarGz, archiveTarGz(t, archiveGoEntries("go1.27.5")))
	if !errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrInvalidArchive) || !errors.Is(err, fs.ErrPermission) {
		t.Errorf("extract error = %v, want ErrInstallFailed wrapping fs.ErrPermission and not ErrInvalidArchive", err)
	}
}

// archiveSignalSelf sends sig to this process and returns once the runtime has taken it. A
// signal still queued in the kernel when the hold ends would get the default action and kill
// the test binary, which is a race of the test and not of the code: real signals arrive from
// outside, at any time.
func archiveSignalSelf(t *testing.T, sig syscall.Signal) {
	t.Helper()
	seen := make(chan os.Signal, 1)
	signal.Notify(seen, sig)
	defer signal.Stop(seen)
	if err := syscall.Kill(os.Getpid(), sig); err != nil {
		t.Errorf("send the signal: %v", err)
		return
	}
	select {
	case <-seen:
	case <-time.After(5 * time.Second):
		t.Errorf("the process did not receive %v", sig)
	}
}

// TestArchiveInstallHoldsSignals sends the signals a terminal or a service manager sends while
// the trees are being swapped. They must not end the process, and are reported afterwards.
// Real signals go to the whole process, so the test cannot run in parallel.
func TestArchiveInstallHoldsSignals(t *testing.T) {
	tests := []struct {
		name    string
		signal  syscall.Signal
		version string // what the installed go reports
		wantErr error
	}{
		{name: "interrupt", signal: syscall.SIGINT, version: "go1.27.5"},
		{name: "terminate", signal: syscall.SIGTERM, version: "go1.27.5"},
		// A terminal that is closed in the middle of the swap sends this one.
		{name: "hangup", signal: syscall.SIGHUP, version: "go1.27.5"},
		{name: "hangup during a failing check", signal: syscall.SIGHUP, version: "go1.26.0", wantErr: ErrVerificationFailed},
		{name: "terminate during a failing check", signal: syscall.SIGTERM, version: "go1.26.0", wantErr: ErrVerificationFailed},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if signal.Ignored(tc.signal) {
				t.Skipf("%v is ignored here, as in a background job or under nohup, so it is not held", tc.signal)
			}
			f := newArchiveFixture(t)
			f.writeGoRoot(t, f.goroot, "go1.20")
			opts := f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5")
			opts.RunGoVersion = func(context.Context, string) (string, error) {
				archiveSignalSelf(t, tc.signal)
				return tc.version, nil
			}

			res, err := InstallArchive(t.Context(), opts)

			if !errors.Is(err, tc.wantErr) {
				t.Errorf("error = %v, want %v", err, tc.wantErr)
			}
			if res.Signal != tc.signal {
				t.Errorf("Signal = %v, want %v", res.Signal, tc.signal)
			}
			wantFiles := archiveNewFiles
			if tc.wantErr != nil {
				wantFiles = []string{"VERSION", "bin/" + archiveGoName, "src/stale.go"} // the previous tree came back
			}
			if got := archiveFiles(t, f.goroot); !slices.Equal(got, wantFiles) {
				t.Errorf("installed files = %q, want %q", got, wantFiles)
			}
		})
	}
}

// TestHoldSignals checks that the hold ends: after release a new hold sees no old signal.
func TestHoldSignals(t *testing.T) {
	if signal.Ignored(os.Interrupt) {
		t.Skip("SIGINT is ignored here, as in a background job, so it is not held")
	}
	release := holdSignals()
	archiveSignalSelf(t, syscall.SIGINT)
	if sig := release(); sig != syscall.SIGINT {
		t.Errorf("release returned %v, want SIGINT", sig)
	}
	if sig := holdSignals()(); sig != nil {
		t.Errorf("a new hold returned %v, want nil", sig)
	}
}

// TestHoldSignalsRestoresTheDefault checks that after the hold a signal ends the process again,
// as it would not if the hold kept catching it. It runs the test binary as a child that holds,
// releases and signals itself.
func TestHoldSignalsRestoresTheDefault(t *testing.T) {
	if signal.Ignored(os.Interrupt) {
		t.Skip("SIGINT is ignored here, as in a background job, so it never ends the process")
	}
	if os.Getenv("GO_UP_INSTALL_HELPER") == "1" {
		holdSignals()()
		_ = syscall.Kill(os.Getpid(), syscall.SIGINT)
		time.Sleep(10 * time.Second) // the default action ends the process first
		os.Exit(0)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHoldSignalsRestoresTheDefault$")
	cmd.Env = append(os.Environ(), "GO_UP_INSTALL_HELPER=1")
	err := cmd.Run()

	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		t.Fatalf("the child ended with %v, want it to be killed by SIGINT", err)
	}
	if status, ok := exit.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGINT {
		t.Errorf("the child ended with %v, want it to be killed by SIGINT", exit)
	}
}

// TestHoldSignalsLeavesIgnoredSignals checks that a signal the process started with ignored, as
// SIGHUP under nohup, is not held: it stays ignored and is not reported. It runs the test binary
// as a child that ignores the signals first.
func TestHoldSignalsLeavesIgnoredSignals(t *testing.T) {
	if send := os.Getenv("GO_UP_INSTALL_HOLD_SEND"); send != "" {
		holdIgnoredHelper(send, os.Getenv("GO_UP_INSTALL_HOLD_IGNORE"))
	}
	t.Parallel()

	tests := []struct {
		name   string
		send   syscall.Signal
		ignore []syscall.Signal
	}{
		{name: "hangup under nohup", send: syscall.SIGHUP, ignore: []syscall.Signal{syscall.SIGHUP}},
		// With no signal left to hold, none is caught, not even one outside the set.
		{name: "every signal ignored", send: syscall.SIGWINCH, ignore: []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ignore := make([]string, len(tc.ignore))
			for i, sig := range tc.ignore {
				ignore[i] = fmt.Sprint(int(sig))
			}
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHoldSignalsLeavesIgnoredSignals$")
			cmd.Env = append(os.Environ(), fmt.Sprintf("GO_UP_INSTALL_HOLD_SEND=%d", tc.send), "GO_UP_INSTALL_HOLD_IGNORE="+strings.Join(ignore, " "))
			out, err := cmd.Output()
			if string(out) != "<nil>\n" || err != nil {
				t.Errorf("the child wrote %q and ended with %v; want no signal held and the process alive", out, err)
			}
		})
	}
}

// holdIgnoredHelper ignores the signals numbered in ignore, holds signals, sends itself the
// signal numbered send and prints what the hold returns.
func holdIgnoredHelper(send, ignore string) {
	var sig syscall.Signal
	if _, err := fmt.Sscan(send, &sig); err != nil {
		os.Exit(2)
	}
	for _, field := range strings.Fields(ignore) {
		var ignored syscall.Signal
		if _, err := fmt.Sscan(field, &ignored); err != nil {
			os.Exit(2)
		}
		signal.Ignore(ignored)
	}
	release := holdSignals()
	_ = syscall.Kill(os.Getpid(), sig)
	time.Sleep(200 * time.Millisecond) // a signal that is caught reaches the hold by then
	fmt.Println(release())
	os.Exit(0)
}

// TestArchiveInstallParentNotWritable checks that a parent that cannot be written to fails
// before anything changes, with an error that callers can recognize as a permission problem. It
// needs a user to whom permissions apply.
func TestArchiveInstallParentNotWritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	for _, target := range []archiveTarget{targetAbsent, targetRoot} {
		t.Run(string(target), func(t *testing.T) {
			f := newArchiveFixture(t)
			f.prepare(t, target)
			if err := os.Chmod(f.parent, 0o555); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chmod(f.parent, 0o755) }()
			before := f.snapshot(t)

			_, err := InstallArchive(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

			if !errors.Is(err, ErrInstallFailed) || !errors.Is(err, fs.ErrPermission) {
				t.Errorf("error = %v, want ErrInstallFailed wrapping fs.ErrPermission", err)
			}
			archiveCompareSnapshots(t, before, f.snapshot(t))
		})
	}
}

// TestArchiveUnreadableDirectories covers directories that exist but cannot be inspected: they
// are reported as failures of the installation, not mistaken for absent or empty ones. They
// need a user to whom permissions apply.
func TestArchiveUnreadableDirectories(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	tests := []struct {
		name  string
		setup func(t *testing.T, f *archiveFixture) (chmod string, mode os.FileMode)
	}{
		{
			name: "GOROOT that cannot be listed",
			setup: func(t *testing.T, f *archiveFixture) (string, os.FileMode) {
				f.writeGoRoot(t, f.goroot, "go1.20")
				return f.goroot, 0o000
			},
		},
		{
			name: "GOROOT that can be listed but not entered",
			setup: func(t *testing.T, f *archiveFixture) (string, os.FileMode) {
				f.writeGoRoot(t, f.goroot, "go1.20")
				return f.goroot, 0o444
			},
		},
		{
			name: "VERSION that cannot be read",
			setup: func(t *testing.T, f *archiveFixture) (string, os.FileMode) {
				f.writeGoRoot(t, f.goroot, "go1.20")
				return filepath.Join(f.goroot, "VERSION"), 0o000
			},
		},
		{
			name: "bin directory that cannot be entered",
			setup: func(t *testing.T, f *archiveFixture) (string, os.FileMode) {
				f.writeGoRoot(t, f.goroot, "go1.20")
				return filepath.Join(f.goroot, "bin"), 0o000
			},
		},
		{
			name: "parent that can be entered but not listed",
			setup: func(t *testing.T, f *archiveFixture) (string, os.FileMode) {
				return f.parent, 0o300
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newArchiveFixture(t)
			path, mode := tc.setup(t, f)
			if err := os.Chmod(path, mode); err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.Chmod(path, 0o755) }()

			_, err := InstallArchive(t.Context(), f.options(f.artifact(t, archiveTarGz(t, archiveGoEntries("go1.27.5"))), ArchiveFormatTarGz, "go1.27.5"))

			if !errors.Is(err, ErrInstallFailed) || !errors.Is(err, fs.ErrPermission) {
				t.Errorf("error = %v, want ErrInstallFailed wrapping fs.ErrPermission", err)
			}
		})
	}

	t.Run("FindLeftovers in a parent that cannot be listed", func(t *testing.T) {
		f := newArchiveFixture(t)
		if err := os.Chmod(f.parent, 0o300); err != nil {
			t.Fatal(err)
		}
		defer func() { _ = os.Chmod(f.parent, 0o755) }()
		if _, err := FindLeftovers(f.goroot); !errors.Is(err, fs.ErrPermission) {
			t.Errorf("FindLeftovers error = %v, want fs.ErrPermission", err)
		}
	})
}

// TestArchiveRestoreCommandRuns runs the printed command in a shell, for each state of GOROOT
// and for names that a shell would otherwise take apart, and checks that the backup ends up as
// GOROOT itself and not inside it.
func TestArchiveRestoreCommandRuns(t *testing.T) {
	t.Parallel()

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh to run the command in")
	}
	states := []struct {
		name         string
		setup        func(t *testing.T, goroot string)
		wantOccupied bool
	}{
		{name: "nothing there", setup: func(*testing.T, string) {}},
		{name: "an empty directory", setup: func(t *testing.T, goroot string) {
			if err := os.Mkdir(goroot, 0o755); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a tree left over, removed by the user", wantOccupied: true, setup: func(t *testing.T, goroot string) {
			archiveWrite(t, filepath.Join(goroot, "pkg", "half"), "x", 0o644)
		}},
	}
	for _, base := range []string{"go", "go with spaces", "it's", "$HOME `date` *[1]?", "-dash", "a;b&c|d"} {
		for _, state := range states {
			t.Run(base+"/"+state.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				goroot, backup := filepath.Join(dir, base), filepath.Join(dir, backupPrefix+leftoverTag(base)+"x")
				archiveWrite(t, filepath.Join(backup, "VERSION"), "go1.20\n", 0o644)
				state.setup(t, goroot)

				command, occupied := RestoreCommand(backup, goroot)

				if occupied != state.wantOccupied {
					t.Fatalf("occupied = %v, want %v", occupied, state.wantOccupied)
				}
				if occupied {
					// What the user is told to do first.
					if err := os.RemoveAll(goroot); err != nil {
						t.Fatal(err)
					}
				}
				if out, err := exec.CommandContext(t.Context(), sh, "-c", command).CombinedOutput(); err != nil {
					t.Fatalf("%s: %v\n%s", command, err, out)
				}
				if got := archiveFiles(t, goroot); !slices.Equal(got, []string{"VERSION"}) {
					t.Errorf("GOROOT holds %q after %s, want only VERSION: the backup must replace it, not go inside it", got, command)
				}
				if _, err := os.Lstat(backup); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("the backup is still there after %s: %v", command, err)
				}
			})
		}
	}
}

func TestArchiveOwnerOf(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if uid, known := ownerOf(info); !known || uid != os.Getuid() {
		t.Errorf("ownerOf(%s) = (%d, %v), want (%d, true)", dir, uid, known, os.Getuid())
	}
	// The group is not the owner, which is only told apart where the two numbers differ.
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, gid := range groups {
		if gid == os.Getuid() || gid == os.Getgid() {
			continue
		}
		if err := os.Chown(dir, -1, gid); err != nil {
			continue
		}
		if info, err := os.Stat(dir); err != nil {
			t.Fatal(err)
		} else if uid, known := ownerOf(info); !known || uid != os.Getuid() {
			t.Errorf("with the group %d, ownerOf = (%d, %v), want (%d, true)", gid, uid, known, os.Getuid())
		}
		return
	}
	t.Log("no group of the user differs from its user number: the owner could not be told from the group")
}

func TestArchiveOwnerOfNothing(t *testing.T) {
	t.Parallel()
	info, err := os.Stat(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, known := ownerOf(archiveNoOwner{info}); known {
		t.Error("ownerOf claims to know the owner of something that has none")
	}
}

// archiveNoOwner is a file info that has no system-specific part.
type archiveNoOwner struct{ fs.FileInfo }

func (archiveNoOwner) Sys() any { return nil }
