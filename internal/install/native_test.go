package install

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// nativeHelperEnv makes the test binary act as a child process of runCommand's tests; see
// TestNativeHelperProcess.
const nativeHelperEnv = "GO_UP_NATIVE_HELPER"

// testNative returns a native installer for goos that touches nothing of the system: every
// command fails the test unless a test sets run, and the identity is that of an ordinary,
// unelevated user.
func testNative(t *testing.T, goos string) *nativeInstaller {
	t.Helper()
	self := filepath.Join(t.TempDir(), "go-up")
	if err := os.WriteFile(self, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	n := newNativeInstaller()
	n.goos = goos
	n.euid = func() int { return 1000 }
	n.elevated = func() bool { return false }
	n.canWrite = func(string, dirAccess) error { return nil }
	n.executable = func() (string, error) { return self, nil }
	n.homeDir = func() (string, error) { return "/home/gopher", nil }
	n.msiexec = func() (string, error) { return `C:\Windows\system32\msiexec.exe`, nil }
	n.run = func(_ context.Context, cmd *exec.Cmd) (int, error) {
		t.Errorf("unexpected command %q", cmd.Args)
		return -1, errors.New("unexpected command")
	}
	n.holdSignals = func() func() os.Signal { return func() os.Signal { return nil } }
	n.tempBase = t.TempDir
	n.adminTemp = func() (string, error) {
		t.Error("unexpected private directory for an .msi")
		return "", errors.New("unexpected private directory")
	}
	n.runGoVersion = func(context.Context, string, string, io.Writer) (string, error) {
		t.Error("unexpected go version")
		return "", errors.New("unexpected go version")
	}
	return n
}

// needsPermissions skips a test that relies on permissions being enforced, which they are not
// for root.
func needsPermissions(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
}

// chmod changes the mode of path and restores a usable one when the test ends, so that the
// temporary directory can be removed.
func chmod(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(path, 0o700) })
}

// testAbs returns the Unix path p as an absolute path of the system the tests run on.
func testAbs(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}

// recorder returns a run function that records each command and answers with code and err.
func recorder(cmds *[]*exec.Cmd, code int, err error) func(context.Context, *exec.Cmd) (int, error) {
	return func(_ context.Context, cmd *exec.Cmd) (int, error) {
		*cmds = append(*cmds, cmd)
		return code, err
	}
}

// TestNativeHelperProcess is not a test: runCommand's tests run the test binary as a child
// with nativeHelperEnv set, and this is what the child does.
func TestNativeHelperProcess(t *testing.T) {
	mode, arg, _ := strings.Cut(os.Getenv(nativeHelperEnv), ":")
	switch mode {
	case "":
		t.Skip("only runs as a child of runCommand's tests")
	case "exit":
		code, _ := strconv.Atoi(arg)
		os.Exit(code)
	case "kill":
		p, _ := os.FindProcess(os.Getpid())
		_ = p.Kill()
		time.Sleep(10 * time.Second)
	case "wait":
		// Runs until the test releases it, then proves it was still running.
		for range 300 {
			if _, err := os.Stat(filepath.Join(arg, "release")); err == nil {
				_ = os.WriteFile(filepath.Join(arg, "done"), nil, 0o600)
				os.Exit(0)
			}
			time.Sleep(100 * time.Millisecond)
		}
		os.Exit(3)
	}
}

func helperCommand(t *testing.T, mode string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestNativeHelperProcess$")
	cmd.Env = append(os.Environ(), nativeHelperEnv+"="+mode)
	return cmd
}

