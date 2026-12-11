package detect

import (
	"context"
	"errors"
	"io/fs"
	"os/exec"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

const target = "go1.27.5"

// exitError mimics *exec.ExitError: a command that ran and exited with a status.
type exitError int

func (e exitError) Error() string { return "exit status " + strconv.Itoa(int(e)) }
func (e exitError) ExitCode() int { return int(e) }

// errExit is what dpkg, rpm, pacman and apk report for a path no package owns.
var errExit = exitError(1)

type call struct {
	name     string
	args     []string
	env      []string
	deadline time.Duration // time left on the context when the command started; 0 means unbounded
}

func (c call) String() string {
	return strings.Join(append([]string{c.name}, c.args...), " ")
}

type cmdResult struct {
	out string
	err error
}

// fakeSystem is an in-memory operating system for a Detector. Paths are plain
// strings, so Windows and macOS layouts can be exercised from any host.
type fakeSystem struct {
	goos    string
	env     []string
	home    string
	homeErr error
	path    map[string]string
	links   map[string]string
	files   map[string]string
	exist   []string
	cmds    map[string]cmdResult
	cwd     string
	absErr  error
	msi     map[string][]string
	msiErr  error
	msiFail map[string]error

	calls []call
}

func newFake(goos string) *fakeSystem {
	return &fakeSystem{
		goos:    goos,
		path:    map[string]string{},
		links:   map[string]string{},
		files:   map[string]string{},
		cmds:    map[string]cmdResult{},
		msi:     map[string][]string{},
		msiFail: map[string]error{},
	}
}

func (f *fakeSystem) join(elem ...string) string {
	return (&Detector{goos: f.goos}).target().Join(elem...)
}

func (f *fakeSystem) withGo(entry string) *fakeSystem {
	f.path["go"] = entry
	return f
}

func (f *fakeSystem) withHome(home string) *fakeSystem {
	f.home = home
	return f
}

func (f *fakeSystem) withEnv(kv ...string) *fakeSystem {
	f.env = append(f.env, kv...)
	return f
}

func (f *fakeSystem) link(from, to string) *fakeSystem {
	f.links[from] = to
	return f
}

func (f *fakeSystem) file(p, content string) *fakeSystem {
	f.files[p] = content
	return f
}

func (f *fakeSystem) exists(p ...string) *fakeSystem {
	f.exist = append(f.exist, p...)
	return f
}

func (f *fakeSystem) cmd(key, out string) *fakeSystem {
	f.cmds[key] = cmdResult{out: out}
	return f
}

func (f *fakeSystem) cmdErr(key string, err error) *fakeSystem {
	f.cmds[key] = cmdResult{err: err}
	return f
}

func (f *fakeSystem) version(root, content string) *fakeSystem {
	return f.file(f.join(root, "VERSION"), content)
}

func (f *fakeSystem) detector() *Detector {
	d := &Detector{goos: f.goos, env: f.env}
	d.homeDir = func() (string, error) {
		if f.homeErr != nil {
			return "", f.homeErr
		}
		return f.home, nil
	}
	d.absPath = func(p string) (string, error) {
		if f.absErr != nil {
			return "", f.absErr
		}
		if f.cwd == "" || strings.HasPrefix(p, "/") || (f.goos == "windows" && strings.Contains(p, ":")) {
			return p, nil
		}
		return path.Clean(f.join(f.cwd, p)), nil
	}
	d.lookPath = func(name string) (string, error) {
		if p, ok := f.path[name]; ok {
			return p, nil
		}
		return "", exec.ErrNotFound
	}
	d.evalSymlinks = func(p string) (string, error) {
		if to, ok := f.links[p]; ok {
			return to, nil
		}
		return p, nil
	}
	d.readFile = func(p string) ([]byte, error) {
		if c, ok := f.files[p]; ok {
			return []byte(c), nil
		}
		return nil, fs.ErrNotExist
	}
	d.exists = func(p string) bool {
		_, isFile := f.files[p]
		_, isLink := f.links[p]
		return isFile || isLink || slices.Contains(f.exist, p)
	}
	d.run = func(ctx context.Context, env []string, name string, args ...string) ([]byte, error) {
		c := call{name: name, args: slices.Clone(args), env: slices.Clone(env)}
		if deadline, ok := ctx.Deadline(); ok {
			c.deadline = time.Until(deadline)
		}
		f.calls = append(f.calls, c)
		r, ok := f.cmds[name+" "+strings.Join(args, " ")]
		if !ok {
			return nil, errExit
		}
		return []byte(r.out), r.err
	}
	d.msiLocations = func(code string) ([]string, error) {
		if err := f.msiFail[code]; err != nil {
			return nil, err
		}
		if f.msiErr != nil {
			return nil, f.msiErr
		}
		return f.msi[code], nil
	}
	return d
}

func (f *fakeSystem) callStrings() []string {
	out := make([]string, 0, len(f.calls))
	for _, c := range f.calls {
		out = append(out, c.String())
	}
	return out
}

type want struct {
	installed bool
	mode      Mode
	manager   string
	cmd       string
	goBinary  string
	goroot    string
	version   string
	warnings  []WarningCode
	calls     []string
}

func checkResult(t *testing.T, got Result, f *fakeSystem, w want) {
	t.Helper()
	if got.Installed != w.installed {
		t.Errorf("Installed = %v, want %v", got.Installed, w.installed)
	}
	if got.Mode != w.mode {
		t.Errorf("Mode = %q, want %q", got.Mode, w.mode)
	}
	if got.ManagerName != w.manager {
		t.Errorf("ManagerName = %q, want %q", got.ManagerName, w.manager)
	}
	if cmd := got.SuggestedUpgradeCmd(target); cmd != w.cmd {
		t.Errorf("SuggestedUpgradeCmd = %q, want %q", cmd, w.cmd)
	}
	if got.GoBinary != w.goBinary {
		t.Errorf("GoBinary = %q, want %q", got.GoBinary, w.goBinary)
	}
	if got.GOROOT != w.goroot {
		t.Errorf("GOROOT = %q, want %q", got.GOROOT, w.goroot)
	}
	if got.Version != w.version {
		t.Errorf("Version = %q, want %q", got.Version, w.version)
	}
	var codes []WarningCode
	for _, warning := range got.Warnings {
		codes = append(codes, warning.Code)
	}
	if !slices.Equal(codes, w.warnings) {
		t.Errorf("Warnings = %v, want %v", codes, w.warnings)
	}
	if calls := f.callStrings(); !slices.Equal(calls, w.calls) {
		t.Errorf("commands run = %q, want %q", calls, w.calls)
	}
}

// linuxQueries lists the ownership probes run, in order, for a Go binary that
// no path rule matched on Linux.
func linuxQueries(resolved string) []string {
	return []string{
		"dpkg -S " + resolved,
		"rpm -qf " + resolved,
		"pacman -Qo " + resolved,
		"apk info --who-owns " + resolved,
	}
}

const (
	unixRoot    = "/opt/goroot"
	windowsRoot = `C:\opt\goroot`
)

type managedCase struct {
	name     string
	goos     string
	entry    string
	resolved string
	manager  string
	cmd      string
	prepare  func(*fakeSystem)
}

func (c managedCase) build() (*fakeSystem, want) {
	root := unixRoot
	if c.goos == "windows" {
		root = windowsRoot
	}
	f := newFake(c.goos).withGo(c.entry)
	if c.resolved != "" {
		f.link(c.entry, c.resolved)
	}
	f.version(root, "go1.27.0\n").cmd(c.entry+" env GOROOT", root+"\n")
	if c.prepare != nil {
		c.prepare(f)
	}
	return f, want{
		installed: true,
		mode:      ModeManaged,
		manager:   c.manager,
		cmd:       c.cmd,
		goBinary:  c.entry,
		goroot:    root,
		version:   "go1.27.0",
		calls:     []string{c.entry + " env GOROOT"},
	}
}

func TestDetectManagedByPath(t *testing.T) {
	t.Parallel()

	home := func(h string) func(*fakeSystem) { return func(f *fakeSystem) { f.withHome(h) } }
	programData := func(f *fakeSystem) { f.withEnv(`ProgramData=C:\ProgramData`) }

	tests := []managedCase{
		{name: "mise installs", goos: "linux", entry: "/home/u/.local/share/mise/installs/go/1.27.5/bin/go", manager: "mise", cmd: "mise use -g go@1.27.5"},
		{name: "mise shim symlink", goos: "linux", entry: "/home/u/.local/share/mise/shims/go", resolved: "/usr/bin/mise", manager: "mise", cmd: "mise use -g go@1.27.5"},
		{name: "mise matched through resolved target only", goos: "linux", entry: "/usr/local/bin/go", resolved: "/home/u/.local/share/mise/installs/go/1.27.5/bin/go", manager: "mise", cmd: "mise use -g go@1.27.5"},
		{name: "legacy rtx", goos: "linux", entry: "/home/u/.rtx/installs/go/1.27.5/bin/go", manager: "mise", cmd: "mise use -g go@1.27.5"},
		{name: "mise on windows is case-insensitive", goos: "windows", entry: `C:\Users\u\AppData\Local\Mise\Installs\go\1.27.5\bin\go.exe`, manager: "mise", cmd: "mise use -g go@1.27.5"},
		{name: "asdf", goos: "linux", entry: "/home/u/.asdf/installs/golang/1.27.5/go/bin/go", manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5"},
		{name: "asdf shim", goos: "darwin", entry: "/Users/u/.asdf/shims/go", manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5"},
		{name: "gvm", goos: "linux", entry: "/home/u/.gvm/gos/go1.27.5/bin/go", manager: "gvm", cmd: "gvm install go1.27.5 && gvm use go1.27.5 --default"},
		{name: "goenv", goos: "linux", entry: "/home/u/.goenv/versions/1.27.5/bin/go", manager: "goenv", cmd: "goenv install 1.27.5 && goenv global 1.27.5"},
		{name: "goup current", goos: "linux", entry: "/home/u/.go/current/bin/go", manager: "goup", cmd: "goup install 1.27.5"},
		{name: "goup versioned", goos: "linux", entry: "/home/u/.go/go1.27.5/bin/go", manager: "goup", cmd: "goup install 1.27.5"},
		{name: "golang.org/dl", goos: "linux", entry: "/home/u/sdk/go1.27.5/bin/go", manager: "golang.org/dl", cmd: "go install golang.org/dl/go1.27.5@latest && go1.27.5 download", prepare: home("/home/u")},
		{name: "golang.org/dl on windows", goos: "windows", entry: `C:\Users\u\sdk\go1.27.5\bin\go.exe`, manager: "golang.org/dl", cmd: "go install golang.org/dl/go1.27.5@latest && go1.27.5 download", prepare: home(`C:\Users\U`)},
		{name: "nix on linux", goos: "linux", entry: "/run/current-system/sw/bin/go", resolved: "/nix/store/abc-go-1.27.5/bin/go", manager: "nix"},
		{name: "nix on macOS", goos: "darwin", entry: "/Users/u/.nix-profile/bin/go", resolved: "/nix/store/abc-go-1.27.5/bin/go", manager: "nix"},
		{name: "snap shim", goos: "linux", entry: "/snap/bin/go", resolved: "/usr/bin/snap", manager: "snap", cmd: "sudo snap refresh go --classic"},
		{name: "inside snap", goos: "linux", entry: "/usr/local/bin/go", resolved: "/snap/go/10000/bin/go", manager: "snap", cmd: "sudo snap refresh go --classic"},
		{name: "linuxbrew", goos: "linux", entry: "/home/linuxbrew/.linuxbrew/bin/go", manager: "brew", cmd: "brew upgrade go"},
		{name: "linuxbrew versioned formula", goos: "linux", entry: "/home/linuxbrew/.linuxbrew/bin/go", resolved: "/home/linuxbrew/.linuxbrew/Cellar/go@1.22/1.22.12/libexec/bin/go", manager: "brew"},
		{name: "linuxbrew in the home directory", goos: "linux", entry: "/home/u/.linuxbrew/bin/go", resolved: "/home/u/.linuxbrew/Cellar/go/1.27.5/libexec/bin/go", manager: "brew", cmd: "brew upgrade go"},
		{name: "homebrew on Apple silicon", goos: "darwin", entry: "/opt/homebrew/bin/go", resolved: "/opt/homebrew/Cellar/go/1.27.5/libexec/bin/go", manager: "brew", cmd: "brew upgrade go"},
		{name: "homebrew Cellar on Intel", goos: "darwin", entry: "/usr/local/bin/go", resolved: "/usr/local/Cellar/go/1.27.5/libexec/bin/go", manager: "brew", cmd: "brew upgrade go"},
		{name: "homebrew opt on Intel", goos: "darwin", entry: "/usr/local/opt/go/libexec/bin/go", manager: "brew", cmd: "brew upgrade go"},
		{name: "homebrew versioned formula Cellar on Intel", goos: "darwin", entry: "/usr/local/bin/go", resolved: "/usr/local/Cellar/go@1.22/1.22.12/libexec/bin/go", manager: "brew"},
		{name: "homebrew versioned formula opt on Intel", goos: "darwin", entry: "/usr/local/opt/go@1.22/libexec/bin/go", manager: "brew"},
		{name: "homebrew versioned formula on Apple silicon", goos: "darwin", entry: "/opt/homebrew/bin/go", resolved: "/opt/homebrew/Cellar/go@1.22/1.22.12/libexec/bin/go", manager: "brew"},
		{name: "macports", goos: "darwin", entry: "/opt/local/bin/go", manager: "macports", cmd: "sudo port upgrade go"},
		{name: "scoop apps", goos: "windows", entry: `C:\Users\u\scoop\apps\go\current\bin\go.exe`, manager: "scoop", cmd: "scoop update go"},
		{name: "scoop shims", goos: "windows", entry: `C:\Users\u\scoop\shims\go.exe`, manager: "scoop", cmd: "scoop update go"},
		{name: "scoop is case-insensitive", goos: "windows", entry: `C:\USERS\U\SCOOP\APPS\GO\current\bin\go.exe`, manager: "scoop", cmd: "scoop update go"},
		{name: "chocolatey binary", goos: "windows", entry: `C:\ProgramData\chocolatey\bin\go.exe`, manager: "chocolatey", cmd: "choco upgrade golang", prepare: programData},
		{name: "chocolatey binary with other ProgramData casing", goos: "windows", entry: `c:\programdata\Chocolatey\lib\golang\tools\go\bin\go.exe`, manager: "chocolatey", cmd: "choco upgrade golang", prepare: programData},
		{name: "chocolatey package present", goos: "windows", entry: `C:\Program Files\Go\bin\go.exe`, manager: "chocolatey", cmd: "choco upgrade golang", prepare: func(f *fakeSystem) {
			programData(f)
			f.exists(`C:\ProgramData\chocolatey\lib\golang`)
		}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, w := tc.build()
			got, err := f.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			checkResult(t, got, f, w)
		})
	}
}

func TestDetectManagedByPackageQuery(t *testing.T) {
	t.Parallel()

	const bin = "/usr/lib/go-1.22/bin/go"
	build := func(succeedWith string, zypper bool) *fakeSystem {
		f := newFake("linux").withGo("/usr/bin/go").link("/usr/bin/go", bin)
		f.version("/usr/lib/go-1.22", "go1.22.2\n").cmd("/usr/bin/go env GOROOT", "/usr/lib/go-1.22\n")
		f.cmd(succeedWith, "owned\n")
		if zypper {
			f.path["zypper"] = "/usr/bin/zypper"
		}
		return f
	}

	tests := []struct {
		name    string
		sys     *fakeSystem
		manager string
		cmd     string
		queries []string
	}{
		{name: "dpkg", sys: build("dpkg -S "+bin, false), manager: "apt", cmd: "sudo apt update && sudo apt install --only-upgrade golang-go", queries: linuxQueries(bin)[:1]},
		{name: "rpm with dnf", sys: build("rpm -qf "+bin, false), manager: "dnf", cmd: "sudo dnf upgrade golang", queries: linuxQueries(bin)[:2]},
		{name: "rpm with zypper", sys: build("rpm -qf "+bin, true), manager: "zypper", cmd: "sudo zypper update go", queries: linuxQueries(bin)[:2]},
		{name: "pacman", sys: build("pacman -Qo "+bin, false), manager: "pacman", cmd: "sudo pacman -Syu go", queries: linuxQueries(bin)[:3]},
		{name: "apk", sys: build("apk info --who-owns "+bin, false), manager: "apk", cmd: "sudo apk upgrade go", queries: linuxQueries(bin)},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			checkResult(t, got, tc.sys, want{
				installed: true,
				mode:      ModeManaged,
				manager:   tc.manager,
				cmd:       tc.cmd,
				goBinary:  "/usr/bin/go",
				goroot:    "/usr/lib/go-1.22",
				version:   "go1.22.2",
				calls:     append(slices.Clone(tc.queries), "/usr/bin/go env GOROOT"),
			})
			if got.ResolvedBinary != bin {
				t.Errorf("ResolvedBinary = %q, want %q", got.ResolvedBinary, bin)
			}
		})
	}
}

