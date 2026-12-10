package verify

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/odinnordico/go-up/internal/upstream"
)

const target = "go1.27.5"

// exitError mimics *exec.ExitError: a command that ran and exited with a status.
type exitError int

func (e exitError) Error() string { return "exit status " + strconv.Itoa(int(e)) }

var errExit = exitError(2)

type call struct {
	name     string
	args     []string
	env      []string
	deadline time.Duration // time left on the context when the command started
}

func (c call) String() string {
	return strings.Join(append([]string{c.name}, c.args...), " ")
}

type cmdResult struct {
	out  string
	err  error
	hang bool // wait for the context to end, as a go that never answers does
}

// fakeSystem is an in-memory operating system for a Verifier. Paths are plain strings, so
// Windows and macOS layouts can be exercised from any host.
type fakeSystem struct {
	goos    string
	env     []string
	path    string // what "go" resolves to on PATH
	pathErr error
	links   map[string]string
	cmds    map[string]cmdResult
	// onRun, when set, runs at the start of every command, with the commands run so far
	// including this one.
	onRun   func(n int)
	timeout time.Duration

	calls   []call
	lookups int
}

func newFake(goos string) *fakeSystem {
	return &fakeSystem{goos: goos, links: map[string]string{}, cmds: map[string]cmdResult{}}
}

func (f *fakeSystem) cmd(bin, out string) *fakeSystem {
	f.cmds[bin+" version"] = cmdResult{out: out}
	return f
}

func (f *fakeSystem) cmdErr(bin string, err error) *fakeSystem {
	f.cmds[bin+" version"] = cmdResult{err: err}
	return f
}

func (f *fakeSystem) verifier() *Verifier {
	v := &Verifier{goos: f.goos, env: f.env, timeout: commandTimeout}
	if f.timeout > 0 {
		v.timeout = f.timeout
	}
	v.lookPath = func(string) (string, error) {
		f.lookups++
		return f.path, f.pathErr
	}
	v.evalSymlinks = func(p string) (string, error) {
		if to, ok := f.links[p]; ok {
			return to, nil
		}
		return p, nil
	}
	v.run = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		c := call{name: name, args: slices.Clone(args), env: slices.Clone(env)}
		if deadline, ok := ctx.Deadline(); ok {
			c.deadline = time.Until(deadline)
		}
		f.calls = append(f.calls, c)
		if f.onRun != nil {
			f.onRun(len(f.calls))
		}
		r, ok := f.cmds[name+" "+strings.Join(args, " ")]
		switch {
		case !ok:
			return nil, errExit
		case r.hang:
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return []byte(r.out), r.err
	}
	return v
}

func (f *fakeSystem) callStrings() []string {
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.String())
	}
	return out
}

// layout is where the official release puts Go on each OS.
type layout struct {
	goos   string
	goroot string
}

var (
	linux   = layout{"linux", "/usr/local/go"}
	darwin  = layout{"darwin", "/usr/local/go"}
	windows = layout{"windows", `C:\Program Files\Go`}
)

func versionLine(version string) string { return "go version " + version + " linux/amd64\n" }