func TestRunCommandExitStatus(t *testing.T) {
	type test struct {
		name     string
		cmd      func(t *testing.T) *exec.Cmd
		wantCode int
		wantErr  bool
	}
	tests := []test{
		{name: "success", cmd: func(t *testing.T) *exec.Cmd { return helperCommand(t, "exit:0") }, wantCode: 0},
		{name: "failure status", cmd: func(t *testing.T) *exec.Cmd { return helperCommand(t, "exit:7") }, wantCode: 7},
		{name: "cannot start", cmd: func(t *testing.T) *exec.Cmd {
			return exec.Command(filepath.Join(t.TempDir(), "missing"))
		}, wantCode: -1, wantErr: true},
	}
	if runtime.GOOS == "windows" {
		// Windows Installer statuses do not fit in the 8 bits of a Unix status.
		tests = append(tests, test{name: "msiexec reboot status", cmd: func(t *testing.T) *exec.Cmd { return helperCommand(t, "exit:3010") }, wantCode: 3010})
	} else {
		// Windows ends a killed process with an ordinary status.
		tests = append(tests, test{name: "killed by a signal", cmd: func(t *testing.T) *exec.Cmd { return helperCommand(t, "kill") }, wantCode: -1, wantErr: true})
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, err := runCommand(t.Context(), tt.cmd(t))
			if code != tt.wantCode || (err != nil) != tt.wantErr {
				t.Errorf("runCommand() = %d, %v; want %d, error %v", code, err, tt.wantCode, tt.wantErr)
			}
		})
	}
}

