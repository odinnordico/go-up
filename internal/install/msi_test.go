package install

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/odinnordico/go-up/internal/download"
)

const testMSIExec = `C:\Windows\system32\msiexec.exe`

func TestMSICommandLine(t *testing.T) {
	tests := []struct {
		name              string
		path              string
		silent, reinstall bool
		want              string
	}{
		{name: "interactive", path: `C:\Temp\go-up-1\go1.27.5.windows-amd64.msi`,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\Temp\go-up-1\go1.27.5.windows-amd64.msi"`},
		{name: "silent", path: `C:\Temp\go.msi`, silent: true,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\Temp\go.msi" /qn /norestart`},
		{name: "reinstall", path: `C:\Temp\go.msi`, reinstall: true,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\Temp\go.msi" REINSTALL=ALL REINSTALLMODE=amus`},
		{name: "silent reinstall", path: `C:\Temp\go.msi`, silent: true, reinstall: true,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\Temp\go.msi" /qn /norestart REINSTALL=ALL REINSTALLMODE=amus`},
		{name: "spaces", path: `C:\Users\Jane Doe\AppData\Local\Temp\go-up 1\go.msi`,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\Users\Jane Doe\AppData\Local\Temp\go-up 1\go.msi"`},
		{name: "characters shells and msiexec treat specially", path: `C:\a&b %TEMP% ^(1)\it's\/qn\go.msi`,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\a&b %TEMP% ^(1)\it's\/qn\go.msi"`},
		{name: "UNC", path: `\\server\share\go.msi`,
			want: `"C:\Windows\system32\msiexec.exe" /i "\\server\share\go.msi"`},
		{name: "non-ASCII", path: `C:\Users\José Núñez\go.msi`,
			want: `"C:\Windows\system32\msiexec.exe" /i "C:\Users\José Núñez\go.msi"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := msiCommandLine(testMSIExec, tt.path, tt.silent, tt.reinstall)
			if err != nil || got != tt.want {
				t.Errorf("msiCommandLine() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestMSICommandLineRejectsUnquotablePaths(t *testing.T) {
	for _, tt := range []struct{ msiexec, path string }{
		{testMSIExec, `C:\Temp\go".msi`},
		{testMSIExec, "C:\\Temp\\go\n.msi"},
		{testMSIExec, "C:\\Temp\\go\x7f.msi"},
		{`C:\Win"dows\msiexec.exe`, `C:\Temp\go.msi`},
	} {
		if got, err := msiCommandLine(tt.msiexec, tt.path, false, false); err == nil {
			t.Errorf("msiCommandLine(%q, %q) = %q, want an error", tt.msiexec, tt.path, got)
		}
	}
}

// msiFixture prepares the installation of a verified .msi by an elevated process: the private
// directories are made in f.base, and lockFile records what it locks.
func msiFixture(t *testing.T) (*privFixture, *nativeInstaller, *[]*os.File) {
	f := newPrivFixture(t)
	n := f.installer(t)
	n.goos = "windows"
	n.elevated = func() bool { return true }
	n.adminTemp = func() (string, error) { return os.MkdirTemp(f.base, "go-up-msi-*") }
	var locks []*os.File
	n.lockFile = func(name string) (*os.File, error) {
		lock, err := lockFile(name)
		locks = append(locks, lock)
		return lock, err
	}
	return f, n, &locks
}

// msiOptions are the options of f's .msi.
func (f *privFixture) msiOptions(silent bool) NativeOptions {
	return NativeOptions{Kind: KindMSI, Artifact: f.artifact, SHA256: f.sum, Silent: silent}
}

// msiModes are the ways msiexec runs: on a private copy when go-up is elevated, silent or not,
// and on the artifact otherwise, which only an interactive installation allows.
type msiMode struct {
	name             string
	silent, elevated bool
}

var msiModes = []msiMode{
	{name: "silent", silent: true, elevated: true},
	{name: "interactive, elevated", elevated: true},
	{name: "interactive, not elevated"},
}

// apply makes n elevated or not as m says; a process that is not elevated makes no private
// copy.
func (m msiMode) apply(t *testing.T, n *nativeInstaller) {
	n.elevated = func() bool { return m.elevated }
	if !m.elevated {
		n.adminTemp = func() (string, error) {
			t.Error("a private copy is made for a process that is not elevated")
			return "", errors.New("not elevated")
		}
	}
}

// privateMSI checks that msiexec ran on the private copy of f's .msi, and that it was locked
// meanwhile.
func (f *privFixture) privateMSI(t *testing.T, cmd *exec.Cmd, locks []*os.File) {
	t.Helper()
	line := msiCmdLine(cmd)
	path, _, _ := strings.Cut(strings.TrimPrefix(line, `"`+testMSIExec+`" /i "`), `"`)
	if filepath.Dir(filepath.Dir(path)) != f.base || !strings.HasPrefix(filepath.Base(filepath.Dir(path)), "go-up-msi-") || filepath.Base(path) != "go.msi" {
		t.Errorf("msiexec ran %q, want it on go.msi in a private directory of %s", line, f.base)
	}
	if data, err := os.ReadFile(path); err != nil || !bytes.Equal(data, f.data) {
		t.Errorf("the private copy holds %q, %v; want %q", data, err, f.data)
	}
	if len(locks) != 1 || locks[0] == nil || locks[0].Name() != path || locks[0].Fd() == ^uintptr(0) {
		t.Errorf("locked %v while msiexec ran, want %s open", locks, path)
	}
}

func TestInstallMSIExitStatus(t *testing.T) {
	tests := []struct {
		code       int
		wantStatus NativeStatus
		wantReboot bool
		wantBusy   bool
		wantFailed bool
	}{
		{code: 0, wantStatus: NativeInstalled},
		{code: 3010, wantStatus: NativeInstalled, wantReboot: true},
		{code: 1641, wantStatus: NativeInstalled, wantReboot: true},
		{code: 1602, wantStatus: NativeCancelled},
		{code: 1618, wantFailed: true, wantBusy: true},
		{code: 1603, wantFailed: true},
		{code: 1620, wantFailed: true},
		{code: 1, wantFailed: true},
	}
	for _, tt := range tests {
		for _, m := range msiModes {
			t.Run(fmt.Sprintf("status %d, %s", tt.code, m.name), func(t *testing.T) {
				f, n, locks := msiFixture(t)
				m.apply(t, n)
				var cmds []*exec.Cmd
				n.run = func(ctx context.Context, cmd *exec.Cmd) (int, error) {
					if m.elevated {
						f.privateMSI(t, cmd, *locks)
					}
					return recorder(&cmds, tt.code, nil)(ctx, cmd)
				}
				res, err := n.installMSI(t.Context(), f.msiOptions(m.silent), NativeResult{})

				if (err != nil) != tt.wantFailed || tt.wantFailed && !errors.Is(err, ErrInstallFailed) {
					t.Errorf("installMSI() error = %v, want failure %v", err, tt.wantFailed)
				}
				if errors.Is(err, ErrInstallerBusy) != tt.wantBusy {
					t.Errorf("installMSI() error = %v, want busy %v", err, tt.wantBusy)
				}
				if exit, ok := errors.AsType[*InstallerExitError](err); tt.wantFailed && (!ok || *exit != InstallerExitError{Program: "msiexec", Code: tt.code}) {
					t.Errorf("installMSI() error = %v, want msiexec's status", err)
				}
				if !reflect.DeepEqual(res, NativeResult{Status: tt.wantStatus, RebootRequired: tt.wantReboot}) {
					t.Errorf("installMSI() = %+v, want status %q, reboot %v", res, tt.wantStatus, tt.wantReboot)
				}
				if len(cmds) != 1 || cmds[0].Path != testMSIExec || cmds[0].Stdout != os.Stderr || cmds[0].Stderr != os.Stderr {
					t.Fatalf("commands %v, want msiexec with its output on stderr", cmds)
				}
				if !m.elevated && msiCmdLine(cmds[0]) != `"`+testMSIExec+`" /i "`+f.artifact+`"` {
					t.Errorf("msiexec ran %q, want it on the artifact", msiCmdLine(cmds[0]))
				}
				if m.elevated && (*locks)[0].Fd() != ^uintptr(0) {
					t.Error("the private copy is still locked")
				}
				f.assertClean(t)
			})
		}
	}
}

// TestInstallMSIPrivateRetriesWithoutTheLock checks the second chance msiexec gets when it could
// not open the package while it was locked.
func TestInstallMSIPrivateRetriesWithoutTheLock(t *testing.T) {
	tests := []struct {
		name       string
		codes      []int
		wantStatus NativeStatus
		wantExit   int
	}{
		{name: "locked out, then installed", codes: []int{1619, 0}, wantStatus: NativeInstalled},
		{name: "locked out, then cancelled", codes: []int{1619, 1602}, wantStatus: NativeCancelled},
		{name: "the package cannot be opened at all", codes: []int{1619, 1619}, wantExit: 1619},
	}
	for _, tt := range tests {
		for _, silent := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, silent %v", tt.name, silent), func(t *testing.T) {
				f, n, locks := msiFixture(t)
				runs := 0
				n.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
					runs++
					if locked := (*locks)[0].Fd() != ^uintptr(0); locked != (runs == 1) {
						t.Errorf("run %d: the copy is locked %v, want only for the first", runs, locked)
					}
					return tt.codes[runs-1], nil
				}
				res, err := n.installMSI(t.Context(), f.msiOptions(silent), NativeResult{})
				exit, _ := errors.AsType[*InstallerExitError](err)
				switch {
				case runs != 2:
					t.Errorf("msiexec ran %d times, want twice", runs)
				case tt.wantExit != 0 && (exit == nil || exit.Code != tt.wantExit):
					t.Errorf("installMSI() error = %v, want msiexec's status %d", err, tt.wantExit)
				case tt.wantExit == 0 && (err != nil || res.Status != tt.wantStatus):
					t.Errorf("installMSI() = %+v, %v; want status %q", res, err, tt.wantStatus)
				}
				f.assertClean(t)
			})
		}
	}
}

func TestInstallMSIPrivateFailures(t *testing.T) {
	failure := errors.New("no Windows directory")
	tests := []struct {
		name    string
		prepare func(t *testing.T, f *privFixture, n *nativeInstaller)
		wantErr error
		wantMsg string
	}{
		{name: "no private directory", prepare: func(t *testing.T, _ *privFixture, n *nativeInstaller) {
			n.adminTemp = func() (string, error) { return "", failure }
		}, wantErr: failure, wantMsg: "create a private directory"},
		{name: "the copy does not match", prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
			f.sum = strings.Repeat("0", 64)
		}, wantErr: download.ErrChecksumMismatch, wantMsg: "SHA-256"},
		{name: "the artifact is gone", prepare: func(t *testing.T, f *privFixture, _ *nativeInstaller) {
			f.artifact += ".missing"
		}, wantErr: fs.ErrNotExist, wantMsg: "inspect"},
		{name: "the copy cannot be locked", prepare: func(t *testing.T, _ *privFixture, n *nativeInstaller) {
			n.lockFile = func(string) (*os.File, error) { return nil, failure }
		}, wantErr: failure, wantMsg: "lock"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, n, _ := msiFixture(t)
			tt.prepare(t, f, n)
			res, err := n.installMSI(t.Context(), f.msiOptions(true), NativeResult{})
			if !errors.Is(err, tt.wantErr) || !strings.Contains(err.Error(), tt.wantMsg) || !reflect.DeepEqual(res, NativeResult{}) {
				t.Errorf("installMSI() = %+v, %v; want %v about %q and nothing else", res, err, tt.wantErr, tt.wantMsg)
			}
			f.assertClean(t)
		})
	}
}

// TestInstallMSIPrivateInterrupted checks msiexec on a private copy, silent or not, when ctx
// ends: while go-up waits, the private copy is kept, since msiexec may still read it, and named,
// and the artifact is not, since nothing reads it; when msiexec ends at the same moment, its
// status is the result and the copy is removed.
func TestInstallMSIPrivateInterrupted(t *testing.T) {
	tests := []struct {
		name    string
		stopped bool // go-up stopped waiting
	}{
		{name: "go-up stopped waiting", stopped: true},
		{name: "msiexec ended at the same moment"},
	}
	for _, tt := range tests {
		for _, silent := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, silent %v", tt.name, silent), func(t *testing.T) {
				f, n, _ := msiFixture(t)
				ctx, cancel := context.WithCancel(t.Context())
				var copyDir string
				n.run = func(ctx context.Context, cmd *exec.Cmd) (int, error) {
					path, _, _ := strings.Cut(strings.TrimPrefix(msiCmdLine(cmd), `"`+testMSIExec+`" /i "`), `"`)
					copyDir = filepath.Dir(path)
					cancel()
					if tt.stopped {
						return -1, ctx.Err()
					}
					return 0, nil
				}
				res, err := n.installMSI(ctx, f.msiOptions(silent), NativeResult{})
				if !tt.stopped {
					if err != nil || !reflect.DeepEqual(res, NativeResult{Status: NativeInstalled}) {
						t.Errorf("installMSI() = %+v, %v; want installed", res, err)
					}
					if _, err := os.Stat(copyDir); !errors.Is(err, fs.ErrNotExist) {
						t.Errorf("the private directory is left: %v", err)
					}
					return
				}
				want := NativeResult{Warnings: []ArchiveWarning{{Code: ArchiveWarnPrivilegedTemp, Detail: copyDir}}}
				if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(res, want) {
					t.Errorf("installMSI() = %+v, %v; want context.Canceled and %+v", res, err, want)
				}
				if _, err := os.Stat(filepath.Join(copyDir, "go.msi")); err != nil {
					t.Errorf("the private copy is gone while msiexec may read it: %v", err)
				}
			})
		}
	}
}

