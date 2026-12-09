package detect

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// missingTool is what exec returns when the program is not installed.
func missingTool(name string) error {
	return &exec.Error{Name: name, Err: exec.ErrNotFound}
}

func warningCodes(ws []Warning) []WarningCode {
	var codes []WarningCode
	for _, w := range ws {
		codes = append(codes, w.Code)
	}
	return codes
}

// TestDetectOwnershipQueryOutcomes checks that a package query that fails is
// told apart from one that finds no owner: only "not found" and "tool not
// installed" mean "not managed".
func TestDetectOwnershipQueryOutcomes(t *testing.T) {
	t.Parallel()

	const bin = "/usr/lib/go-1.22/bin/go"
	queries := linuxQueries(bin)
	dpkg, rpm, pacman, apk := queries[0], queries[1], queries[2], queries[3]

	build := func(prepare func(*fakeSystem)) *fakeSystem {
		f := newFake("linux").withGo("/usr/bin/go").link("/usr/bin/go", bin).version("/usr/lib/go-1.22", "go1.22.2\n")
		prepare(f)
		return f
	}

	tests := []struct {
		name     string
		sys      *fakeSystem
		mode     Mode
		manager  string
		warnings []WarningCode
		calls    []string
	}{
		{
			name:     "dpkg database error",
			sys:      build(func(f *fakeSystem) { f.cmdErr(dpkg, exitError(2)) }),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnOwnershipQueryFailed},
			calls:    queries,
		},
		{
			name:     "dpkg timeout",
			sys:      build(func(f *fakeSystem) { f.cmdErr(dpkg, fmt.Errorf("timed out: %w", context.DeadlineExceeded)) }),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnOwnershipQueryFailed},
			calls:    queries,
		},
		{
			name:     "exit status above one is a failure",
			sys:      build(func(f *fakeSystem) { f.cmdErr(apk, exitError(127)) }),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnOwnershipQueryFailed},
			calls:    queries,
		},
		{
			name: "several tools fail",
			sys: build(func(f *fakeSystem) {
				f.cmdErr(rpm, exitError(2))
				f.cmdErr(pacman, errors.New("signal: killed"))
			}),
			mode:     ModeArchive,
			warnings: []WarningCode{WarnOwnershipQueryFailed, WarnOwnershipQueryFailed},
			calls:    queries,
		},
		{
			name: "tools that are not installed are not a failure",
			sys: build(func(f *fakeSystem) {
				f.cmdErr(dpkg, missingTool("dpkg"))
				f.cmdErr(rpm, missingTool("rpm"))
				f.cmdErr(pacman, missingTool("pacman"))
				f.cmdErr(apk, missingTool("apk"))
			}),
			mode:  ModeArchive,
			calls: queries,
		},
		{
			name:  "not found is the normal answer",
			sys:   build(func(*fakeSystem) {}),
			mode:  ModeArchive,
			calls: queries,
		},
		{
			name: "a later positive answer settles it",
			sys: build(func(f *fakeSystem) {
				f.cmdErr(dpkg, exitError(2))
				f.cmd(rpm, "golang-1.22\n")
				f.cmd("/usr/bin/go env GOROOT", "/usr/lib/go-1.22\n")
			}),
			mode:    ModeManaged,
			manager: "dnf",
			calls:   []string{dpkg, rpm, "/usr/bin/go env GOROOT"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.sys.detector().Detect(t.Context())
			if err != nil {
				t.Fatalf("Detect failed: %v", err)
			}
			if got.Mode != tc.mode || got.ManagerName != tc.manager {
				t.Errorf("Mode = %q, manager = %q; want %q and %q", got.Mode, got.ManagerName, tc.mode, tc.manager)
			}
			if codes := warningCodes(got.Warnings); !slices.Equal(codes, tc.warnings) {
				t.Errorf("Warnings = %v, want %v", codes, tc.warnings)
			}
			if calls := tc.sys.callStrings(); !slices.Equal(calls, tc.calls) {
				t.Errorf("commands run = %q, want %q", calls, tc.calls)
			}
		})
	}
}

