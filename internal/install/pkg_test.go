package install

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"syscall"
	"testing"
)

func TestPkgCommands(t *testing.T) {
	for _, pkg := range []string{
		"/var/folders/x/T/go-up-1/go1.27.5.darwin-arm64.pkg",
		"/Users/Jane Doe/tmp dir/go 1.pkg",
		`/tmp/it's "quoted"/$(touch x);go.pkg`,
		"/tmp/-W/go.pkg",
	} {
		if got, want := pkgOpenArgs(pkg), []string{"/usr/bin/open", "-W", "-b", "com.apple.installer", pkg}; !slices.Equal(got, want) {
			t.Errorf("pkgOpenArgs(%q) = %q, want %q", pkg, got, want)
		}
		if got, want := pkgInstallerArgs(pkg), []string{"/usr/sbin/installer", "-pkg", pkg, "-target", "/"}; !slices.Equal(got, want) {
			t.Errorf("pkgInstallerArgs(%q) = %q, want %q", pkg, got, want)
		}
	}
}

// versions returns an InstalledVersion that reports before on its first call and after on the
// next ones, with the errors given. The calls after the first must not be cancellable: Installer
// has quit by then, and its outcome is all that is left to find out.
func versions(t *testing.T, before, after string, beforeErr, afterErr error) func(context.Context) (string, error) {
	calls := 0
	return func(ctx context.Context) (string, error) {
		calls++
		if calls == 1 {
			return before, beforeErr
		}
		if ctx.Done() != nil {
			t.Error("the installed version is read after Installer with a context that can end")
		}
		return after, afterErr
	}
}

func TestInstallPkgGUI(t *testing.T) {
	const pkg = "/Users/Jane Doe/go-up 1/go1.27.5.darwin-arm64.pkg"
	failure := errors.New("cannot read /usr/local/go/VERSION")
	tests := []struct {
		name           string
		before, after  string
		beforeErr      error
		afterErr       error
		reinstall      bool
		code           int
		runErr         error
		wantRun        bool
		wantStatus     NativeStatus
		wantUndetected bool
		wantErr        error
		wantExit       int
		wantNoGoNote   bool // no Go before: the package deletes nothing
	}{
		{name: "fresh install", after: "go1.27.5", wantRun: true, wantStatus: NativeInstalled, wantNoGoNote: true},
		{name: "fresh install cancelled", wantRun: true, wantStatus: NativeCancelled, wantNoGoNote: true},
		{name: "update", before: "go1.27.0", after: "go1.27.5", wantRun: true, wantStatus: NativeInstalled},
		{name: "downgrade", before: "go1.28.0", after: "go1.27.5", wantRun: true, wantStatus: NativeInstalled},
		{name: "update cancelled", before: "go1.27.0", after: "go1.27.0", wantRun: true, wantStatus: NativeCancelled},
		{name: "another version installed meanwhile", before: "go1.27.0", after: "go1.26.0", wantRun: true, wantStatus: NativeInstalled},
		{name: "reinstall cannot tell a cancellation", before: "go1.27.5", after: "go1.27.5", reinstall: true, wantRun: true, wantStatus: NativeInstalled, wantUndetected: true},
		{name: "unflagged reinstall cannot tell a cancellation", before: "go1.27.5", after: "go1.27.5", wantRun: true, wantStatus: NativeInstalled, wantUndetected: true},
		{name: "Go removed and not installed", before: "go1.27.0", wantRun: true, wantErr: ErrInstallFailed},
		{name: "installed version unknown before", beforeErr: failure, wantErr: failure},
		{name: "installed version unknown after", before: "go1.27.0", after: "go1.27.5", afterErr: failure, wantRun: true, wantErr: failure},
		{name: "open fails", before: "go1.27.0", code: 1, wantRun: true, wantErr: ErrInstallFailed, wantExit: 1},
		{name: "open cannot start", before: "go1.27.0", code: -1, runErr: &exec.Error{Name: openPath, Err: exec.ErrNotFound}, wantRun: true, wantErr: exec.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "darwin")
			var cmds []*exec.Cmd
			n.run = recorder(&cmds, tt.code, tt.runErr)
			opts := NativeOptions{
				Kind:             KindPkg,
				Artifact:         pkg,
				Reinstall:        tt.reinstall,
				Version:          "go1.27.5",
				InstalledVersion: versions(t, tt.before, tt.after, tt.beforeErr, tt.afterErr),
			}
			res, err := n.installNative(t.Context(), opts)

			if tt.wantErr == nil && err != nil || tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Fatalf("installNative() error = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil && !errors.Is(err, ErrInstallFailed) {
				t.Errorf("installNative() error = %v, want ErrInstallFailed", err)
			}
			if exit, ok := errors.AsType[*InstallerExitError](err); tt.wantExit != 0 && (!ok || *exit != InstallerExitError{Program: "open", Code: tt.wantExit}) {
				t.Errorf("installNative() error = %v, want open's exit status %d", err, tt.wantExit)
			}
			if res.Status != tt.wantStatus || res.KeepArtifact {
				t.Errorf("installNative() = %+v, want status %q", res, tt.wantStatus)
			}
			if got := slices.Contains(res.Notes, NotePkgCancelUndetectable); got != tt.wantUndetected {
				t.Errorf("notes %v, want the undetectable cancellation %v", res.Notes, tt.wantUndetected)
			}
			if tt.beforeErr == nil && (!slices.Contains(res.Notes, NotePkgQuitInstaller) || slices.Contains(res.Notes, NotePkgRemovesGOROOT) != !tt.wantNoGoNote) {
				t.Errorf("notes %v, want to quit Installer, and that /usr/local/go is removed %v", res.Notes, !tt.wantNoGoNote)
			}
			if len(res.Notes) != len(slices.Compact(slices.Clone(res.Notes))) {
				t.Errorf("notes %v repeat themselves", res.Notes)
			}
			if !tt.wantRun {
				if len(cmds) != 0 {
					t.Errorf("ran %q, want nothing run", cmds[0].Args)
				}
				return
			}
			if len(cmds) != 1 || !slices.Equal(cmds[0].Args, pkgOpenArgs(pkg)) || cmds[0].Path != "/usr/bin/open" {
				t.Fatalf("commands %v, want open -W -b com.apple.installer %q", cmds, pkg)
			}
			if cmds[0].Stdout != os.Stderr || cmds[0].Stderr != os.Stderr || !reflect.DeepEqual(cmds[0].SysProcAttr, ownProcessGroup()) {
				t.Error("open does not run in a process group of its own with its output on stderr")
			}
		})
	}
}