// TestVerify covers the outcomes of the PATH check.
func TestVerify(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		l       layout
		target  Target // GOROOT and Version default to the layout and target
		path    string
		pathErr error // what looking "go" up on PATH returns instead of path
		link    map[string]string
		cmds    map[string]cmdResult // by binary; the target's default to target
		// wanted
		status      Status
		version     string
		pathBinary  string
		pathVersion string
		warnings    []Warning
		calls       []string
		lookups     int
	}{
		{
			name: "linux: go on PATH is the new one", l: linux, path: "/usr/local/go/bin/go",
			status: StatusOK, version: target, pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: go on PATH is a link to the new one", l: linux, path: "/usr/local/bin/go",
			link:   map[string]string{"/usr/local/bin/go": "/usr/local/go/bin/go"},
			status: StatusOK, version: target, pathBinary: "/usr/local/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the target GOROOT is a link and PATH holds the real file", l: linux, path: "/opt/go1.27.5/bin/go",
			link:   map[string]string{"/usr/local/go/bin/go": "/opt/go1.27.5/bin/go"},
			status: StatusOK, version: target, pathBinary: "/opt/go1.27.5/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: both are links to the same file", l: linux, path: "/usr/bin/go",
			link:   map[string]string{"/usr/local/go/bin/go": "/opt/go/bin/go", "/usr/bin/go": "/opt/go/bin/go"},
			status: StatusOK, version: target, pathBinary: "/usr/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the target has a trailing slash", l: linux, target: Target{GOROOT: "/usr/local/go/"}, path: "/usr/local/go/bin/go",
			status: StatusOK, version: target, pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "macOS: the pkg install is on PATH", l: darwin, target: Target{Installer: true}, path: "/usr/local/go/bin/go",
			status: StatusOK, version: target, pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "windows: go on PATH is the new one", l: windows, path: `C:\Program Files\Go\bin\go.exe`,
			status: StatusOK, version: target, pathBinary: `C:\Program Files\Go\bin\go.exe`,
			calls: []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "windows: PATH differs in case", l: windows, path: `c:\program files\go\bin\GO.EXE`,
			status: StatusOK, version: target, pathBinary: `c:\program files\go\bin\GO.EXE`,
			calls: []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "windows: PATH differs in separators", l: windows, path: `C:/Program Files/Go/bin/go.exe`,
			status: StatusOK, version: target, pathBinary: `C:/Program Files/Go/bin/go.exe`,
			calls: []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "windows: the target GOROOT has a trailing backslash", l: windows, target: Target{GOROOT: `C:\Program Files\Go\`}, path: `C:\Program Files\Go\bin\go.exe`,
			status: StatusOK, version: target, pathBinary: `C:\Program Files\Go\bin\go.exe`,
			calls: []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "linux: paths differ in case, which is a different file", l: linux, path: "/usr/local/GO/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/local/GO/bin/go",
			cmds:  map[string]cmdResult{"/usr/local/GO/bin/go": {out: versionLine("go1.27.0")}},
			calls: []string{"/usr/local/go/bin/go version", "/usr/local/GO/bin/go version"}, lookups: 1,
			pathVersion: "go1.27.0",
		},
		{
			name: "linux: another go shadows the new one", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/local/go/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/local/go/bin/go", pathVersion: "go1.27.0",
			cmds:  map[string]cmdResult{"/usr/local/go/bin/go": {out: versionLine("go1.27.0")}},
			calls: []string{"/opt/go/bin/go version", "/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the shadowing go has the same version", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/bin/go", pathVersion: target,
			cmds:  map[string]cmdResult{"/usr/bin/go": {out: versionLine(target)}},
			calls: []string{"/opt/go/bin/go version", "/usr/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the shadowing go is a link elsewhere", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/bin/go",
			link:   map[string]string{"/usr/bin/go": "/usr/lib/go-1.22/bin/go"},
			status: StatusShadowed, version: target, pathBinary: "/usr/bin/go", pathVersion: "go1.22.12",
			cmds:  map[string]cmdResult{"/usr/bin/go": {out: versionLine("go1.22.12")}},
			calls: []string{"/opt/go/bin/go version", "/usr/bin/go version"}, lookups: 1,
		},
		{
			name: "windows: another go shadows the new one", l: windows, target: Target{GOROOT: `C:\Go`}, path: `C:\Program Files\Go\bin\go.exe`,
			status: StatusShadowed, version: target, pathBinary: `C:\Program Files\Go\bin\go.exe`, pathVersion: "go1.27.0",
			cmds:  map[string]cmdResult{`C:\Program Files\Go\bin\go.exe`: {out: versionLine("go1.27.0")}},
			calls: []string{`C:\Go\bin\go.exe version`, `C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "linux: the shadowing go fails", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/bin/go",
			cmds:     map[string]cmdResult{"/usr/bin/go": {err: errExit}},
			warnings: []Warning{{WarnShadowVersionUnreadable, "exit status 2"}},
			calls:    []string{"/opt/go/bin/go version", "/usr/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the shadowing go fails and says why", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/bin/go",
			cmds:     map[string]cmdResult{"/usr/bin/go": {err: &exec.ExitError{Stderr: []byte("go: no such toolchain\n")}}},
			warnings: []Warning{{WarnShadowVersionUnreadable, "<nil>: go: no such toolchain"}},
			calls:    []string{"/opt/go/bin/go version", "/usr/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the shadowing go prints something unexpected", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/bin/go",
			cmds:     map[string]cmdResult{"/usr/bin/go": {out: "hello\n"}},
			warnings: []Warning{{WarnShadowVersionUnreadable, `unexpected go version output: "hello"`}},
			calls:    []string{"/opt/go/bin/go version", "/usr/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the shadowing go is a development build", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/bin/go",
			status: StatusShadowed, version: target, pathBinary: "/usr/bin/go", pathVersion: "devel",
			cmds:  map[string]cmdResult{"/usr/bin/go": {out: "go version devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000 linux/amd64\n"}},
			calls: []string{"/opt/go/bin/go version", "/usr/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: go is not on PATH", l: linux, pathErr: exec.ErrNotFound,
			status: StatusPathMissing, version: target,
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "macOS: go is not on PATH after the pkg", l: darwin, target: Target{Installer: true}, pathErr: &exec.Error{Name: "go", Err: exec.ErrNotFound},
			status: StatusPathMissing, version: target,
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "windows: go is not on PATH", l: windows, pathErr: exec.ErrNotFound,
			status: StatusPathMissing, version: target,
			calls: []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "linux: PATH lookup fails for another reason", l: linux, pathErr: errors.New("permission denied"),
			status: StatusPathMissing, version: target,
			warnings: []Warning{{WarnLookPathFailed, "permission denied"}},
			calls:    []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: a relative PATH entry holds go", l: linux, path: "go", pathErr: &exec.Error{Name: "go", Err: exec.ErrDot},
			status: StatusShadowed, version: target, pathBinary: "go",
			warnings: []Warning{{WarnRelativePathEntry, "go"}},
			calls:    []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: a ./go path is reported the same way", l: linux, path: "./go", pathErr: exec.ErrDot,
			status: StatusShadowed, version: target, pathBinary: "./go",
			warnings: []Warning{{WarnRelativePathEntry, "./go"}},
			calls:    []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "macOS: a relative PATH entry holds go", l: darwin, path: "go", pathErr: &exec.Error{Name: "go", Err: exec.ErrDot},
			status: StatusShadowed, version: target, pathBinary: "go",
			warnings: []Warning{{WarnRelativePathEntry, "go"}},
			calls:    []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "windows: go in the current directory comes first", l: windows, path: `.\go.exe`, pathErr: &exec.Error{Name: "go", Err: exec.ErrDot},
			status: StatusShadowed, version: target, pathBinary: `.\go.exe`,
			warnings: []Warning{{WarnRelativePathEntry, `.\go.exe`}},
			calls:    []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
		{
			name: "windows: a restart is required", l: windows, target: Target{RebootRequired: true, Installer: true}, path: `C:\Program Files\Go\bin\go.exe`,
			status: StatusRebootRequired,
		},
		{
			name: "linux: a restart is required and the version is not checked", l: linux, target: Target{RebootRequired: true, Version: "garbage"},
			cmds:   map[string]cmdResult{"/usr/local/go/bin/go": {out: versionLine("go1.20.0")}},
			status: StatusRebootRequired,
		},
		{
			name: "linux: a release candidate", l: linux, target: Target{Version: "go1.28rc1"}, path: "/usr/local/go/bin/go",
			cmds:   map[string]cmdResult{"/usr/local/go/bin/go": {out: versionLine("go1.28rc1")}},
			status: StatusOK, version: "go1.28rc1", pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the target version has no go prefix", l: linux, target: Target{Version: "1.27.5"}, path: "/usr/local/go/bin/go",
			status: StatusOK, version: target, pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: a release published without a patch number", l: linux, target: Target{Version: "go1.20"}, path: "/usr/local/go/bin/go",
			cmds:   map[string]cmdResult{"/usr/local/go/bin/go": {out: versionLine("go1.20")}},
			status: StatusOK, version: "go1.20", pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the patch number is written differently", l: linux, target: Target{Version: "go1.27.0"}, path: "/usr/local/go/bin/go",
			cmds:   map[string]cmdResult{"/usr/local/go/bin/go": {out: versionLine("go1.27")}},
			status: StatusOK, version: "go1.27", pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "linux: the experiment suffix is not part of the version", l: linux, path: "/usr/local/go/bin/go",
			cmds:   map[string]cmdResult{"/usr/local/go/bin/go": {out: "go version go1.27.5 X:boringcrypto linux/amd64\n"}},
			status: StatusOK, version: target, pathBinary: "/usr/local/go/bin/go",
			calls: []string{"/usr/local/go/bin/go version"}, lookups: 1,
		},
		{
			name: "windows: the output has CRLF line ends", l: windows, path: `C:\Program Files\Go\bin\go.exe`,
			cmds:   map[string]cmdResult{`C:\Program Files\Go\bin\go.exe`: {out: "go version go1.27.5 windows/amd64\r\n"}},
			status: StatusOK, version: target, pathBinary: `C:\Program Files\Go\bin\go.exe`,
			calls: []string{`C:\Program Files\Go\bin\go.exe version`}, lookups: 1,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(tc.l.goos)
			f.path = tc.path
			f.pathErr = tc.pathErr
			for from, to := range tc.link {
				f.links[from] = to
			}
			tgt := tc.target
			if tgt.GOROOT == "" {
				tgt.GOROOT = tc.l.goroot
			}
			if tgt.Version == "" {
				tgt.Version = target
			}
			f.cmd(f.verifier().join(tgt.GOROOT, "bin", f.verifier().goExe()), versionLine(target))
			for bin, r := range tc.cmds {
				f.cmds[bin+" version"] = r
			}

			got, err := f.verifier().Verify(t.Context(), tgt)
			if err != nil {
				t.Fatalf("Verify failed: %v", err)
			}
			if got.Status != tc.status {
				t.Errorf("Status = %q, want %q", got.Status, tc.status)
			}
			if got.Version != tc.version {
				t.Errorf("Version = %q, want %q", got.Version, tc.version)
			}
			if got.PathBinary != tc.pathBinary {
				t.Errorf("PathBinary = %q, want %q", got.PathBinary, tc.pathBinary)
			}
			if got.PathVersion != tc.pathVersion {
				t.Errorf("PathVersion = %q, want %q", got.PathVersion, tc.pathVersion)
			}
			if !slices.Equal(got.Warnings, tc.warnings) {
				t.Errorf("Warnings = %v, want %v", got.Warnings, tc.warnings)
			}
			if !slices.Equal(f.callStrings(), tc.calls) {
				t.Errorf("commands run = %q, want %q", f.callStrings(), tc.calls)
			}
			if f.lookups != tc.lookups {
				t.Errorf("PATH lookups = %d, want %d", f.lookups, tc.lookups)
			}
			wantBin := f.verifier().join(tgt.GOROOT, "bin", f.verifier().goExe())
			if got.GoBinary != wantBin {
				t.Errorf("GoBinary = %q, want %q", got.GoBinary, wantBin)
			}
			for _, c := range f.calls {
				if c.deadline <= 0 || c.deadline > commandTimeout {
					t.Errorf("%s ran with %v left, want a deadline within %v", c, c.deadline, commandTimeout)
				}
			}
		})
	}
}

// TestVerifyFailures covers what makes Verify return an error.
func TestVerifyFailures(t *testing.T) {
	t.Parallel()

	bin := "/usr/local/go/bin/go"
	tests := []struct {
		name   string
		target Target
		cmd    cmdResult
		// wanted
		is      []error
		isNot   []error
		text    string // part of the message
		version string // Result.Version
		calls   int
	}{
		{
			name: "another version", cmd: cmdResult{out: versionLine("go1.27.0")},
			is: []error{ErrVerificationFailed}, text: `printed "go version go1.27.0 linux/amd64", want go1.27.5`, version: "go1.27.0", calls: 1,
		},
		{
			name: "the release candidate is not the release", target: Target{Version: "go1.28.0"}, cmd: cmdResult{out: versionLine("go1.28rc1")},
			is: []error{ErrVerificationFailed}, text: "want go1.28.0", version: "go1.28rc1", calls: 1,
		},
		{
			name: "the release is not the release candidate", target: Target{Version: "go1.28rc1"}, cmd: cmdResult{out: versionLine("go1.28")},
			is: []error{ErrVerificationFailed}, text: "want go1.28rc1", version: "go1.28", calls: 1,
		},
		{
			name: "a development build", cmd: cmdResult{out: "go version devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000 linux/amd64\n"},
			is: []error{ErrVerificationFailed}, text: "devel go1.28-abc1234", version: "devel", calls: 1,
		},
		{
			name: "output that is not a version", cmd: cmdResult{out: "go version banana linux/amd64\n"},
			is: []error{ErrVerificationFailed}, text: `printed "go version banana linux/amd64"`, version: "banana", calls: 1,
		},
		{
			name: "output without the usual prefix", cmd: cmdResult{out: "hello\n"},
			is: []error{ErrVerificationFailed, errUnexpectedOutput}, text: `"hello"`, calls: 1,
		},
		{
			name: "no output", cmd: cmdResult{},
			is: []error{ErrVerificationFailed, errUnexpectedOutput}, calls: 1,
		},
		{
			name: "go cannot be run", cmd: cmdResult{err: errExit},
			is: []error{ErrVerificationFailed, errExit}, text: bin, calls: 1,
		},
		{
			name: "go fails and says why", cmd: cmdResult{err: &exec.ExitError{Stderr: []byte("go: parsing $GOFLAGS: unknown flag -badflag\n")}},
			is: []error{ErrVerificationFailed}, text: "go: parsing $GOFLAGS: unknown flag -badflag", calls: 1,
		},
		{
			name: "go cannot be found", cmd: cmdResult{err: exec.ErrNotFound},
			is: []error{ErrVerificationFailed, exec.ErrNotFound}, calls: 1,
		},
		{
			name: "invalid target version", target: Target{Version: "devel"}, cmd: cmdResult{out: versionLine(target)},
			is: []error{upstream.ErrInvalidVersion}, isNot: []error{ErrVerificationFailed}, text: "target version", calls: 0,
		},
		{
			name: "empty target version", target: Target{Version: " "}, cmd: cmdResult{out: versionLine(target)},
			is: []error{upstream.ErrInvalidVersion}, isNot: []error{ErrVerificationFailed}, calls: 0,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake("linux")
			f.path = bin
			f.cmds[bin+" version"] = tc.cmd
			tgt := tc.target
			tgt.GOROOT = "/usr/local/go"
			if tgt.Version == "" {
				tgt.Version = target
			}

			got, err := f.verifier().Verify(t.Context(), tgt)
			if err == nil {
				t.Fatalf("Verify succeeded with %+v, want an error", got)
			}
			for _, want := range tc.is {
				if !errors.Is(err, want) {
					t.Errorf("error %q does not wrap %v", err, want)
				}
			}
			for _, not := range tc.isNot {
				if errors.Is(err, not) {
					t.Errorf("error %q wraps %v, want it not to", err, not)
				}
			}
			if !strings.Contains(err.Error(), tc.text) {
				t.Errorf("error %q does not contain %q", err, tc.text)
			}
			if got.Version != tc.version {
				t.Errorf("Version = %q, want %q", got.Version, tc.version)
			}
			if got.GoBinary != bin {
				t.Errorf("GoBinary = %q, want %q: the partial result still names the binary", got.GoBinary, bin)
			}
			if len(f.calls) != tc.calls {
				t.Errorf("commands run = %q, want %d", f.callStrings(), tc.calls)
			}
			if f.lookups != 0 {
				t.Errorf("PATH was searched %d times after a failed verification, want none", f.lookups)
			}
		})
	}
}

// TestVerifyNeedsAnAbsoluteGOROOT checks that a GOROOT that is empty or relative, by the
// rules of the target OS, is refused before anything runs. A relative one would be compared
// with PATH entries that resolve against the current directory, and report a false shadow.
func TestVerifyNeedsAnAbsoluteGOROOT(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		goos   string
		goroot string
	}{
		{name: "linux: empty", goos: "linux"},
		{name: "linux: a name", goos: "linux", goroot: "go"},
		{name: "linux: relative", goos: "linux", goroot: "usr/local/go"},
		{name: "linux: dot", goos: "linux", goroot: "./go"},
		{name: "linux: parent", goos: "linux", goroot: "../go"},
		{name: "linux: a Windows path", goos: "linux", goroot: `C:\Go`},
		{name: "macOS: relative", goos: "darwin", goroot: "go/1.27.5"},
		{name: "macOS: empty", goos: "darwin"},
		{name: "windows: empty", goos: "windows"},
		{name: "windows: a name", goos: "windows", goroot: "Go"},
		{name: "windows: relative", goos: "windows", goroot: `Program Files\Go`},
		{name: "windows: a drive without a directory", goos: "windows", goroot: "C:Go"},
		{name: "windows: rooted on the current drive", goos: "windows", goroot: `\Go`},
		{name: "windows: a Unix path", goos: "windows", goroot: "/usr/local/go"},
		{name: "windows: a single separator is not UNC", goos: "windows", goroot: `\`},
	}

	for _, tc := range tests {
		for _, reboot := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/reboot=%v", tc.name, reboot), func(t *testing.T) {
				t.Parallel()
				f := newFake(tc.goos)
				f.path = "/anywhere/go"
				_, err := f.verifier().Verify(t.Context(), Target{GOROOT: tc.goroot, Version: target, RebootRequired: reboot})
				if err == nil || !strings.Contains(err.Error(), "absolute") {
					t.Fatalf("error = %v, want one saying the GOROOT must be absolute", err)
				}
				if errors.Is(err, ErrVerificationFailed) {
					t.Errorf("error %q wraps ErrVerificationFailed, but nothing was verified", err)
				}
				if len(f.calls) != 0 || f.lookups != 0 {
					t.Errorf("ran %q and searched PATH %d times, want neither", f.callStrings(), f.lookups)
				}
			})
		}
	}
}

// TestVerifyTimeout checks that a go that never answers is cut off and reported as a
// failed verification, while a shadowing go that never answers is only a warning.
func TestVerifyTimeout(t *testing.T) {
	t.Parallel()

	t.Run("the new go hangs", func(t *testing.T) {
		t.Parallel()
		f := newFake("linux")
		f.timeout = 20 * time.Millisecond
		f.path = "/usr/local/go/bin/go"
		f.cmds["/usr/local/go/bin/go version"] = cmdResult{hang: true}
		_, err := f.verifier().Verify(t.Context(), Target{GOROOT: "/usr/local/go", Version: target})
		if !errors.Is(err, ErrVerificationFailed) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("error = %v, want ErrVerificationFailed wrapping the deadline", err)
		}
		if !strings.Contains(err.Error(), "timed out") {
			t.Errorf("error %q does not say it timed out", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Errorf("error %q wraps context.Canceled, but nobody cancelled", err)
		}
	})

	t.Run("the shadowing go hangs", func(t *testing.T) {
		t.Parallel()
		f := newFake("linux")
		f.timeout = 20 * time.Millisecond
		f.path = "/usr/bin/go"
		f.cmd("/opt/go/bin/go", versionLine(target))
		f.cmds["/usr/bin/go version"] = cmdResult{hang: true}
		got, err := f.verifier().Verify(t.Context(), Target{GOROOT: "/opt/go", Version: target})
		if err != nil {
			t.Fatalf("Verify failed: %v", err)
		}
		if got.Status != StatusShadowed || got.PathVersion != "" {
			t.Errorf("Status = %q, PathVersion = %q; want a shadow of unknown version", got.Status, got.PathVersion)
		}
		if len(got.Warnings) != 1 || got.Warnings[0].Code != WarnShadowVersionUnreadable || !strings.Contains(got.Warnings[0].Detail, "timed out") {
			t.Errorf("Warnings = %v, want one saying the query timed out", got.Warnings)
		}
	})
}

// TestVerifyCancellation checks that a cancelled context ends Verify with the context's
// error, not with a verification failure or a warning.
func TestVerifyCancellation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		cancelAt int // the command during which the context is cancelled
	}{
		{name: "while the new go runs", cancelAt: 1},
		{name: "while the shadowing go runs", cancelAt: 2},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			f := newFake("linux")
			f.path = "/usr/bin/go"
			f.cmd("/opt/go/bin/go", versionLine(target))
			f.cmdErr("/usr/bin/go", errors.New("signal: killed"))
			f.onRun = func(n int) {
				if n == tc.cancelAt {
					cancel()
				}
			}
			if tc.cancelAt == 1 {
				f.cmdErr("/opt/go/bin/go", errors.New("signal: killed"))
			}

			_, err := f.verifier().Verify(ctx, Target{GOROOT: "/opt/go", Version: target})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("error = %v, want one wrapping context.Canceled", err)
			}
			if errors.Is(err, ErrVerificationFailed) {
				t.Errorf("error %q wraps ErrVerificationFailed, want the cancellation only", err)
			}
		})
	}
}

// TestGoEnvironment checks the environment every go runs in, for the new binary and for
// the one that shadows it.
func TestGoEnvironment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		l    layout
		env  []string
		want []string
	}{
		{
			name: "linux drops GOROOT and replaces GOTOOLCHAIN", l: linux,
			env:  []string{"PATH=/usr/bin", "GOROOT=/old/go", "GOTOOLCHAIN=go1.99", "HOME=/home/u", "GOTOOLCHAIN=auto"},
			want: []string{"PATH=/usr/bin", "HOME=/home/u", "GOTOOLCHAIN=local"},
		},
		{
			name: "linux names are case-sensitive", l: linux,
			env:  []string{"goroot=/keep", "Gotoolchain=keep"},
			want: []string{"goroot=/keep", "Gotoolchain=keep", "GOTOOLCHAIN=local"},
		},
		{
			name: "linux without an environment", l: linux,
			want: []string{"GOTOOLCHAIN=local"},
		},
		{
			name: "windows names are case-insensitive", l: windows,
			env:  []string{`Path=C:\Windows`, `goroot=C:\old`, `GoToolchain=auto`, `GOROOT=C:\older`, `SystemRoot=C:\Windows`},
			want: []string{`Path=C:\Windows`, `SystemRoot=C:\Windows`, "GOTOOLCHAIN=local"},
		},
		{
			name: "a value that merely mentions GOROOT is kept", l: linux,
			env:  []string{"GOROOTX=1", "MY_GOROOT=2", "NOEQUALSIGN"},
			want: []string{"GOROOTX=1", "MY_GOROOT=2", "NOEQUALSIGN", "GOTOOLCHAIN=local"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(tc.l.goos)
			f.env = tc.env
			f.path = "/elsewhere/go"
			f.cmd(f.verifier().join(tc.l.goroot, "bin", f.verifier().goExe()), versionLine(target))
			f.cmd("/elsewhere/go", versionLine("go1.20.0"))

			if _, err := f.verifier().Verify(t.Context(), Target{GOROOT: tc.l.goroot, Version: target}); err != nil {
				t.Fatalf("Verify failed: %v", err)
			}
			if len(f.calls) != 2 {
				t.Fatalf("commands run = %q, want the new go and the shadowing go", f.callStrings())
			}
			for _, c := range f.calls {
				if !slices.Equal(c.env, tc.want) {
					t.Errorf("%s ran with environment %q, want %q", c, c.env, tc.want)
				}
			}
		})
	}
}

func TestParseGoVersionOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		out   string
		line  string
		token string
		ok    bool
	}{
		{name: "release", out: "go version go1.27.5 linux/amd64\n", line: "go version go1.27.5 linux/amd64", token: "go1.27.5", ok: true},
		{name: "windows line ends", out: "go version go1.27.5 windows/amd64\r\n", line: "go version go1.27.5 windows/amd64", token: "go1.27.5", ok: true},
		{name: "windows line ends after the first line", out: "go version go1.27.5 windows/amd64\r\nsomething\r\n", line: "go version go1.27.5 windows/amd64", token: "go1.27.5", ok: true},
		{name: "experiment", out: "go version go1.27.5 X:boringcrypto linux/amd64", line: "go version go1.27.5 X:boringcrypto linux/amd64", token: "go1.27.5", ok: true},
		{name: "release candidate", out: "go version go1.28rc1 darwin/arm64\n", line: "go version go1.28rc1 darwin/arm64", token: "go1.28rc1", ok: true},
		{name: "development build", out: "go version devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000 linux/amd64\n", line: "go version devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000 linux/amd64", token: "devel", ok: true},
		{name: "only the first line counts", out: "go version go1.27.5 linux/amd64\nwarning: something\n", line: "go version go1.27.5 linux/amd64", token: "go1.27.5", ok: true},
		{name: "leading blank lines", out: "\n\ngo version go1.27.5 linux/amd64\n", line: "go version go1.27.5 linux/amd64", token: "go1.27.5", ok: true},
		{name: "a different program", out: "version 1.2.3\n"},
		{name: "prefix without a version", out: "go version\n"},
		{name: "prefix with only spaces after it", out: "go version   \n"},
		{name: "empty", out: ""},
		{name: "the prefix is on the second line", out: "hello\ngo version go1.27.5 linux/amd64\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line, token, ok := parseGoVersionOutput(tc.out)
			if line != tc.line || token != tc.token || ok != tc.ok {
				t.Errorf("parseGoVersionOutput(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.out, line, token, ok, tc.line, tc.token, tc.ok)
			}
		})
	}
}

func TestWithStderr(t *testing.T) {
	t.Parallel()

	exit := func(stderr string) error { return &exec.ExitError{Stderr: []byte(stderr)} }
	tests := []struct {
		name string
		err  error
		want string // the message; empty means err itself
	}{
		{name: "one line", err: exit("go: parsing $GOFLAGS: unknown flag -badflag\n"), want: "<nil>: go: parsing $GOFLAGS: unknown flag -badflag"},
		{name: "blank lines and padding are dropped", err: exit("\n  first  \n\n\t\nsecond\r\n\n"), want: "<nil>: first; second"},
		{name: "only the first lines are kept", err: exit("1\n2\n3\n4\n5\n6\n7\n"), want: "<nil>: 1; 2; 3; 4; 5"},
		{name: "exactly the limit", err: exit("1\n2\n3\n4\n5\n"), want: "<nil>: 1; 2; 3; 4; 5"},
		{name: "invalid UTF-8 is removed", err: exit("go: bad \xff byte\n"), want: "<nil>: go: bad  byte"},
		{name: "exactly the byte limit", err: exit(strings.Repeat("x", 1024)), want: "<nil>: " + strings.Repeat("x", 1024)},
		{name: "one byte over the limit", err: exit(strings.Repeat("x", 1025)), want: "<nil>: " + strings.Repeat("x", 1024) + "…"},
		{name: "the cut falls on a rune boundary", err: exit(strings.Repeat("é", 600)), want: "<nil>: " + strings.Repeat("é", 512) + "…"},
		{name: "the cut never splits a rune", err: exit("a" + strings.Repeat("é", 600)), want: "<nil>: a" + strings.Repeat("é", 511) + "…"},
		{name: "no stderr", err: exit("")},
		{name: "blank stderr", err: exit(" \n\t\n")},
		{name: "not an exit error", err: errors.New("fork/exec: permission denied")},
		{name: "a wrapped exit error", err: fmt.Errorf("timed out: %w", exit("boom\n")), want: "timed out: <nil>: boom"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := withStderr(tc.err)
			want := tc.want
			if want == "" {
				want = tc.err.Error()
			}
			if got.Error() != want {
				t.Errorf("withStderr = %q, want %q", got, want)
			}
			if !errors.Is(got, tc.err) {
				t.Errorf("withStderr(%v) = %v, which no longer wraps it", tc.err, got)
			}
		})
	}
}