func TestInstallMSICommand(t *testing.T) {
	const artifact = `C:\Users\Jane Doe\AppData\Local\Temp\go-up 1\go1.27.5.windows-amd64.msi`
	tests := []struct {
		name              string
		silent, reinstall bool
		elevated          bool
		want              string // when elevated, after the path of the private copy
		wantElevation     bool
	}{
		{name: "interactive, not elevated", want: `"C:\Windows\system32\msiexec.exe" /i "` + artifact + `"`},
		{name: "interactive reinstall, not elevated", reinstall: true, want: `"C:\Windows\system32\msiexec.exe" /i "` + artifact + `" REINSTALL=ALL REINSTALLMODE=amus`},
		{name: "interactive, elevated", elevated: true, want: `go.msi"`},
		{name: "interactive reinstall, elevated", reinstall: true, elevated: true, want: `go.msi" REINSTALL=ALL REINSTALLMODE=amus`},
		{name: "silent, elevated", silent: true, elevated: true, want: `go.msi" /qn /norestart`},
		{name: "silent reinstall, elevated", silent: true, reinstall: true, elevated: true, want: `go.msi" /qn /norestart REINSTALL=ALL REINSTALLMODE=amus`},
		{name: "silent, not elevated", silent: true, wantElevation: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, n, locks := msiFixture(t)
			n.elevated = func() bool { return tt.elevated }
			if !tt.elevated {
				n.adminTemp = func() (string, error) {
					t.Error("a private copy is made for a process that is not elevated")
					return "", errors.New("not elevated")
				}
			}
			var cmds []*exec.Cmd
			n.run = func(ctx context.Context, cmd *exec.Cmd) (int, error) {
				if tt.elevated {
					f.privateMSI(t, cmd, *locks)
				}
				return recorder(&cmds, 0, nil)(ctx, cmd)
			}
			opts := NativeOptions{Kind: KindMSI, Artifact: artifact, SHA256: f.sum, Silent: tt.silent, Reinstall: tt.reinstall}
			if tt.elevated {
				opts.Artifact = f.artifact
			}
			_, err := n.installMSI(t.Context(), opts, NativeResult{})
			if tt.wantElevation {
				if e, ok := errors.AsType[*ElevationError](err); !ok || e.Reason != ElevationSilentMSI || len(cmds) != 0 {
					t.Errorf("installMSI() error = %v after %d commands, want an ElevationError and nothing run", err, len(cmds))
				}
				return
			}
			if err != nil || len(cmds) != 1 {
				t.Fatalf("installMSI() error = %v after %d commands, want one msiexec", err, len(cmds))
			}
			got := msiCmdLine(cmds[0])
			if !tt.elevated && got != tt.want || tt.elevated && !strings.HasSuffix(got, tt.want) {
				t.Errorf("command line %q, want %q", got, tt.want)
			}
		})
	}
}