// TestInstallPkgGUIInterrupted checks that go-up stops waiting for Installer when the context
// ends, and keeps the package, which Installer may still be reading, however open ended.
func TestInstallPkgGUIInterrupted(t *testing.T) {
	tests := []struct {
		name string
		code int
		err  func(ctx context.Context) error
	}{
		{name: "go-up stopped waiting", code: -1, err: func(ctx context.Context) error { return ctx.Err() }},
		{name: "open was interrupted too", code: -1, err: func(context.Context) error { return errors.New("signal: interrupt") }},
		{name: "open ended at the same moment", code: 0, err: func(context.Context) error { return nil }},
		{name: "open failed at the same moment", code: 1, err: func(context.Context) error { return nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "darwin")
			ctx, cancel := context.WithCancel(t.Context())
			n.run = func(ctx context.Context, _ *exec.Cmd) (int, error) {
				cancel()
				return tt.code, tt.err(ctx)
			}
			calls := 0
			res, err := n.installNative(ctx, NativeOptions{
				Kind: KindPkg, Artifact: "/tmp/go.pkg", Version: "go1.27.5",
				InstalledVersion: func(context.Context) (string, error) { calls++; return "go1.27.0", nil },
			})
			if !errors.Is(err, context.Canceled) || errors.Is(err, ErrInstallFailed) || !res.KeepArtifact || res.Status != "" {
				t.Errorf("installNative() = %+v, %v; want context.Canceled and the artifact kept", res, err)
			}
			if calls != 1 {
				t.Errorf("the installed version was read %d times, want only before", calls)
			}
		})
	}
}