func TestOwnershipQueryFailureDetail(t *testing.T) {
	t.Parallel()

	f := newFake("linux").cmdErr("dpkg -S /usr/lib/go-1.22", exitError(2))
	got, err := f.detector().Owner(t.Context(), "/usr/lib/go-1.22")
	if err != nil {
		t.Fatalf("Owner failed: %v", err)
	}
	if got.Owned {
		t.Errorf("Owned = true, want false")
	}
	want := []Warning{{Code: WarnOwnershipQueryFailed, Detail: "dpkg -S /usr/lib/go-1.22: exit status 2"}}
	if !slices.Equal(got.Warnings, want) {
		t.Errorf("Warnings = %+v, want %+v", got.Warnings, want)
	}
}

func TestOwnerWarningsAreDroppedWhenOwned(t *testing.T) {
	t.Parallel()

	f := newFake("linux").cmdErr("dpkg -S /opt/go", exitError(2)).cmd("pacman -Qo /opt/go", "owned")
	got, err := f.detector().Owner(t.Context(), "/opt/go")
	if err != nil {
		t.Fatalf("Owner failed: %v", err)
	}
	if !got.Owned || got.Manager.Name != "pacman" || len(got.Warnings) != 0 {
		t.Errorf("Owner = %+v, want pacman without warnings", got)
	}
}

// TestOwnerMakesPathsAbsolute: dpkg -S treats a pattern without a leading
// slash as a substring, so a relative --goroot such as "go" would match
// unrelated packages.
func TestOwnerMakesPathsAbsolute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    string
		sys     *fakeSystem
		owned   bool
		queried string
	}{
		{name: "bare name", path: "go", sys: newFake("linux"), queried: "/work/go"},
		{name: "dot segments are cleaned", path: "./tools/../go", sys: newFake("linux"), queried: "/work/go"},
		{name: "owned relative path", path: "go", sys: newFake("linux").cmd("dpkg -S /work/go", "x: /work/go"), owned: true, queried: "/work/go"},
		{name: "absolute path is kept", path: "/opt/go", sys: newFake("linux"), queried: "/opt/go"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.sys.cwd = "/work"
			got, err := tc.sys.detector().Owner(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Owner failed: %v", err)
			}
			if got.Owned != tc.owned {
				t.Errorf("Owned = %v, want %v", got.Owned, tc.owned)
			}
			for _, c := range tc.sys.calls {
				if !strings.HasSuffix(c.String(), " "+tc.queried) {
					t.Errorf("query %q does not use the absolute path %q", c, tc.queried)
				}
			}
			if len(tc.sys.calls) == 0 {
				t.Error("no ownership query was run")
			}
		})
	}
}

func TestOwnerReportsAbsFailure(t *testing.T) {
	t.Parallel()

	f := newFake("linux")
	f.absErr = errors.New("getwd failed")
	if _, err := f.detector().Owner(t.Context(), "go"); err == nil || !strings.Contains(err.Error(), "getwd failed") {
		t.Errorf("Owner error = %v, want the getwd failure", err)
	}
	if len(f.calls) != 0 {
		t.Errorf("commands run = %q, want none", f.callStrings())
	}
}