func TestDetectUnmanaged(t *testing.T) {
	t.Parallel()

	const (
		macPkgQuery = "pkgutil --pkg-info org.golang.go"
		msiAMD64    = "{22ea7650-4ac6-4001-bf29-f4b8775db1c0}"
		msiARM64    = "{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}"
		pf          = `C:\Program Files\Go`
	)

	tests := []struct {
		name  string
		sys   *fakeSystem
		entry string
		root  string
		mode  Mode
		calls []string
		warns []WarningCode
	}{
		{
			name:  "linux archive",
			sys:   newFake("linux").withGo("/usr/local/go/bin/go").version("/usr/local/go", "go1.27.5\ntime 2026-12-01T00:00:00Z\n"),
			entry: "/usr/local/go/bin/go", root: "/usr/local/go", mode: ModeArchive,
			calls: linuxQueries("/usr/local/go/bin/go"),
		},
		{
			name:  "archive reached through a symlink",
			sys:   newFake("linux").withGo("/usr/local/bin/go").link("/usr/local/bin/go", "/opt/go-1.27.5/bin/go").version("/opt/go-1.27.5", "go1.27.5\n"),
			entry: "/usr/local/bin/go", root: "/opt/go-1.27.5", mode: ModeArchive,
			calls: linuxQueries("/opt/go-1.27.5/bin/go"),
		},
		{
			name:  "macOS pkg",
			sys:   newFake("darwin").withGo("/usr/local/go/bin/go").version("/usr/local/go", "go1.27.5\n").cmd(macPkgQuery, "package-id: org.golang.go\n"),
			entry: "/usr/local/go/bin/go", root: "/usr/local/go", mode: ModeInstaller,
			calls: []string{macPkgQuery},
		},
		{
			name:  "macOS receipt exists but go is not the pkg tree",
			sys:   newFake("darwin").withGo("/Users/u/go-archive/bin/go").version("/Users/u/go-archive", "go1.27.5\n").cmd(macPkgQuery, "package-id: org.golang.go\n"),
			entry: "/Users/u/go-archive/bin/go", root: "/Users/u/go-archive", mode: ModeArchive,
		},
		{
			name:  "macOS archive without receipt",
			sys:   newFake("darwin").withGo("/usr/local/go/bin/go").version("/usr/local/go", "go1.27.5\n"),
			entry: "/usr/local/go/bin/go", root: "/usr/local/go", mode: ModeArchive,
			calls: []string{macPkgQuery},
		},
		{
			name: "windows msi",
			sys: func() *fakeSystem {
				f := newFake("windows").withGo(pf+`\bin\go.exe`).version(pf, "go1.27.5\n")
				f.msi[msiAMD64] = []string{`C:\Program Files\Go\`}
				return f
			}(),
			entry: pf + `\bin\go.exe`, root: pf, mode: ModeInstaller,
		},
		{
			name: "windows msi of the other architecture with different casing",
			sys: func() *fakeSystem {
				f := newFake("windows").withGo(pf+`\bin\go.exe`).version(pf, "go1.27.5\n")
				f.msi[msiARM64] = []string{`c:\program files\go`}
				return f
			}(),
			entry: pf + `\bin\go.exe`, root: pf, mode: ModeInstaller,
		},
		{
			name: "windows msi installed elsewhere",
			sys: func() *fakeSystem {
				f := newFake("windows").withGo(pf+`\bin\go.exe`).version(pf, "go1.27.5\n")
				f.msi[msiAMD64] = []string{`D:\Go\`}
				return f
			}(),
			entry: pf + `\bin\go.exe`, root: pf, mode: ModeArchive,
		},
		{
			name: "windows msi query failure is reported",
			sys: func() *fakeSystem {
				f := newFake("windows").withGo(pf+`\bin\go.exe`).version(pf, "go1.27.5\n")
				f.msiErr = errors.New("msi.dll unavailable")
				return f
			}(),
			entry: pf + `\bin\go.exe`, root: pf, mode: ModeArchive,
			warns: []WarningCode{WarnInstallerQueryFailed},
		},
		{
			name:  "windows zip",
			sys:   newFake("windows").withGo(`C:\tools\go\bin\go.exe`).version(`C:\tools\go`, "go1.27.5\n"),
			entry: `C:\tools\go\bin\go.exe`, root: `C:\tools\go`, mode: ModeArchive,
		},
		{
			name:  "windows zip with an upper-case BIN directory",
			sys:   newFake("windows").withGo(`C:\Go\BIN\go.exe`).version(`C:\Go`, "go1.27.5\n"),
			entry: `C:\Go\BIN\go.exe`, root: `C:\Go`, mode: ModeArchive,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			checkResult(t, got, tc.sys, want{
				installed: true, mode: tc.mode, goBinary: tc.entry, goroot: tc.root,
				version: "go1.27.5", calls: tc.calls, warnings: tc.warns,
			})
		})
	}
}

// TestDetectPathSegmentFalsePositives checks that manager rules match whole
// path segments and never substrings.
func TestDetectPathSegmentFalsePositives(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		root string
		home string
	}{
		{name: "promise is not mise", goos: "linux", root: "/home/promise/go", home: "/home/promise"},
		{name: "premise installs", goos: "linux", root: "/srv/premise/installs/go"},
		{name: "asdf backup directory", goos: "linux", root: "/home/u/.asdf-backup/go"},
		{name: "gvm lookalike", goos: "linux", root: "/home/u/.gvmrc/go"},
		{name: "goenv lookalike", goos: "linux", root: "/home/u/.goenvs/go"},
		{name: "go directory is not goup", goos: "linux", root: "/home/u/.go/tools/go"},
		{name: "sdk without go prefix", goos: "linux", root: "/home/u/sdk/node", home: "/home/u"},
		{name: "sdk outside home", goos: "linux", root: "/opt/sdk/go1.27.5", home: "/home/u"},
		{name: "snapshots is not snap", goos: "linux", root: "/snapshots/go"},
		{name: "snap in a home directory", goos: "linux", root: "/home/u/snap/go"},
		{name: "snap bin other binary", goos: "linux", root: "/snap/bin/gofmt-tools"},
		{name: "nix lookalike", goos: "linux", root: "/nixos/store/go"},
		{name: "linuxbrew lookalike", goos: "linux", root: "/home/linuxbrew/.linuxbrew-old/go"},
		{name: "linuxbrew lookalike in the home directory", goos: "linux", root: "/home/u/.linuxbrewrc/go"},
		{name: "linuxbrew without the dot", goos: "linux", root: "/home/u/linuxbrew/go"},
		{name: "homebrewed is not homebrew", goos: "darwin", root: "/opt/homebrewed/go"},
		{name: "opt/go is not Homebrew's go", goos: "darwin", root: "/usr/local/opt/golang"},
		{name: "Cellar lookalike", goos: "darwin", root: "/usr/local/Cellar/golang"},
		{name: "versioned formula lookalike", goos: "darwin", root: "/usr/local/Cellar/golang@1.22"},
		{name: "opt/localx is not macports", goos: "darwin", root: "/opt/localx/go"},
		{name: "scoopy is not scoop", goos: "windows", root: `C:\scoopy\apps\go`},
		{name: "golang app is not go", goos: "windows", root: `C:\Users\u\scoop\apps\golang`},
		{name: "mise backup on windows", goos: "windows", root: `C:\tools\mise-backup\go`},
		{name: "chocolatey lookalike", goos: "windows", root: `C:\ProgramData\chocolatey-old\go`},
		{name: "shims directory that is not scoop's", goos: "windows", root: `C:\tools\shims\go`},
		{name: "scoop apps without the go app", goos: "windows", root: `C:\Users\u\scoop\apps\node`},
		{name: "nix directory below another path", goos: "linux", root: "/home/u/nix/store/go"},
		{name: "opt/local below another path", goos: "darwin", root: "/home/opt/local/go"},
		{name: "opt/homebrew below another path", goos: "darwin", root: "/srv/opt/homebrew/go"},
		{name: "go-prefixed directory below .go", goos: "linux", root: "/home/u/.go/gopath"},
		{name: "go directory below .go", goos: "linux", root: "/home/u/.go/go"},
		{name: "tools below .go", goos: "linux", root: "/home/u/.go/gotools"},
		{name: "sdk directory that starts with gr", goos: "linux", root: "/home/u/sdk/gradle", home: "/home/u"},
		{name: "sdk directory that starts with g", goos: "linux", root: "/home/u/sdk/gcc", home: "/home/u"},
		{name: "go extracted by hand under sdk", goos: "linux", root: "/home/u/sdk/go", home: "/home/u"},
		{name: "upper-case BIN on windows", goos: "windows", root: `C:\Go`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(tc.goos).withEnv(`ProgramData=C:\ProgramData`)
			d := f.detector()
			entry := d.target().Join(tc.root, "bin", "go")
			if tc.goos == "windows" {
				entry += ".exe"
			}
			f.withGo(entry).version(tc.root, "go1.27.5\n").withHome(tc.home)
			got, err := d.Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			if got.Mode != ModeArchive || got.ManagerName != "" {
				t.Errorf("Mode = %q, manager = %q; want archive without a manager", got.Mode, got.ManagerName)
			}
			if got.GOROOT != tc.root {
				t.Errorf("GOROOT = %q, want %q", got.GOROOT, tc.root)
			}
		})
	}
}

func TestDetectNotInstalled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sys      *fakeSystem
		goroot   string
		mode     Mode
		warnings []WarningCode
	}{
		{name: "linux", sys: newFake("linux"), goroot: "/usr/local/go", mode: ModeArchive},
		{name: "macOS", sys: newFake("darwin"), goroot: "/usr/local/go", mode: ModeInstaller},
		{name: "windows", sys: newFake("windows").withEnv(`ProgramFiles=C:\Program Files`), goroot: `C:\Program Files\Go`, mode: ModeInstaller},
		{name: "windows with a relocated ProgramFiles", sys: newFake("windows").withEnv(`PROGRAMFILES=D:\Apps`), goroot: `D:\Apps\Go`, mode: ModeInstaller},
		{name: "windows without ProgramFiles", sys: newFake("windows"), goroot: `C:\Program Files\Go`, mode: ModeInstaller},
		{
			name:   "default directory without a VERSION file is not a Go root",
			sys:    newFake("linux").exists("/usr/local/go", "/usr/local/go/bin/go"),
			goroot: "/usr/local/go", mode: ModeArchive,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			if got.Installed || got.Mode != ModeNotInstalled || got.GoBinary != "" || got.GOROOT != "" || got.Version != "" {
				t.Errorf("got %+v, want a result with nothing installed", got)
			}
			if got.DefaultGOROOT != tc.goroot {
				t.Errorf("DefaultGOROOT = %q, want %q", got.DefaultGOROOT, tc.goroot)
			}
			if got.DefaultMode != tc.mode {
				t.Errorf("DefaultMode = %q, want %q", got.DefaultMode, tc.mode)
			}
			if calls := tc.sys.callStrings(); len(calls) != 0 {
				t.Errorf("commands run = %q, want none", calls)
			}
		})
	}
}

func TestDetectDefaultLocationOffPath(t *testing.T) {
	t.Parallel()

	const macPkgQuery = "pkgutil --pkg-info org.golang.go"
	tests := []struct {
		name  string
		sys   *fakeSystem
		bin   string
		root  string
		mode  Mode
		calls []string
	}{
		{
			name: "linux", bin: "/usr/local/go/bin/go", root: "/usr/local/go", mode: ModeArchive,
			sys:   newFake("linux").version("/usr/local/go", "go1.27.5\n").exists("/usr/local/go/bin/go"),
			calls: linuxQueries("/usr/local/go/bin/go"),
		},
		{
			name: "macOS pkg that is not on PATH", bin: "/usr/local/go/bin/go", root: "/usr/local/go", mode: ModeInstaller,
			sys:   newFake("darwin").version("/usr/local/go", "go1.27.5\n").exists("/usr/local/go/bin/go").cmd(macPkgQuery, ""),
			calls: []string{macPkgQuery},
		},
		{
			name: "windows msi that is not on PATH", bin: `C:\Program Files\Go\bin\go.exe`, root: `C:\Program Files\Go`, mode: ModeInstaller,
			sys: func() *fakeSystem {
				f := newFake("windows").withEnv(`ProgramFiles=C:\Program Files`).version(`C:\Program Files\Go`, "go1.27.5\n").exists(`C:\Program Files\Go\bin\go.exe`)
				f.msi["{22ea7650-4ac6-4001-bf29-f4b8775db1c0}"] = []string{`C:\Program Files\Go\`}
				return f
			}(),
		},
		{
			name: "root with a VERSION file but no binary", bin: "", root: "/usr/local/go", mode: ModeArchive,
			sys:   newFake("linux").version("/usr/local/go", "go1.27.5\n"),
			calls: linuxQueries("/usr/local/go"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			checkResult(t, got, tc.sys, want{
				installed: true, mode: tc.mode, goBinary: tc.bin, goroot: tc.root,
				version: "go1.27.5", calls: tc.calls,
			})
		})
	}
}

func TestDetectVersionAndGOROOTFallbacks(t *testing.T) {
	t.Parallel()

	const (
		bin     = "/usr/local/go/bin/go"
		verCmd  = bin + " version"
		envCmd  = bin + " env GOROOT"
		stray   = "/opt/tools/go"
		strayEn = stray + " env GOROOT"
	)
	queries := linuxQueries(bin)
	// withoutVERSION is the layout of a tree that has no VERSION file: go is
	// asked for its GOROOT, and it names the same tree.
	withoutVERSION := slices.Concat(queries, []string{envCmd})
	reported := func(f *fakeSystem) *fakeSystem { return f.cmd(envCmd, "/usr/local/go\n") }

	tests := []struct {
		name string
		sys  *fakeSystem
		want want
	}{
		{
			name: "only the first line of VERSION is used",
			sys:  newFake("linux").withGo(bin).version("/usr/local/go", "go1.27.5\r\ntime 2026-12-01T00:00:00Z\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "go1.27.5", calls: queries},
		},
		{
			name: "devel build keeps its whole VERSION line",
			sys:  newFake("linux").withGo(bin).version("/usr/local/go", "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000", calls: queries},
		},
		{
			name: "go version replaces a missing VERSION file",
			sys:  reported(newFake("linux").withGo(bin).cmd(verCmd, "go version go1.27.5 linux/amd64\n")),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "go1.27.5", calls: append(slices.Clone(withoutVERSION), verCmd), warnings: []WarningCode{WarnNoVersionFile}},
		},
		{
			name: "go version drops experiments",
			sys:  reported(newFake("linux").withGo(bin).cmd(verCmd, "go version go1.27.5 X:nojsonv2 linux/amd64\n")),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "go1.27.5", calls: append(slices.Clone(withoutVERSION), verCmd), warnings: []WarningCode{WarnNoVersionFile}},
		},
		{
			name: "go version of a devel build",
			sys:  reported(newFake("linux").withGo(bin).cmd(verCmd, "go version devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000 linux/amd64\n")),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000", calls: append(slices.Clone(withoutVERSION), verCmd), warnings: []WarningCode{WarnNoVersionFile}},
		},
		{
			name: "unreadable version is reported",
			sys:  reported(newFake("linux").withGo(bin).cmd(verCmd, "unexpected output\n")),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "", calls: append(slices.Clone(withoutVERSION), verCmd), warnings: []WarningCode{WarnVersionUnreadable, WarnNoVersionFile}},
		},
		{
			name: "empty VERSION file falls back to go version",
			sys:  reported(newFake("linux").withGo(bin).version("/usr/local/go", "\n").cmd(verCmd, "go version go1.27.5 linux/amd64\n")),
			want: want{installed: true, mode: ModeArchive, goBinary: bin, goroot: "/usr/local/go", version: "go1.27.5", calls: append(slices.Clone(withoutVERSION), verCmd), warnings: []WarningCode{WarnNoVersionFile}},
		},
		{
			name: "binary outside a bin directory asks go for GOROOT",
			sys:  newFake("linux").withGo(stray).version("/usr/local/go", "go1.27.5\n").cmd(strayEn, "/usr/local/go\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: stray, goroot: "/usr/local/go", version: "go1.27.5", calls: slices.Concat(linuxQueries(stray), []string{strayEn}, linuxQueries("/usr/local/go"))},
		},
		{
			name: "unresolvable GOROOT is left empty instead of guessed",
			sys:  newFake("linux").withGo(stray).cmd(stray+" version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: stray, goroot: "", version: "go1.27.5", calls: append(linuxQueries(stray), strayEn, stray+" version"), warnings: []WarningCode{WarnGOROOTUnresolved}},
		},
		{
			name: "managed install without VERSION does not warn",
			sys:  newFake("linux").withGo("/home/u/.asdf/shims/go").cmd("/home/u/.asdf/shims/go env GOROOT", "/opt/goroot\n").cmd("/home/u/.asdf/shims/go version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", goBinary: "/home/u/.asdf/shims/go", goroot: "/opt/goroot", version: "go1.27.5", calls: []string{"/home/u/.asdf/shims/go env GOROOT", "/home/u/.asdf/shims/go version"}},
		},
		{
			name: "managed install whose go env fails",
			sys:  newFake("linux").withGo("/home/u/.asdf/shims/go").cmd("/home/u/.asdf/shims/go version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", goBinary: "/home/u/.asdf/shims/go", goroot: "", version: "go1.27.5", calls: []string{"/home/u/.asdf/shims/go env GOROOT", "/home/u/.asdf/shims/go version"}, warnings: []WarningCode{WarnGOROOTUnresolved}},
		},
		{
			name: "managed install with an empty go env answer",
			sys:  newFake("linux").withGo("/home/u/.asdf/shims/go").cmd("/home/u/.asdf/shims/go env GOROOT", "\n").cmd("/home/u/.asdf/shims/go version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", goBinary: "/home/u/.asdf/shims/go", goroot: "", version: "go1.27.5", calls: []string{"/home/u/.asdf/shims/go env GOROOT", "/home/u/.asdf/shims/go version"}, warnings: []WarningCode{WarnGOROOTUnresolved}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			checkResult(t, got, tc.sys, tc.want)
		})
	}
}

func TestDetectGOROOTEnvironmentConflict(t *testing.T) {
	t.Parallel()

	const bin = "/usr/local/go/bin/go"
	archive := func(goos, bin, root string) *fakeSystem {
		return newFake(goos).withGo(bin).version(root, "go1.27.5\n")
	}

	tests := []struct {
		name     string
		sys      *fakeSystem
		warnings []WarningCode
		detail   string
	}{
		{name: "different GOROOT", sys: archive("linux", bin, "/usr/local/go").withEnv("GOROOT=/other/go"), warnings: []WarningCode{WarnGOROOTEnvConflict}, detail: "/other/go"},
		{name: "same GOROOT", sys: archive("linux", bin, "/usr/local/go").withEnv("GOROOT=/usr/local/go")},
		{name: "same GOROOT with a trailing slash", sys: archive("linux", bin, "/usr/local/go").withEnv("GOROOT=/usr/local/go/")},
		{name: "same GOROOT through a symlink", sys: archive("linux", bin, "/usr/local/go").withEnv("GOROOT=/usr/local/current").link("/usr/local/current", "/usr/local/go")},
		{name: "empty GOROOT", sys: archive("linux", bin, "/usr/local/go").withEnv("GOROOT=")},
		{name: "case differences are significant on linux", sys: archive("linux", bin, "/usr/local/go").withEnv("GOROOT=/usr/local/GO"), warnings: []WarningCode{WarnGOROOTEnvConflict}, detail: "/usr/local/GO"},
		{name: "case differences are ignored on windows", sys: archive("windows", `C:\Go\bin\go.exe`, `C:\Go`).withEnv(`Goroot=c:\go\`)},
		{name: "different GOROOT on windows", sys: archive("windows", `C:\Go\bin\go.exe`, `C:\Go`).withEnv(`GOROOT=D:\Go`), warnings: []WarningCode{WarnGOROOTEnvConflict}, detail: `D:\Go`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			var codes []WarningCode
			for _, w := range got.Warnings {
				codes = append(codes, w.Code)
				if w.Code == WarnGOROOTEnvConflict && w.Detail != tc.detail {
					t.Errorf("warning detail = %q, want %q", w.Detail, tc.detail)
				}
			}
			if !slices.Equal(codes, tc.warnings) {
				t.Errorf("warnings = %v, want %v", codes, tc.warnings)
			}
		})
	}
}

func TestGoCommandsRunWithLocalToolchainAndNoGOROOT(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		env  []string
		bin  string
		root string
		keep []string
	}{
		{
			name: "linux", goos: "linux", bin: "/home/u/.asdf/shims/go", root: "/opt/goroot",
			env:  []string{"PATH=/usr/bin", "GOROOT=/stale", "GOTOOLCHAIN=auto", "HOME=/home/u", "GOROOTX=keep"},
			keep: []string{"PATH=/usr/bin", "HOME=/home/u", "GOROOTX=keep"},
		},
		{
			name: "windows environment names are case-insensitive", goos: "windows", bin: `C:\Users\u\scoop\apps\go\current\bin\go.exe`, root: `C:\opt\goroot`,
			env:  []string{`Path=C:\Windows`, `GoRoot=C:\stale`, `gotoolchain=go1.30`, `USERPROFILE=C:\Users\u`},
			keep: []string{`Path=C:\Windows`, `USERPROFILE=C:\Users\u`},
		},
		{
			name: "linux names are case-sensitive", goos: "linux", bin: "/home/u/.asdf/shims/go", root: "/opt/goroot",
			env:  []string{"goroot=lowercase-is-a-different-variable", "GOROOT=/stale"},
			keep: []string{"goroot=lowercase-is-a-different-variable"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(tc.goos).withGo(tc.bin).cmd(tc.bin+" env GOROOT", tc.root)
			f.env = tc.env
			if _, err := f.detector().Detect(t.Context()); err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			if len(f.calls) == 0 {
				t.Fatal("no command was run")
			}
			for _, c := range f.calls {
				if c.name != tc.bin {
					continue
				}
				if n := slices.Index(c.env, "GOTOOLCHAIN=local"); n < 0 || slices.Index(c.env[n+1:], "GOTOOLCHAIN=local") >= 0 {
					t.Errorf("%s: env = %q, want GOTOOLCHAIN=local exactly once", c, c.env)
				}
				for _, kv := range c.env {
					name, _, _ := strings.Cut(kv, "=")
					if (tc.goos == "windows" && strings.EqualFold(name, "GOROOT")) || name == "GOROOT" {
						t.Errorf("%s: env contains %q, want GOROOT removed", c, kv)
					}
					if strings.EqualFold(name, "GOTOOLCHAIN") && kv != "GOTOOLCHAIN=local" {
						t.Errorf("%s: env contains %q, want only GOTOOLCHAIN=local", c, kv)
					}
				}
				for _, kv := range tc.keep {
					if !slices.Contains(c.env, kv) {
						t.Errorf("%s: env lost %q", c, kv)
					}
				}
			}
		})
	}
}

func TestEveryCommandIsBounded(t *testing.T) {
	t.Parallel()

	// A stray binary outside bin/ makes Detect run ownership queries, go env
	// GOROOT and go version.
	f := newFake("linux").withGo("/opt/tools/go")
	if _, err := f.detector().Detect(t.Context()); err != nil {
		t.Fatalf("Detect failed: %v", err)
	}
	if len(f.calls) < 3 {
		t.Fatalf("commands run = %q, want ownership queries, go env and go version", f.callStrings())
	}
	for _, c := range f.calls {
		if c.deadline <= 0 || c.deadline > commandTimeout {
			t.Errorf("%s: time left = %v, want within (0, %v]", c, c.deadline, commandTimeout)
		}
	}
}

func TestDetectDoesNotPassTheEnvironmentToOwnershipQueries(t *testing.T) {
	t.Parallel()

	f := newFake("linux").withGo("/usr/local/go/bin/go").version("/usr/local/go", "go1.27.5\n").withEnv("GOROOT=/x", "GOTOOLCHAIN=auto")
	if _, err := f.detector().Detect(t.Context()); err != nil {
		t.Fatalf("Detect failed: %v", err)
	}
	for _, c := range f.calls {
		if c.env != nil {
			t.Errorf("%s: env = %q, want the inherited environment (nil)", c, c.env)
		}
	}
}

func TestDetectReportsCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	tests := []struct {
		name string
		sys  *fakeSystem
	}{
		{name: "installed", sys: newFake("linux").withGo("/usr/local/go/bin/go").version("/usr/local/go", "go1.27.5\n")},
		{name: "not installed", sys: newFake("linux")},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tc.sys.detector().Detect(ctx); !errors.Is(err, context.Canceled) {
				t.Errorf("Detect error = %v, want %v", err, context.Canceled)
			}
		})
	}
	if _, err := newFake("linux").detector().Owner(ctx, "/usr/local/go"); !errors.Is(err, context.Canceled) {
		t.Errorf("Owner error = %v, want %v", err, context.Canceled)
	}
	if _, err := newFake("linux").detector().Inspect(ctx, "/opt/go"); !errors.Is(err, context.Canceled) {
		t.Errorf("Inspect error = %v, want %v", err, context.Canceled)
	}
}

func TestInspect(t *testing.T) {
	t.Parallel()

	const asdfRoot = "/home/u/.asdf/installs/golang/1.27.5/go"
	msiCode := msiUpgradeCodes[0]

	tests := []struct {
		name   string
		sys    *fakeSystem
		goroot string
		want   want
	}{
		{
			name: "archive", sys: newFake("linux").version("/opt/go", "go1.27.0\ntime 2026-01-01\n").exists("/opt/go/bin/go"), goroot: "/opt/go",
			want: want{installed: true, mode: ModeArchive, goBinary: "/opt/go/bin/go", goroot: "/opt/go", version: "go1.27.0", calls: linuxQueries("/opt/go/bin/go")},
		},
		{
			// The package databases are asked about the go binary, the file a package installs.
			name: "archive whose go binary is a link", sys: newFake("linux").version("/opt/go", "go1.27.0\n").link("/opt/go/bin/go", "/srv/go/bin/go"), goroot: "/opt/go",
			want: want{installed: true, mode: ModeArchive, goBinary: "/opt/go/bin/go", goroot: "/opt/go", version: "go1.27.0", calls: linuxQueries("/srv/go/bin/go")},
		},
		{
			name: "apt package", sys: newFake("linux").version("/usr/lib/go-1.22", "go1.22.2\n").exists("/usr/lib/go-1.22/bin/go").
				cmd("dpkg -S /usr/lib/go-1.22/bin/go", "golang-1.22-go: /usr/lib/go-1.22/bin/go\n"), goroot: "/usr/lib/go-1.22",
			want: want{installed: true, mode: ModeManaged, manager: "apt", cmd: "sudo apt update && sudo apt install --only-upgrade golang-go",
				goBinary: "/usr/lib/go-1.22/bin/go", goroot: "/usr/lib/go-1.22", version: "go1.22.2", calls: []string{"dpkg -S /usr/lib/go-1.22/bin/go"}},
		},
		{
			// Nothing asks the package databases about a tree without a go binary.
			name: "archive without a go binary", sys: newFake("linux").version("/opt/go", "go1.27.0\n"), goroot: "/opt/go",
			want: want{installed: true, mode: ModeArchive, goroot: "/opt/go", version: "go1.27.0"},
		},
		{
			name: "absent or not a Go root", sys: newFake("linux"), goroot: "/opt/go",
			want: want{mode: ModeNotInstalled, goroot: "/opt/go"},
		},
		{
			// A tree without a VERSION file is not a Go installation, whatever it holds.
			name: "go binary without a VERSION file", sys: newFake("linux").exists("/opt/go/bin/go"), goroot: "/opt/go",
			want: want{mode: ModeNotInstalled, goroot: "/opt/go"},
		},
		{
			// dpkg -S /opt names base-files, which owns the directory and not what it holds.
			name: "system directory that apt owns", sys: newFake("linux").cmd("dpkg -S /opt", "base-files: /opt\n"), goroot: "/opt",
			want: want{mode: ModeNotInstalled, goroot: "/opt"},
		},
		{
			name: "system directory that rpm owns", sys: newFake("linux").cmd("rpm -qf /usr/local", "filesystem-3.18-8.fc40.x86_64\n"), goroot: "/usr/local",
			want: want{mode: ModeNotInstalled, goroot: "/usr/local"},
		},
		{
			name: "system directory that pacman owns", sys: newFake("linux").cmd("pacman -Qo /home", "/home/ is owned by filesystem 2024.04.07-1\n"), goroot: "/home",
			want: want{mode: ModeNotInstalled, goroot: "/home"},
		},
		{
			// /usr/bin/go belongs to a package, but /usr is not a Go installation.
			name: "system directory holding a packaged go", sys: newFake("linux").exists("/usr/bin/go").cmd("dpkg -S /usr/bin/go", "golang-go: /usr/bin/go\n"), goroot: "/usr",
			want: want{mode: ModeNotInstalled, goroot: "/usr"},
		},
		{
			name: "relative path", sys: func() *fakeSystem {
				f := newFake("linux").version("/home/u/go", "go1.27.0\n")
				f.cwd = "/home/u"
				return f
			}(), goroot: "go",
			want: want{installed: true, mode: ModeArchive, goroot: "/home/u/go", version: "go1.27.0"},
		},
		{
			name: "relative path in a manager's tree", sys: func() *fakeSystem {
				f := newFake("linux").version(asdfRoot, "go1.27.5\n")
				f.cwd = "/home/u/.asdf/installs/golang/1.27.5"
				return f
			}(), goroot: "go",
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", goroot: asdfRoot, version: "go1.27.5"},
		},
		{
			name: "relative path to the macOS package", sys: func() *fakeSystem {
				f := newFake("darwin").version("/usr/local/go", "go1.27.0\n").cmd("pkgutil --pkg-info org.golang.go", "package-id: org.golang.go\n")
				f.cwd = "/usr/local"
				return f
			}(), goroot: "go",
			want: want{installed: true, mode: ModeInstaller, goroot: "/usr/local/go", version: "go1.27.0", calls: []string{"pkgutil --pkg-info org.golang.go"}},
		},
		{
			name: "managed", sys: newFake("linux").version(asdfRoot, "go1.27.5\n").exists(asdfRoot + "/bin/go"), goroot: asdfRoot,
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", goBinary: asdfRoot + "/bin/go", goroot: asdfRoot, version: "go1.27.5"},
		},
		{
			// The guard applies to a managed tree whatever it holds.
			name: "managed and empty", sys: newFake("linux"), goroot: asdfRoot,
			want: want{mode: ModeManaged, manager: "asdf", cmd: "asdf install golang 1.27.5 && asdf set -u golang 1.27.5", goroot: asdfRoot},
		},
		{
			name: "ownership query failed", goroot: "/opt/go",
			sys: newFake("linux").cmdErr("rpm -qf /opt/go/bin/go", errors.New("rpm: database locked")).version("/opt/go", "go1.27.0\n").exists("/opt/go/bin/go"),
			want: want{installed: true, mode: ModeArchive, goBinary: "/opt/go/bin/go", goroot: "/opt/go", version: "go1.27.0", warnings: []WarningCode{WarnOwnershipQueryFailed},
				calls: linuxQueries("/opt/go/bin/go")},
		},
		{
			name: "macOS package", sys: newFake("darwin").version("/usr/local/go", "go1.27.0\n").cmd("pkgutil --pkg-info org.golang.go", "package-id: org.golang.go\n"), goroot: "/usr/local/go",
			want: want{installed: true, mode: ModeInstaller, goroot: "/usr/local/go", version: "go1.27.0", calls: []string{"pkgutil --pkg-info org.golang.go"}},
		},
		{
			name: "macOS archive where the package goes", sys: newFake("darwin").version("/usr/local/go", "go1.27.0\n"), goroot: "/usr/local/go",
			want: want{installed: true, mode: ModeArchive, goroot: "/usr/local/go", version: "go1.27.0", calls: []string{"pkgutil --pkg-info org.golang.go"}},
		},
		{
			name: "absent macOS package location", sys: newFake("darwin"), goroot: "/usr/local/go",
			want: want{mode: ModeNotInstalled, goroot: "/usr/local/go"},
		},
		{
			name: "Windows MSI", goroot: `C:\Program Files\Go`,
			sys: func() *fakeSystem {
				f := newFake("windows").version(`C:\Program Files\Go`, "go1.27.0\n").exists(`C:\Program Files\Go\bin\go.exe`)
				f.msi[msiCode] = []string{`C:\Program Files\Go\`}
				return f
			}(),
			want: want{installed: true, mode: ModeInstaller, goBinary: `C:\Program Files\Go\bin\go.exe`, goroot: `C:\Program Files\Go`, version: "go1.27.0"},
		},
		{
			name: "Windows archive", goroot: `C:\go`,
			sys: func() *fakeSystem {
				f := newFake("windows").version(`C:\go`, "go1.27.0\n")
				f.msiErr = errors.New("access denied")
				return f
			}(),
			want: want{installed: true, mode: ModeArchive, goroot: `C:\go`, version: "go1.27.0", warnings: []WarningCode{WarnInstallerQueryFailed}},
		},
		{
			// Chocolatey's golang package runs the official .msi, which installs Go in its own
			// location.
			name: "Chocolatey's Go", goroot: `C:\Program Files\Go`,
			sys:  newFake("windows").withEnv(`ProgramData=C:\ProgramData`).exists(`C:\ProgramData\chocolatey\lib\golang`).version(`C:\Program Files\Go`, "go1.27.0\n"),
			want: want{installed: true, mode: ModeManaged, manager: "chocolatey", cmd: "choco upgrade golang", goroot: `C:\Program Files\Go`, version: "go1.27.0"},
		},
		{
			name: "archive while Chocolatey's package is installed", goroot: `C:\go`,
			sys:  newFake("windows").withEnv(`ProgramData=C:\ProgramData`).exists(`C:\ProgramData\chocolatey\lib\golang`).version(`C:\go`, "go1.27.0\n"),
			want: want{installed: true, mode: ModeArchive, goroot: `C:\go`, version: "go1.27.0"},
		},
		{
			name: "Go in Chocolatey's directory", goroot: `C:\ProgramData\chocolatey\lib\golang\tools\go`,
			sys:  newFake("windows").withEnv(`ProgramData=C:\ProgramData`),
			want: want{mode: ModeManaged, manager: "chocolatey", cmd: "choco upgrade golang", goroot: `C:\ProgramData\chocolatey\lib\golang\tools\go`},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Inspect(t.Context(), tc.goroot)
			if err != nil {
				t.Fatalf("Inspect failed: %v", err)
			}
			checkResult(t, got, tc.sys, tc.want)
			if got.DefaultGOROOT == "" || got.DefaultMode == "" {
				t.Errorf("Default = (%q, %q), want the platform's", got.DefaultGOROOT, got.DefaultMode)
			}
		})
	}

	f := newFake("linux")
	f.absErr = errors.New("getwd: no such file or directory")
	if _, err := f.detector().Inspect(t.Context(), "go"); err == nil || !strings.Contains(err.Error(), "getwd") {
		t.Errorf("Inspect error = %v, want the error making the path absolute", err)
	}
}

func TestOwner(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		sys     *fakeSystem
		path    string
		manager string
		calls   []string
	}{
		{name: "version manager directory", sys: newFake("linux"), path: "/home/u/.asdf/installs/golang/1.27.5/go", manager: "asdf"},
		{name: "symlinked goroot", sys: newFake("linux").link("/opt/go", "/nix/store/abc-go/share/go"), path: "/opt/go", manager: "nix"},
		{name: "package owned directory", sys: newFake("linux").cmd("dpkg -S /usr/lib/go-1.22", "golang-1.22-go: /usr/lib/go-1.22\n"), path: "/usr/lib/go-1.22", manager: "apt", calls: []string{"dpkg -S /usr/lib/go-1.22"}},
		{name: "unowned directory", sys: newFake("linux"), path: "/opt/go", calls: linuxQueries("/opt/go")},
		{name: "macOS has no linux package queries", sys: newFake("darwin"), path: "/opt/go"},
		{name: "windows path", sys: newFake("windows"), path: `C:\Users\u\scoop\apps\go\current`, manager: "scoop"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Owner(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Owner failed: %v", err)
			}
			if got.Owned != (tc.manager != "") || got.Manager.Name != tc.manager {
				t.Errorf("Owner = (%q, %v), want %q", got.Manager.Name, got.Owned, tc.manager)
			}
			if calls := tc.sys.callStrings(); !slices.Equal(calls, tc.calls) {
				t.Errorf("commands run = %q, want %q", calls, tc.calls)
			}
		})
	}
}

func TestSuggestedUpgradeCmd(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		manager Manager
		target  string
		want    string
	}{
		{name: "prefixed version", manager: mgrMise, target: "go1.28rc1", want: "mise use -g go@1.28rc1"},
		{name: "bare version", manager: mgrMise, target: "1.27.5", want: "mise use -g go@1.27.5"},
		{name: "go prefix kept where the tool wants it", manager: mgrGvm, target: "go1.27.5", want: "gvm install go1.27.5 && gvm use go1.27.5 --default"},
		{name: "no target keeps the placeholder", manager: mgrGoenv, target: "", want: "goenv install <version> && goenv global <version>"},
		{name: "version-independent command", manager: mgrBrew, target: "go1.27.5", want: "brew upgrade go"},
		{name: "manager without a command", manager: mgrNix, target: "go1.27.5", want: ""},
		{name: "zero manager", manager: Manager{}, target: "go1.27.5", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.manager.SuggestedUpgradeCmd(tc.target); got != tc.want {
				t.Errorf("SuggestedUpgradeCmd(%q) = %q, want %q", tc.target, got, tc.want)
			}
		})
	}
}

func TestMSIUpgradeCodes(t *testing.T) {
	t.Parallel()

	// Verified against golang/build, internal/installer/windowsmsi: the
	// installer.wxs template defines these codes for amd64 and arm64.
	want := []string{"{22ea7650-4ac6-4001-bf29-f4b8775db1c0}", "{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}"}
	if !slices.Equal(msiUpgradeCodes, want) {
		t.Errorf("msiUpgradeCodes = %v, want %v", msiUpgradeCodes, want)
	}
}

func TestMSIInstallLocation(t *testing.T) {
	t.Parallel()

	const amd64, arm64 = "{22ea7650-4ac6-4001-bf29-f4b8775db1c0}", "{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}"
	failed := errors.New("MsiEnumRelatedProductsW: access denied")
	tests := []struct {
		name, arch string
		msi        map[string][]string
		msiErr     error
		want, err  string
	}{
		{name: "amd64", arch: "amd64", msi: map[string][]string{amd64: {`D:\Tools\Go\`}, arm64: {`C:\Program Files\Go\`}}, want: `D:\Tools\Go`},
		{name: "arm64", arch: "arm64", msi: map[string][]string{amd64: {`D:\Tools\Go\`}, arm64: {`C:\Program Files\Go\`}}, want: `C:\Program Files\Go`},
		{name: "location without a separator at the end", arch: "amd64", msi: map[string][]string{amd64: {`C:\Go`}}, want: `C:\Go`},
		{name: "drive root", arch: "amd64", msi: map[string][]string{amd64: {`E:\`}}, want: `E:\`},
		{name: "product without a location first", arch: "amd64", msi: map[string][]string{amd64: {"", `C:\Go\`}}, want: `C:\Go`},
		{name: "no product", arch: "amd64", msi: map[string][]string{arm64: {`C:\Go\`}}},
		{name: "products without a location", arch: "amd64", msi: map[string][]string{amd64: {""}}},
		{name: "failed query", arch: "amd64", msiErr: failed, err: failed.Error()},
		{name: "architecture without an official .msi code", arch: "386", msi: map[string][]string{amd64: {`C:\Go\`}}, err: `no UpgradeCode of the official Go installer for "386"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake("windows")
			f.msi, f.msiErr = tc.msi, tc.msiErr
			got, err := f.detector().MSIInstallLocation(tc.arch)
			if got != tc.want || (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Errorf("MSIInstallLocation(%q) = %q, %v; want %q, %q", tc.arch, got, err, tc.want, tc.err)
			}
		})
	}
}

// TestDetectGOROOTValidation covers a go that is not what its location
// suggests: a wrapper script, a binary copied out of its tree, or a binary
// whose layout says nothing about GOROOT. The layout is trusted only when it
// leads to a tree with a VERSION file; otherwise go is asked, and the answer is
// checked against the detection matrix like the PATH entry.
func TestDetectGOROOTValidation(t *testing.T) {
	t.Parallel()

	const (
		asdfRoot = "/home/u/.asdf/installs/golang/1.27.5/go"
		pkgRoot  = "/usr/lib/go-1.22"
		asdfCmd  = "asdf install golang 1.27.5 && asdf set -u golang 1.27.5"
	)

	tests := []struct {
		name string
		sys  *fakeSystem
		want want
	}{
		{
			name: "script in a bin directory that runs an asdf shim",
			sys:  newFake("linux").withGo("/home/u/bin/go").cmd("/home/u/bin/go env GOROOT", asdfRoot+"\n").version(asdfRoot, "go1.27.5\n"),
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: asdfCmd, goBinary: "/home/u/bin/go", goroot: asdfRoot, version: "go1.27.5",
				calls: append(linuxQueries("/home/u/bin/go"), "/home/u/bin/go env GOROOT")},
		},
		{
			name: "script outside a bin directory that runs an asdf shim",
			sys:  newFake("linux").withGo("/home/u/tools/go").cmd("/home/u/tools/go env GOROOT", asdfRoot+"\n").version(asdfRoot, "go1.27.5\n"),
			want: want{installed: true, mode: ModeManaged, manager: "asdf", cmd: asdfCmd, goBinary: "/home/u/tools/go", goroot: asdfRoot, version: "go1.27.5",
				calls: append(linuxQueries("/home/u/tools/go"), "/home/u/tools/go env GOROOT")},
		},
		{
			name: "wrapper around a package-owned GOROOT",
			sys: newFake("linux").withGo("/usr/local/bin/go").cmd("/usr/local/bin/go env GOROOT", pkgRoot+"\n").version(pkgRoot, "go1.22.2\n").
				cmd("dpkg -S "+pkgRoot, "golang-1.22-go: "+pkgRoot),
			want: want{installed: true, mode: ModeManaged, manager: "apt", cmd: "sudo apt update && sudo apt install --only-upgrade golang-go", goBinary: "/usr/local/bin/go", goroot: pkgRoot, version: "go1.22.2",
				calls: append(linuxQueries("/usr/local/bin/go"), "/usr/local/bin/go env GOROOT", "dpkg -S "+pkgRoot)},
		},
		{
			name: "binary copied out of its tree whose go env names a real GOROOT",
			sys:  newFake("linux").withGo("/x/usr/local/bin/go").cmd("/x/usr/local/bin/go env GOROOT", "/usr/local/go\n").version("/usr/local/go", "go1.27.5\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: "/x/usr/local/bin/go", goroot: "/usr/local/go", version: "go1.27.5",
				calls: slices.Concat(linuxQueries("/x/usr/local/bin/go"), []string{"/x/usr/local/bin/go env GOROOT"}, linuxQueries("/usr/local/go"))},
		},
		{
			name: "binary copied out of its tree whose go env fails leaves GOROOT empty",
			sys:  newFake("linux").withGo("/x/usr/local/bin/go").cmd("/x/usr/local/bin/go version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: "/x/usr/local/bin/go", goroot: "", version: "go1.27.5",
				calls:    append(linuxQueries("/x/usr/local/bin/go"), "/x/usr/local/bin/go env GOROOT", "/x/usr/local/bin/go version"),
				warnings: []WarningCode{WarnGOROOTUnresolved}},
		},
		{
			name: "layout without VERSION is confirmed by go env but still reported",
			sys:  newFake("linux").withGo("/usr/local/go/bin/go").cmd("/usr/local/go/bin/go env GOROOT", "/usr/local/go\n").cmd("/usr/local/go/bin/go version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: "/usr/local/go/bin/go", goroot: "/usr/local/go", version: "go1.27.5",
				calls:    append(linuxQueries("/usr/local/go/bin/go"), "/usr/local/go/bin/go env GOROOT", "/usr/local/go/bin/go version"),
				warnings: []WarningCode{WarnNoVersionFile}},
		},
		{
			name: "go env names a tree without VERSION",
			sys:  newFake("linux").withGo("/opt/tools/go").cmd("/opt/tools/go env GOROOT", "/opt/goroot\n").cmd("/opt/tools/go version", "go version go1.27.5 linux/amd64\n"),
			want: want{installed: true, mode: ModeArchive, goBinary: "/opt/tools/go", goroot: "/opt/goroot", version: "go1.27.5",
				calls:    slices.Concat(linuxQueries("/opt/tools/go"), []string{"/opt/tools/go env GOROOT"}, linuxQueries("/opt/goroot"), []string{"/opt/tools/go version"}),
				warnings: []WarningCode{WarnNoVersionFile}},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			checkResult(t, got, tc.sys, tc.want)
		})
	}
}