// TestRunCommandLeavesTheProcessRunning checks that an ended context stops the wait, not the
// process, which may be an installer still reading its file.
func TestRunCommandLeavesTheProcessRunning(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	cmd := helperCommand(t, "wait:"+dir)
	result := make(chan error, 1)
	go func() {
		_, err := runCommand(ctx, cmd)
		result <- err
	}()
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("runCommand() error = %v, want context.Canceled", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("runCommand() did not return when the context ended")
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for range 300 {
		if _, err := os.Stat(filepath.Join(dir, "done")); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("the process did not keep running after the context ended")
}

// noGo is an InstalledVersion for a system without Go in /usr/local/go.
func noGo(context.Context) (string, error) { return "", nil }

func TestInstallNativeRejectsOptions(t *testing.T) {
	pkg := NativeOptions{Kind: KindPkg, Artifact: "/tmp/go.pkg", Version: "go1.27.5", InstalledVersion: noGo}
	msi := NativeOptions{Kind: KindMSI, Artifact: `C:\Temp\go.msi`, SHA256: strings.Repeat("ab", 32)}
	tests := []struct {
		name string
		goos string
		opts func() NativeOptions
	}{
		{name: "archive", goos: "darwin", opts: func() NativeOptions { o := pkg; o.Kind = KindArchive; return o }},
		{name: "unknown kind", goos: "darwin", opts: func() NativeOptions { o := pkg; o.Kind = "deb"; return o }},
		{name: "pkg off macOS", goos: "linux", opts: func() NativeOptions { return pkg }},
		{name: "msi off Windows", goos: "darwin", opts: func() NativeOptions { return msi }},
		{name: "relative pkg", goos: "darwin", opts: func() NativeOptions { o := pkg; o.Artifact = "go.pkg"; return o }},
		{name: "relative msi", goos: "windows", opts: func() NativeOptions { o := msi; o.Artifact = `Temp\go.msi`; return o }},
		{name: "drive without root", goos: "windows", opts: func() NativeOptions { o := msi; o.Artifact = `C:go.msi`; return o }},
		{name: "pkg GUI without version", goos: "darwin", opts: func() NativeOptions { o := pkg; o.Version = ""; return o }},
		{name: "pkg GUI without the installed version", goos: "darwin", opts: func() NativeOptions { o := pkg; o.InstalledVersion = nil; return o }},
		{name: "silent pkg without the installed version", goos: "darwin", opts: func() NativeOptions {
			o := pkg
			o.Silent, o.Version, o.InstalledVersion = true, "", nil
			return o
		}},
		{name: "msi without a digest", goos: "windows", opts: func() NativeOptions { o := msi; o.SHA256 = ""; return o }},
		{name: "silent msi without a digest", goos: "windows", opts: func() NativeOptions { o := msi; o.Silent, o.SHA256 = true, ""; return o }},
		{name: "silent msi with a digest in capitals", goos: "windows", opts: func() NativeOptions {
			o := msi
			o.Silent, o.SHA256 = true, strings.Repeat("A", 64)
			return o
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			n := testNative(t, tt.goos)
			opts := tt.opts()
			res, err := n.installNative(t.Context(), opts)
			if err == nil || errors.Is(err, ErrInstallFailed) || errors.Is(err, ErrElevationRequired) {
				t.Errorf("installNative() error = %v, want a plain error", err)
			}
			if !reflect.DeepEqual(res, NativeResult{}) {
				t.Errorf("installNative() = %+v, want nothing done", res)
			}
		})
	}
}

func TestInstallNativeContextAlreadyDone(t *testing.T) {
	for _, opts := range []NativeOptions{
		{Kind: KindPkg, Artifact: "/tmp/go.pkg", Version: "go1.27.5", InstalledVersion: noGo},
		{Kind: KindPkg, Artifact: "/tmp/go.pkg", Silent: true, InstalledVersion: noGo},
		{Kind: KindMSI, Artifact: `C:\Temp\go.msi`, SHA256: strings.Repeat("ab", 32)},
	} {
		t.Run(string(opts.Kind), func(t *testing.T) {
			n := testNative(t, map[Kind]string{KindPkg: "darwin", KindMSI: "windows"}[opts.Kind])
			n.euid = func() int { return 0 }
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			res, err := n.installNative(ctx, opts)
			if !errors.Is(err, context.Canceled) || res.KeepArtifact {
				t.Errorf("installNative() = %+v, %v; want context.Canceled without keeping the artifact", res, err)
			}
		})
	}
}

func TestNativeNotes(t *testing.T) {
	tests := []struct {
		opts        NativeOptions
		goInstalled bool
		want        []NativeNote
	}{
		{NativeOptions{Kind: KindPkg}, true, []NativeNote{NotePkgRemovesGOROOT, NotePkgQuitInstaller}},
		{NativeOptions{Kind: KindPkg}, false, []NativeNote{NotePkgQuitInstaller}},
		{NativeOptions{Kind: KindPkg, Reinstall: true}, true, []NativeNote{NotePkgRemovesGOROOT, NotePkgQuitInstaller, NotePkgCancelUndetectable}},
		{NativeOptions{Kind: KindPkg, Silent: true, Reinstall: true}, true, []NativeNote{NotePkgRemovesGOROOT}},
		{NativeOptions{Kind: KindPkg, Silent: true}, false, nil},
		{NativeOptions{Kind: KindMSI, Reinstall: true}, true, nil},
	}
	for _, tt := range tests {
		if got := tt.opts.Notes(tt.goInstalled); !slices.Equal(got, tt.want) {
			t.Errorf("%+v.Notes(%v) = %v, want %v", tt.opts, tt.goInstalled, got, tt.want)
		}
	}
}

// TestIsElevated checks where administrator rights come from on each system.
func TestIsElevated(t *testing.T) {
	tests := []struct {
		goos     string
		euid     int
		elevated bool
		want     bool
	}{
		{goos: "linux", euid: 0, want: true},
		{goos: "darwin", euid: 1000, elevated: true, want: false},
		{goos: "windows", euid: -1, elevated: true, want: true},
		{goos: "windows", euid: 0, elevated: false, want: false},
	}
	for _, tt := range tests {
		n := testNative(t, tt.goos)
		n.euid = func() int { return tt.euid }
		n.elevated = func() bool { return tt.elevated }
		if got := n.isElevated(); got != tt.want {
			t.Errorf("%s, euid %d, elevated token %v: isElevated() = %v, want %v", tt.goos, tt.euid, tt.elevated, got, tt.want)
		}
	}
}

func TestIsAbs(t *testing.T) {
	tests := []struct {
		goos, path string
		want       bool
	}{
		{"darwin", "/tmp/go.pkg", true},
		{"darwin", "tmp/go.pkg", false},
		{"darwin", `C:\go.pkg`, false},
		{"windows", `C:\Temp\go.msi`, true},
		{"windows", `c:/Temp/go.msi`, true},
		{"windows", `\\server\share\go.msi`, true},
		{"windows", `//server/share/go.msi`, true},
		{"windows", `\Temp\go.msi`, false},
		{"windows", `\\\x`, false},
		{"windows", `C:go.msi`, false},
		{"windows", `1:\go.msi`, false},
		{"windows", `C:`, false},
		{"windows", "", false},
	}
	for _, tt := range tests {
		if got := isAbs(tt.goos, tt.path); got != tt.want {
			t.Errorf("isAbs(%q, %q) = %v, want %v", tt.goos, tt.path, got, tt.want)
		}
	}
}

func TestBoundedBuffer(t *testing.T) {
	b := &boundedBuffer{limit: 5}
	for _, chunk := range []string{"ab", "cde", "fg", "h"} {
		if n, err := b.Write([]byte(chunk)); n != len(chunk) || err != nil {
			t.Fatalf("Write(%q) = %d, %v; want every byte taken", chunk, n, err)
		}
	}
	if string(b.buf) != "abcde" || !b.overflow {
		t.Errorf("buffer = %q, overflow %v; want \"abcde\", true", b.buf, b.overflow)
	}
	exact := &boundedBuffer{limit: 2}
	_, _ = exact.Write([]byte("ab"))
	if exact.overflow {
		t.Error("a write that fills the buffer exactly is an overflow")
	}
}

func TestErrorTexts(t *testing.T) {
	exit := &InstallerExitError{Program: "msiexec", Code: 1603}
	tests := []struct {
		err   error
		want  string
		wraps []error
	}{
		{exit, "msiexec exited with status 1603", nil},
		{exitFailed("open", 1), "installation failed: open exited with status 1", []error{ErrInstallFailed}},
		{&ElevationError{Reason: ElevationSilentPkg}, "administrator privileges are required: silent_pkg", []error{ErrElevationRequired}},
		{&ElevationError{Reason: ElevationGOROOTNotWritable, Path: "/usr/local", Err: fs.ErrPermission},
			"administrator privileges are required: goroot_not_writable: /usr/local: permission denied", []error{ErrElevationRequired, fs.ErrPermission}},
	}
	for _, tt := range tests {
		if got := tt.err.Error(); got != tt.want {
			t.Errorf("Error() = %q, want %q", got, tt.want)
		}
		for _, w := range tt.wraps {
			if !errors.Is(tt.err, w) {
				t.Errorf("%v does not wrap %v", tt.err, w)
			}
		}
	}
	if !reflect.DeepEqual((&ElevationError{Reason: ElevationSilentMSI}).Unwrap(), []error{ErrElevationRequired}) {
		t.Error("an ElevationError without a cause unwraps to more than ErrElevationRequired")
	}
}

// TestEntryPoints checks that the exported functions use the system's installer, on requests
// that are refused before anything is run.
func TestEntryPoints(t *testing.T) {
	if _, err := InstallNative(t.Context(), NativeOptions{Kind: "deb", Artifact: "/tmp/go.deb"}); err == nil || errors.Is(err, ErrInstallFailed) {
		t.Errorf("InstallNative() error = %v, want a plain error", err)
	}
	if _, err := InstallArchiveElevated(t.Context(), ArchiveOptions{Format: ArchiveFormatTarGz}, ElevateOptions{Elevation: ElevationSudo}); !errors.Is(err, ErrUnsafeGOROOT) {
		t.Errorf("InstallArchiveElevated() error = %v, want ErrUnsafeGOROOT", err)
	}
	want := os.Geteuid() == 0
	if runtime.GOOS == "windows" {
		want = tokenElevated()
	}
	if got := IsElevated(); got != want {
		t.Errorf("IsElevated() = %v, want %v", got, want)
	}
	if got, err := Preflight(PreflightOptions{Kind: KindArchive}); got != ElevationNone || err != nil {
		t.Errorf("Preflight() = %v, %v; want nothing to do without a GOROOT", got, err)
	}
	var stdout strings.Builder
	if err := RunPrivileged(t.Context(), []string{"--kind=archive"}, &stdout, io.Discard); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeReport([]byte(stdout.String())); !errors.Is(err, ErrInstallFailed) || !strings.Contains(err.Error(), "read the request") {
		t.Errorf("RunPrivileged() reported %v, want the request refused", err)
	}
}