// TestRuleOrder checks that when a path matches several rules, the first in
// the matrix of docs/DESIGN.md §3.3 wins.
func TestRuleOrder(t *testing.T) {
	t.Parallel()

	programData := func(f *fakeSystem) { f.withEnv(`ProgramData=C:\ProgramData`) }
	tests := []struct {
		name    string
		goos    string
		path    string
		link    string // what path resolves to, when set
		home    string
		prepare func(*fakeSystem)
		want    string
		calls   []string
	}{
		{name: "mise before asdf", goos: "linux", path: "/home/u/.asdf/mise/shims/go", want: "mise"},
		{name: "asdf before gvm", goos: "linux", path: "/home/u/.gvm/.asdf/bin/go", want: "asdf"},
		{name: "gvm before goenv", goos: "linux", path: "/home/u/.goenv/.gvm/bin/go", want: "gvm"},
		{name: "goenv before goup", goos: "linux", path: "/home/u/.go/current/.goenv/bin/go", want: "goenv"},
		{name: "goup before golang.org/dl", goos: "linux", path: "/home/u/sdk/go1.27.5/.go/current/bin/go", home: "/home/u", want: "goup"},
		{name: "asdf before nix", goos: "linux", path: "/nix/store/abc-go/.asdf/bin/go", want: "asdf"},
		{name: "asdf before linuxbrew", goos: "linux", path: "/home/linuxbrew/.linuxbrew/.asdf/bin/go", want: "asdf"},
		{name: "golang.org/dl before nix", goos: "linux", path: "/nix/store/h/sdk/go1.27.5/bin/go", home: "/nix/store/h", want: "golang.org/dl"},
		{name: "nix before snap", goos: "linux", path: "/snap/bin/go", link: "/nix/store/abc-go/bin/go", want: "nix"},
		{name: "snap before linuxbrew", goos: "linux", path: "/snap/bin/go", link: "/home/linuxbrew/.linuxbrew/bin/go", want: "snap"},
		{
			name: "path rules before package queries (snap)", goos: "linux", path: "/snap/bin/go", want: "snap",
			prepare: func(f *fakeSystem) { f.cmd("dpkg -S /snap/bin/go", "x") },
		},
		{
			name: "path rules before package queries (linuxbrew)", goos: "linux", path: "/home/linuxbrew/.linuxbrew/bin/go", want: "brew",
			prepare: func(f *fakeSystem) { f.cmd("dpkg -S /home/linuxbrew/.linuxbrew/bin/go", "x") },
		},
		{name: "nix before homebrew on macOS", goos: "darwin", path: "/opt/homebrew/bin/go", link: "/nix/store/abc-go/bin/go", want: "nix"},
		{name: "homebrew before macports", goos: "darwin", path: "/opt/local/bin/go", link: "/opt/homebrew/Cellar/go/1.27.5/bin/go", want: "brew"},
		{name: "mise before scoop on windows", goos: "windows", path: `C:\Users\u\scoop\apps\go\mise\shims\go.exe`, want: "mise"},
		{name: "scoop before chocolatey", goos: "windows", path: `C:\ProgramData\chocolatey\lib\scoop\apps\go\bin\go.exe`, prepare: programData, want: "scoop"},
		{
			name: "scoop before a chocolatey package", goos: "windows", path: `C:\Users\u\scoop\shims\go.exe`, want: "scoop",
			prepare: func(f *fakeSystem) {
				programData(f)
				f.exists(`C:\ProgramData\chocolatey\lib\golang`)
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(tc.goos).withHome(tc.home)
			if tc.link != "" {
				f.link(tc.path, tc.link)
			}
			if tc.prepare != nil {
				tc.prepare(f)
			}
			got, err := f.detector().Owner(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Owner failed: %v", err)
			}
			if got.Manager.Name != tc.want {
				t.Errorf("owner = %q, want %q", got.Manager.Name, tc.want)
			}
			if tc.want != "" && len(f.calls) != 0 && strings.Contains(tc.name, "before package queries") {
				t.Errorf("commands run = %q, want none once a path rule matched", f.callStrings())
			}
		})
	}
}