func TestInstallPkgSilentAsRoot(t *testing.T) {
	const pkg = "/var/root/tmp/go-up 1/go.pkg"
	tests := []struct {
		name       string
		code       int
		runErr     error
		signal     os.Signal
		wantStatus NativeStatus
		wantErr    error
		wantExit   int
	}{
		{name: "installed", wantStatus: NativeInstalled},
		{name: "installed with a held signal", signal: syscall.SIGINT, wantStatus: NativeInstalled},
		{name: "installer fails", code: 1, wantErr: ErrInstallFailed, wantExit: 1},
		{name: "installer fails with a held signal", code: 1, signal: syscall.SIGTERM, wantErr: ErrInstallFailed, wantExit: 1},
		{name: "installer cannot start", code: -1, runErr: &exec.Error{Name: installerPath, Err: exec.ErrNotFound}, wantErr: exec.ErrNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, "darwin")
			n.euid = func() int { return 0 }
			held, released := 0, 0
			n.holdSignals = func() func() os.Signal {
				held++
				return func() os.Signal { released++; return tt.signal }
			}
			var cmds []*exec.Cmd
			n.run = func(ctx context.Context, cmd *exec.Cmd) (int, error) {
				if held != 1 || released != 0 {
					t.Error("installer runs while the signals are not held")
				}
				if ctx.Done() != nil {
					t.Error("installer runs with a context that can end, which would abandon it")
				}
				return recorder(&cmds, tt.code, tt.runErr)(ctx, cmd)
			}
			res, err := n.installNative(t.Context(), NativeOptions{Kind: KindPkg, Artifact: pkg, Silent: true, InstalledVersion: versions(t, "go1.27.0", "", nil, nil)})

			if tt.wantErr == nil && err != nil || tt.wantErr != nil && (!errors.Is(err, tt.wantErr) || !errors.Is(err, ErrInstallFailed)) {
				t.Fatalf("installNative() error = %v, want %v", err, tt.wantErr)
			}
			if exit, ok := errors.AsType[*InstallerExitError](err); tt.wantExit != 0 && (!ok || *exit != InstallerExitError{Program: "installer", Code: tt.wantExit}) {
				t.Errorf("installNative() error = %v, want installer's exit status %d", err, tt.wantExit)
			}
			if res.Status != tt.wantStatus || res.Signal != tt.signal || res.KeepArtifact || !slices.Equal(res.Notes, []NativeNote{NotePkgRemovesGOROOT}) {
				t.Errorf("installNative() = %+v, want status %q and signal %v", res, tt.wantStatus, tt.signal)
			}
			if released != 1 {
				t.Errorf("the signals were released %d times, want once", released)
			}
			if len(cmds) != 1 || !slices.Equal(cmds[0].Args, []string{"/usr/sbin/installer", "-pkg", pkg, "-target", "/"}) {
				t.Fatalf("commands %v, want installer -pkg %q -target /", cmds, pkg)
			}
			if cmds[0].SysProcAttr == nil || cmds[0].Stdout != os.Stderr || cmds[0].Stderr != os.Stderr {
				t.Error("installer does not run in a process group of its own with its output on stderr")
			}
		})
	}
}

// TestInstallPkgSilentInterruptedBeforeInstaller checks that a context that ends while the
// signals are being taken stops the installation before installer starts.
func TestInstallPkgSilentInterruptedBeforeInstaller(t *testing.T) {
	n := testNative(t, "darwin")
	n.euid = func() int { return 0 }
	ctx, cancel := context.WithCancel(t.Context())
	released := false
	n.holdSignals = func() func() os.Signal {
		cancel()
		return func() os.Signal { released = true; return nil }
	}
	res, err := n.installNative(ctx, NativeOptions{Kind: KindPkg, Artifact: "/tmp/go.pkg", Silent: true, InstalledVersion: noGo})
	if !errors.Is(err, context.Canceled) || res.Status != "" || res.KeepArtifact || !released {
		t.Errorf("installNative() = %+v, %v (signals released %v); want context.Canceled before installer", res, err, released)
	}
}

func TestInstallPkgSilentNeedsRoot(t *testing.T) {
	n := testNative(t, "darwin")
	res, err := n.installNative(t.Context(), NativeOptions{Kind: KindPkg, Artifact: "/tmp/go.pkg", Silent: true, InstalledVersion: noGo})
	if e, ok := errors.AsType[*ElevationError](err); !ok || e.Reason != ElevationSilentPkg || !errors.Is(err, ErrElevationRequired) {
		t.Errorf("installNative() error = %v, want an ElevationError for a silent .pkg", err)
	}
	if res.Status != "" {
		t.Errorf("installNative() = %+v, want nothing installed", res)
	}
}