func TestInstallMSIFailures(t *testing.T) {
	locate := errors.New("no system directory")
	tests := []struct {
		name     string
		artifact string
		msiexec  func() (string, error)
		runErr   error
		wantErr  error
		wantRun  bool
	}{
		{name: "msiexec not located", artifact: `C:\Temp\go.msi`, msiexec: func() (string, error) { return "", locate }, wantErr: locate},
		{name: "unquotable path", artifact: "C:\\Temp\\go\x01.msi", wantErr: ErrInstallFailed},
		{name: "msiexec cannot start", artifact: `C:\Temp\go.msi`, runErr: exec.ErrNotFound, wantErr: exec.ErrNotFound, wantRun: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "windows")
			if tt.msiexec != nil {
				n.msiexec = tt.msiexec
			}
			var cmds []*exec.Cmd
			n.run = recorder(&cmds, -1, tt.runErr)
			res, err := n.installNative(t.Context(), NativeOptions{Kind: KindMSI, Artifact: tt.artifact, SHA256: strings.Repeat("ab", 32)})
			if !errors.Is(err, tt.wantErr) || !errors.Is(err, ErrInstallFailed) || res.Status != "" || res.KeepArtifact {
				t.Errorf("installNative() = %+v, %v; want %v with ErrInstallFailed", res, err, tt.wantErr)
			}
			if (len(cmds) == 1) != tt.wantRun {
				t.Errorf("%d commands run, want run %v", len(cmds), tt.wantRun)
			}
		})
	}
}