// TestRulesApplyOnlyOnTheirOS checks the OS filter of each rule: a path that
// matches a rule of another OS owns nothing here.
func TestRulesApplyOnlyOnTheirOS(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		path string
		link string
	}{
		{name: "snap on macOS", goos: "darwin", path: "/snap/bin/go"},
		{name: "inside snap on macOS", goos: "darwin", path: "/snap/go/10000/bin/go"},
		{name: "snap on windows", goos: "windows", path: `\snap\bin\go`},
		{name: "linuxbrew on macOS", goos: "darwin", path: "/home/linuxbrew/.linuxbrew/bin/go"},
		{name: "linuxbrew on windows", goos: "windows", path: `\home\linuxbrew\.linuxbrew\bin\go.exe`},
		{name: "nix on windows", goos: "windows", path: `\nix\store\abc-go\bin\go.exe`},
		{name: "nix store on windows through a link", goos: "windows", path: `C:\tools\go.exe`, link: `\nix\store\abc-go\bin\go.exe`},
		{name: "homebrew prefix on linux", goos: "linux", path: "/opt/homebrew/bin/go"},
		{name: "homebrew Cellar on linux", goos: "linux", path: "/usr/local/Cellar/go/1.27.5/bin/go"},
		{name: "homebrew opt on linux", goos: "linux", path: "/usr/local/opt/go/bin/go"},
		{name: "homebrew versioned Cellar on linux", goos: "linux", path: "/usr/local/Cellar/go@1.22/1.22.12/bin/go"},
		{name: "homebrew versioned opt on linux", goos: "linux", path: "/usr/local/opt/go@1.22/bin/go"},
		{name: "linuxbrew in the home directory on macOS", goos: "darwin", path: "/Users/u/.linuxbrew/bin/go"},
		{name: "linuxbrew in the home directory on windows", goos: "windows", path: `C:\Users\u\.linuxbrew\bin\go.exe`},
		{name: "homebrew prefix on windows", goos: "windows", path: `\opt\homebrew\bin\go.exe`},
		{name: "macports on linux", goos: "linux", path: "/opt/local/bin/go"},
		{name: "macports on windows", goos: "windows", path: `\opt\local\bin\go.exe`},
		{name: "scoop apps on linux", goos: "linux", path: "/home/u/scoop/apps/go/current/bin/go"},
		{name: "scoop shims on linux", goos: "linux", path: "/home/u/scoop/shims/go"},
		{name: "scoop on macOS", goos: "darwin", path: "/Users/u/scoop/apps/go/current/bin/go"},
		{name: "chocolatey on linux", goos: "linux", path: "/ProgramData/chocolatey/bin/go"},
		{name: "chocolatey on macOS", goos: "darwin", path: "/ProgramData/chocolatey/bin/go"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake(tc.goos).withEnv("ProgramData=/ProgramData")
			if tc.link != "" {
				f.link(tc.path, tc.link)
			}
			got, err := f.detector().Owner(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Owner failed: %v", err)
			}
			if got.Owned {
				t.Errorf("owner = %q, want none on %s", got.Manager.Name, tc.goos)
			}
		})
	}
}

// TestHomebrewIntelBoundaries covers the Homebrew rule of macOS Intel, whose
// prefix /usr/local is shared with everything else, at its edges.
func TestHomebrewIntelBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
		want bool
	}{
		{name: "Cellar go", path: "/usr/local/Cellar/go/1.27.5/bin/go", want: true},
		{name: "Cellar versioned formula", path: "/usr/local/Cellar/go@1.22/1.22.12/bin/go", want: true},
		{name: "opt go", path: "/usr/local/opt/go/bin/go", want: true},
		{name: "opt versioned formula", path: "/usr/local/opt/go@1.22/bin/go", want: true},
		{name: "formula directory itself", path: "/usr/local/Cellar/go", want: true},
		{name: "Cellar itself", path: "/usr/local/Cellar"},
		{name: "opt itself", path: "/usr/local/opt"},
		{name: "versioned formula without a version", path: "/usr/local/Cellar/go@/1.22/bin/go"},
		{name: "another formula", path: "/usr/local/Cellar/gopls/0.20.0/bin/gopls"},
		{name: "another formula with a versioned name", path: "/usr/local/opt/golang@1.22/bin/go"},
		{name: "Cellar below another prefix", path: "/srv/usr/local/Cellar/go/1.27.5/bin/go"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := newFake("darwin").detector().Owner(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Owner failed: %v", err)
			}
			if got.Owned != tc.want || (tc.want && got.Manager.Name != "brew") {
				t.Errorf("owner = (%q, %v), want brew = %v", got.Manager.Name, got.Owned, tc.want)
			}
		})
	}
}