func TestDetectMSIWithoutInstallLocation(t *testing.T) {
	t.Parallel()

	const (
		msiAMD64 = "{22ea7650-4ac6-4001-bf29-f4b8775db1c0}"
		msiARM64 = "{21ade9a3-3fdd-4ba6-bea6-c85abadc9488}"
		pf       = `C:\Program Files\Go`
	)
	build := func(prepare func(*fakeSystem)) *fakeSystem {
		f := newFake("windows").withGo(pf+`\bin\go.exe`).version(pf, "go1.27.5\n")
		prepare(f)
		return f
	}

	tests := []struct {
		name     string
		sys      *fakeSystem
		mode     Mode
		warnings []WarningCode
	}{
		{
			name:     "product without a location",
			sys:      build(func(f *fakeSystem) { f.msi[msiAMD64] = []string{""} }),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnInstallerLocationMissing},
		},
		{
			name:     "product without a location next to one elsewhere",
			sys:      build(func(f *fakeSystem) { f.msi[msiAMD64] = []string{"", `D:\Go`} }),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnInstallerLocationMissing},
		},
		{
			name: "a matching product settles it",
			sys: build(func(f *fakeSystem) {
				f.msi[msiAMD64] = []string{""}
				f.msi[msiARM64] = []string{pf + `\`}
			}),
			mode: ModeInstaller,
		},
		{
			name: "first query fails and the second matches",
			sys: build(func(f *fakeSystem) {
				f.msiFail[msiAMD64] = errors.New("msi.dll unavailable")
				f.msi[msiARM64] = []string{pf}
			}),
			mode: ModeInstaller,
		},
		{
			name: "first query fails and the second finds a product without a location",
			sys: build(func(f *fakeSystem) {
				f.msiFail[msiAMD64] = errors.New("msi.dll unavailable")
				f.msi[msiARM64] = []string{""}
			}),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnInstallerQueryFailed, WarnInstallerLocationMissing},
		},
		{
			name: "no product at all",
			sys:  build(func(*fakeSystem) {}),
			mode: ModeArchive,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			if got.Mode != tc.mode {
				t.Errorf("Mode = %q, want %q", got.Mode, tc.mode)
			}
			if codes := warningCodes(got.Warnings); !slices.Equal(codes, tc.warnings) {
				t.Errorf("Warnings = %v, want %v", codes, tc.warnings)
			}
		})
	}
}

// TestDetectNoVersionFileWarningIsArchiveOnly: the missing VERSION file matters
// when the tree may not be a Go root, which only the archive mode has to worry
// about; the official installers and the managers own their trees.
func TestDetectNoVersionFileWarningIsArchiveOnly(t *testing.T) {
	t.Parallel()

	pf := `C:\Program Files\Go`
	tests := []struct {
		name string
		sys  *fakeSystem
		mode Mode
	}{
		{
			name: "macOS pkg",
			sys: newFake("darwin").withGo("/usr/local/go/bin/go").cmd("/usr/local/go/bin/go env GOROOT", "/usr/local/go\n").
				cmd("/usr/local/go/bin/go version", "go version go1.27.5 darwin/arm64\n").cmd("pkgutil --pkg-info org.golang.go", "package-id: org.golang.go\n"),
			mode: ModeInstaller,
		},
		{
			name: "windows msi",
			sys: func() *fakeSystem {
				f := newFake("windows").withGo(pf+`\bin\go.exe`).cmd(pf+`\bin\go.exe env GOROOT`, pf+"\n").cmd(pf+`\bin\go.exe version`, "go version go1.27.5 windows/amd64\n")
				f.msi["{22ea7650-4ac6-4001-bf29-f4b8775db1c0}"] = []string{pf}
				return f
			}(),
			mode: ModeInstaller,
		},
		{
			name: "package manager",
			sys: newFake("linux").withGo("/home/u/.asdf/shims/go").cmd("/home/u/.asdf/shims/go env GOROOT", "/opt/goroot\n").
				cmd("/home/u/.asdf/shims/go version", "go version go1.27.5 linux/amd64\n"),
			mode: ModeManaged,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			if got.Mode != tc.mode || got.Version != "go1.27.5" || len(got.Warnings) != 0 {
				t.Errorf("got mode %q, version %q, warnings %v; want %q, go1.27.5 and no warnings", got.Mode, got.Version, got.Warnings, tc.mode)
			}
		})
	}
}

func TestDetectEnvGOROOTWithoutAResolvedGOROOT(t *testing.T) {
	t.Parallel()

	f := newFake("linux").withGo("/opt/tools/go").withEnv("GOROOT=/somewhere/else").cmd("/opt/tools/go version", "go version go1.27.5 linux/amd64\n")
	got, err := f.detector().Detect(t.Context())
	if err != nil {
		t.Fatalf("Detect failed: %v", err)
	}
	if want := []WarningCode{WarnGOROOTUnresolved}; !slices.Equal(warningCodes(got.Warnings), want) {
		t.Errorf("Warnings = %v, want %v: there is no GOROOT to conflict with", warningCodes(got.Warnings), want)
	}
}