// TestInstallMSIInterrupted checks an interactive msiexec run by a process that is not
// elevated, on the artifact, when ctx ends: while go-up waits, it stops waiting and keeps the
// artifact; when msiexec ends at the same moment, its status is the result, since nothing reads
// the artifact any longer.
func TestInstallMSIInterrupted(t *testing.T) {
	tests := []struct {
		name       string
		code       int
		stopped    bool // go-up stopped waiting
		wantStatus NativeStatus
	}{
		{name: "go-up stopped waiting", stopped: true},
		{name: "msiexec ended at the same moment", code: 0, wantStatus: NativeInstalled},
		{name: "the user cancelled at the same moment", code: 1602, wantStatus: NativeCancelled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "windows")
			ctx, cancel := context.WithCancel(t.Context())
			n.run = func(ctx context.Context, _ *exec.Cmd) (int, error) {
				cancel()
				if tt.stopped {
					return -1, ctx.Err()
				}
				return tt.code, nil
			}
			res, err := n.installNative(ctx, NativeOptions{Kind: KindMSI, Artifact: `C:\Temp\go.msi`, SHA256: strings.Repeat("ab", 32)})
			if tt.stopped {
				if !errors.Is(err, context.Canceled) || !res.KeepArtifact || res.Status != "" {
					t.Errorf("installNative() = %+v, %v; want context.Canceled and the artifact kept", res, err)
				}
				return
			}
			if err != nil || res.KeepArtifact || res.Status != tt.wantStatus {
				t.Errorf("installNative() = %+v, %v; want status %q", res, err, tt.wantStatus)
			}
		})
	}
}