// TestGolangDLBoundaries covers the <home>/sdk/go* rule at its edges.
func TestGolangDLBoundaries(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		path    string
		home    string
		homeErr error
		want    string
	}{
		{name: "versioned directory", path: "/home/u/sdk/go1.27.5/bin/go", home: "/home/u", want: "golang.org/dl"},
		{name: "gotip", path: "/home/u/sdk/gotip/bin/go", home: "/home/u", want: "golang.org/dl"},
		{name: "release candidate", path: "/home/u/sdk/go1.28rc1/bin/go", home: "/home/u", want: "golang.org/dl"},
		{name: "go extracted by hand is not managed", path: "/home/u/sdk/go/bin/go", home: "/home/u"},
		{name: "go-prefixed directory that is not a version", path: "/home/u/sdk/golang/bin/go", home: "/home/u"},
		{name: "directory that merely starts with g", path: "/home/u/sdk/gcc/bin/go", home: "/home/u"},
		{name: "directory that starts with gr", path: "/home/u/sdk/gradle/bin/go", home: "/home/u"},
		{name: "directory that starts with Go", path: "/home/u/sdk/Go1.27.5/bin/go", home: "/home/u"},
		{name: "sdk itself has nothing below it", path: "/home/u/sdk", home: "/home/u"},
		{name: "sdk with a trailing slash", path: "/home/u/sdk/", home: "/home/u"},
		{name: "other user's sdk", path: "/home/v/sdk/go1.27.5/bin/go", home: "/home/u"},
		{name: "empty home does not turn /sdk into a match", path: "/sdk/go1.27.5/bin/go", home: ""},
		{name: "unknown home", path: "/home/u/sdk/go1.27.5/bin/go", homeErr: errors.New("$HOME is not defined")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFake("linux").withHome(tc.home)
			f.homeErr = tc.homeErr
			got, err := f.detector().Owner(t.Context(), tc.path)
			if err != nil {
				t.Fatalf("Owner failed: %v", err)
			}
			if got.Manager.Name != tc.want || got.Owned != (tc.want != "") {
				t.Errorf("owner = (%q, %v), want %q", got.Manager.Name, got.Owned, tc.want)
			}
		})
	}
}

func TestHasSeqAndHasPrefix(t *testing.T) {
	t.Parallel()

	segs := []string{"home", "u", ".asdf", "installs"}
	tests := []struct {
		name   string
		segs   []string
		want   []string
		seq    bool
		prefix bool
	}{
		{name: "whole path", segs: segs, want: segs, seq: true, prefix: true},
		{name: "start", segs: segs, want: []string{"home", "u"}, seq: true, prefix: true},
		{name: "middle", segs: segs, want: []string{"u", ".asdf"}, seq: true},
		{name: "end", segs: segs, want: []string{".asdf", "installs"}, seq: true},
		{name: "last segment", segs: segs, want: []string{"installs"}, seq: true},
		{name: "longer than the path", segs: segs, want: append(slices.Clone(segs), "go")},
		{name: "same length, different", segs: segs, want: []string{"home", "u", ".asdf", "shims"}},
		{name: "non-consecutive segments", segs: segs, want: []string{"home", ".asdf"}},
		{name: "substring of a segment", segs: segs, want: []string{"asdf"}},
		{name: "empty path", segs: nil, want: []string{"home"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := hasSeq(tc.segs, tc.want...); got != tc.seq {
				t.Errorf("hasSeq(%q, %q) = %v, want %v", tc.segs, tc.want, got, tc.seq)
			}
			if got := hasPrefix(tc.segs, tc.want...); got != tc.prefix {
				t.Errorf("hasPrefix(%q, %q) = %v, want %v", tc.segs, tc.want, got, tc.prefix)
			}
		})
	}
}

func TestIsGoVersionSegment(t *testing.T) {
	t.Parallel()

	tests := []struct {
		segment string
		want    bool
	}{
		{"go1.27.5", true},
		{"go1", true},
		{"go9", true},
		{"go1.28rc1", true},
		{"go", false},
		{"gopath", false},
		{"gotools", false},
		{"g1.27", false},
		{"Go1.27", false},
		{"1.27.5", false},
		{"", false},
	}
	for _, tc := range tests {
		if got := isGoVersionSegment(tc.segment); got != tc.want {
			t.Errorf("isGoVersionSegment(%q) = %v, want %v", tc.segment, got, tc.want)
		}
	}
}
