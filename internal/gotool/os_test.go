package gotool

import (
	"errors"
	"slices"
	"testing"
)

func TestPathElements(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		goos  string
		path  string
		dir   string
		base  string
		norm  string
		split []string
	}{
		{name: "unix file", goos: "linux", path: "/usr/local/go/bin/go", dir: "/usr/local/go/bin", base: "go", norm: "/usr/local/go/bin/go", split: []string{"usr", "local", "go", "bin", "go"}},
		{name: "unix trailing slash", goos: "linux", path: "/usr/local/go/", dir: "/usr/local", base: "go", norm: "/usr/local/go", split: []string{"usr", "local", "go"}},
		{name: "unix doubled trailing slash", goos: "linux", path: "/usr/local/go//", dir: "/usr/local", base: "go", norm: "/usr/local/go", split: []string{"usr", "local", "go"}},
		{name: "unix trailing slash on a directory", goos: "linux", path: "/usr/bin/", dir: "/usr", base: "bin", norm: "/usr/bin", split: []string{"usr", "bin"}},
		{name: "unix top level", goos: "linux", path: "/go", dir: "/", base: "go", norm: "/go", split: []string{"go"}},
		{name: "unix root", goos: "linux", path: "/", dir: "/", base: "", norm: "/", split: []string{}},
		{name: "unix relative name", goos: "linux", path: "go", dir: ".", base: "go", norm: "go", split: []string{"go"}},
		{name: "unix empty", goos: "linux", path: "", dir: ".", base: "", norm: ".", split: nil},
		{name: "unix keeps case", goos: "darwin", path: "/usr/local/Cellar/go", dir: "/usr/local/Cellar", base: "go", norm: "/usr/local/Cellar/go", split: []string{"usr", "local", "Cellar", "go"}},
		{name: "unix keeps case when cleaning", goos: "linux", path: "/Usr/Go", dir: "/Usr", base: "Go", norm: "/Usr/Go", split: []string{"Usr", "Go"}},
		{name: "unix dot segments", goos: "linux", path: "/usr/./local/../local/go", dir: "/usr/./local/../local", base: "go", norm: "/usr/local/go", split: []string{"usr", "local", "go"}},
		{name: "unix cleans", goos: "linux", path: "/usr/local/../go/./bin/", dir: "/usr/local/../go/.", base: "bin", norm: "/usr/go/bin", split: []string{"usr", "go", "bin"}},
		{name: "unix backslash is an ordinary character", goos: "linux", path: `/tmp/a\b/go`, dir: `/tmp/a\b`, base: "go", norm: `/tmp/a\b/go`, split: []string{"tmp", `a\b`, "go"}},
		{name: "unix keeps a backslash in a name", goos: "darwin", path: `/usr/a\go`, dir: "/usr", base: `a\go`, norm: `/usr/a\go`, split: []string{"usr", `a\go`}},
		{name: "windows file", goos: "windows", path: `C:\Program Files\Go\bin\go.exe`, dir: `C:\Program Files\Go\bin`, base: "go.exe", norm: "c:/program files/go/bin/go.exe", split: []string{"c:", "program files", "go", "bin", "go.exe"}},
		{name: "windows trailing separator", goos: "windows", path: `C:\Program Files\Go\`, dir: `C:\Program Files`, base: "Go", norm: "c:/program files/go", split: []string{"c:", "program files", "go"}},
		{name: "windows trailing backslash", goos: "windows", path: `C:\Go\bin\`, dir: `C:\Go`, base: "bin", norm: "c:/go/bin", split: []string{"c:", "go", "bin"}},
		{name: "windows doubled trailing separators", goos: "windows", path: `C:\Go\bin\/`, dir: `C:\Go`, base: "bin", norm: "c:/go/bin", split: []string{"c:", "go", "bin"}},
		{name: "windows forward slashes", goos: "windows", path: "C:/Go/bin/go.exe", dir: "C:/Go/bin", base: "go.exe", norm: "c:/go/bin/go.exe", split: []string{"c:", "go", "bin", "go.exe"}},
		{name: "windows mixed separators", goos: "windows", path: `C:/Users\U/sdk`, dir: `C:/Users\U`, base: "sdk", norm: "c:/users/u/sdk", split: []string{"c:", "users", "u", "sdk"}},
		{name: "windows mixed separators before the file", goos: "windows", path: `C:/Go\bin/go.exe`, dir: `C:/Go\bin`, base: "go.exe", norm: "c:/go/bin/go.exe", split: []string{"c:", "go", "bin", "go.exe"}},
		{name: "windows folds case and separators", goos: "windows", path: `C:\Program Files\..\GO\Bin`, dir: `C:\Program Files\..\GO`, base: "Bin", norm: "c:/go/bin", split: []string{"c:", "go", "bin"}},
		{name: "windows UNC path", goos: "windows", path: `\\server\share\Go`, dir: `\\server\share`, base: "Go", norm: "/server/share/go", split: []string{"server", "share", "go"}},
		{name: "windows without a directory", goos: "windows", path: "go.exe", dir: ".", base: "go.exe", norm: "go.exe", split: []string{"go.exe"}},
		{name: "windows rooted without a drive", goos: "windows", path: `\go.exe`, dir: `\`, base: "go.exe", norm: "/go.exe", split: []string{"go.exe"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := OS{GOOS: tc.goos}
			if got := o.Dir(tc.path); got != tc.dir {
				t.Errorf("Dir(%q) = %q, want %q", tc.path, got, tc.dir)
			}
			if got := o.Base(tc.path); got != tc.base {
				t.Errorf("Base(%q) = %q, want %q", tc.path, got, tc.base)
			}
			if got := o.Norm(tc.path); got != tc.norm {
				t.Errorf("Norm(%q) = %q, want %q", tc.path, got, tc.norm)
			}
			if got := o.Split(tc.path); !slices.Equal(got, tc.split) {
				t.Errorf("Split(%q) = %q, want %q", tc.path, got, tc.split)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		elem []string
		want string
	}{
		{name: "unix", goos: "linux", elem: []string{"/usr/local/go", "bin", "go"}, want: "/usr/local/go/bin/go"},
		{name: "unix trailing slash", goos: "linux", elem: []string{"/usr/local/go/", "VERSION"}, want: "/usr/local/go/VERSION"},
		{name: "unix trailing slashes", goos: "darwin", elem: []string{"/usr/local/go/", "bin/", "go"}, want: "/usr/local/go/bin/go"},
		{name: "unix root", goos: "linux", elem: []string{"/", "go"}, want: "/go"},
		{name: "unix keeps a backslash", goos: "linux", elem: []string{`/a\`, "b"}, want: `/a\/b`},
		{name: "windows", goos: "windows", elem: []string{`C:\Program Files`, "Go"}, want: `C:\Program Files\Go`},
		{name: "windows several elements", goos: "windows", elem: []string{`C:\Program Files\Go`, "bin", "go.exe"}, want: `C:\Program Files\Go\bin\go.exe`},
		{name: "windows trailing separator", goos: "windows", elem: []string{`C:\Program Files\`, "Go", "bin", "go.exe"}, want: `C:\Program Files\Go\bin\go.exe`},
		{name: "windows trailing separators", goos: "windows", elem: []string{`C:\Go\`, `bin/`, "go.exe"}, want: `C:\Go\bin\go.exe`},
		{name: "windows forward slashes in the root", goos: "windows", elem: []string{"C:/Go/", "bin"}, want: `C:/Go\bin`},
		{name: "windows trailing forward slash", goos: "windows", elem: []string{`C:/ProgramData/`, "chocolatey"}, want: `C:/ProgramData\chocolatey`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (OS{GOOS: tc.goos}).Join(tc.elem...); got != tc.want {
				t.Errorf("Join(%q) on %s = %q, want %q", tc.elem, tc.goos, got, tc.want)
			}
		})
	}
}

func TestIsAbs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		path string
		want bool
	}{
		{name: "unix", goos: "linux", path: "/usr/local/go", want: true},
		{name: "unix file", goos: "darwin", path: "/tmp/go.pkg", want: true},
		{name: "unix root", goos: "darwin", path: "/", want: true},
		{name: "unix relative", goos: "linux", path: "usr/local/go"},
		{name: "unix relative file", goos: "darwin", path: "tmp/go.pkg"},
		{name: "unix dot", goos: "linux", path: "./go"},
		{name: "unix empty", goos: "linux", path: ""},
		{name: "unix does not know drives", goos: "linux", path: `C:\Go`},
		{name: "unix does not know drives either on macOS", goos: "darwin", path: `C:\go.pkg`},
		{name: "unix does not know UNC", goos: "darwin", path: `\\server\share`},
		{name: "windows drive", goos: "windows", path: `C:\Program Files\Go`, want: true},
		{name: "windows drive and a file", goos: "windows", path: `C:\Temp\go.msi`, want: true},
		{name: "windows lower-case drive", goos: "windows", path: `d:\go`, want: true},
		{name: "windows lower-case drive with forward slashes", goos: "windows", path: `c:/Temp/go.msi`, want: true},
		{name: "windows drive with a forward slash", goos: "windows", path: "C:/Go", want: true},
		{name: "windows drive root", goos: "windows", path: `C:\`, want: true},
		{name: "windows UNC", goos: "windows", path: `\\server\share\Go`, want: true},
		{name: "windows UNC file", goos: "windows", path: `\\server\share\go.msi`, want: true},
		{name: "windows UNC with forward slashes", goos: "windows", path: "//server/share/Go", want: true},
		{name: "windows UNC file with forward slashes", goos: "windows", path: "//server/share/go.msi", want: true},
		{name: "windows extended-length", goos: "windows", path: `\\?\C:\Go`, want: true},
		{name: "windows first drive letters", goos: "windows", path: `A:\`, want: true},
		{name: "windows last drive letters", goos: "windows", path: `Z:\`, want: true},
		{name: "windows lower-case first drive letter", goos: "windows", path: `a:\go`, want: true},
		{name: "windows lower-case last drive letter", goos: "windows", path: `z:\go`, want: true},
		{name: "windows the character before the letters", goos: "windows", path: `@:\go`},
		{name: "windows the character after the upper-case letters", goos: "windows", path: `[:\go`},
		{name: "windows the character before the lower-case letters", goos: "windows", path: "`:\\go"},
		{name: "windows the character after the lower-case letters", goos: "windows", path: `{:\go`},
		{name: "windows a drive and a letter", goos: "windows", path: "CC:Go"},
		{name: "windows three leading separators", goos: "windows", path: `\\\server\share`},
		{name: "windows three leading separators and a name", goos: "windows", path: `\\\x`},
		{name: "windows two separators and nothing else", goos: "windows", path: `\\`},
		{name: "windows empty", goos: "windows", path: ""},
		{name: "windows relative", goos: "windows", path: `Go\bin`},
		{name: "windows drive-relative", goos: "windows", path: "C:Go"},
		{name: "windows drive-relative file", goos: "windows", path: "C:go.msi"},
		{name: "windows drive only", goos: "windows", path: "C:"},
		{name: "windows rooted without a drive", goos: "windows", path: `\Go`},
		{name: "windows rooted file without a drive", goos: "windows", path: `\Temp\go.msi`},
		{name: "windows Unix-style", goos: "windows", path: "/usr/local/go"},
		{name: "windows a digit is not a drive", goos: "windows", path: `1:\Go`},
		{name: "windows a digit is not a drive for a file", goos: "windows", path: `1:\go.msi`},
		{name: "windows a single character", goos: "windows", path: "C"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (OS{GOOS: tc.goos}).IsAbs(tc.path); got != tc.want {
				t.Errorf("IsAbs(%q) on %s = %v, want %v", tc.path, tc.goos, got, tc.want)
			}
		})
	}
}

func TestGoExe(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goos string
		want string
	}{
		{goos: "linux", want: "go"},
		{goos: "darwin", want: "go"},
		{goos: "windows", want: "go.exe"},
	}

	for _, tc := range tests {
		t.Run(tc.goos, func(t *testing.T) {
			t.Parallel()
			if got := (OS{GOOS: tc.goos}).GoExe(); got != tc.want {
				t.Errorf("GoExe() on %s = %q, want %q", tc.goos, got, tc.want)
			}
		})
	}
}

// fakeLinks is an evalSymlinks that resolves the paths in links, fails for every path when
// fail is set, answers an empty path when empty is set, and resolves anything else to
// itself.
func fakeLinks(links map[string]string, fail, empty bool) func(string) (string, error) {
	return func(p string) (string, error) {
		switch {
		case fail:
			return "", errors.New("too many levels of symbolic links")
		case empty:
			return "", nil
		}
		if to, ok := links[p]; ok {
			return to, nil
		}
		return p, nil
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()

	links := map[string]string{"/opt/current": "/opt/go-1.27.5"}
	tests := []struct {
		name        string
		path        string
		fail, empty bool
		want        string
	}{
		{name: "a link", path: "/opt/current", want: "/opt/go-1.27.5"},
		{name: "not a link", path: "/opt/plain", want: "/opt/plain"},
		{name: "a failed resolution falls back to the path itself", path: "/opt/broken", fail: true, want: "/opt/broken"},
		{name: "an empty resolution is a failed one", path: "/opt/empty", empty: true, want: "/opt/empty"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := Resolve(tc.path, fakeLinks(links, tc.fail, tc.empty)); got != tc.want {
				t.Errorf("Resolve(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestSamePath(t *testing.T) {
	t.Parallel()

	optLinks := map[string]string{"/opt/current": "/opt/go-1.27.5", "/opt/go": "/opt/go-1.27.5"}
	tests := []struct {
		name  string
		goos  string
		a, b  string
		links map[string]string
		fail  bool // evalSymlinks fails for every path
		empty bool // evalSymlinks answers with an empty path
		want  bool
	}{
		{name: "empty first", goos: "linux", a: "", b: "/opt/go", links: optLinks},
		{name: "empty second", goos: "linux", a: "/opt/go", b: "", links: optLinks},
		{name: "both empty", goos: "linux", a: "", b: "", links: optLinks},
		{name: "an empty path is not the current directory", goos: "linux", a: "", b: "."},
		{name: "identical", goos: "linux", a: "/usr/bin/go", b: "/usr/bin/go", want: true},
		{name: "identical links", goos: "linux", a: "/opt/go", b: "/opt/go", links: optLinks, want: true},
		{name: "cleaned", goos: "linux", a: "/usr/bin/../bin/go", b: "/usr/bin/go", want: true},
		{name: "trailing slash and dot segments", goos: "linux", a: "/opt/go/", b: "/opt/./go", links: optLinks, want: true},
		{name: "equal as written whatever they resolve to", goos: "linux", a: "/opt/go/", b: "/opt/go", links: optLinks, want: true},
		{name: "different files", goos: "linux", a: "/usr/bin/go", b: "/opt/go/bin/go"},
		{name: "different trees", goos: "linux", a: "/opt/go", b: "/opt/go-1.28", links: optLinks},
		{name: "case matters on unix", goos: "linux", a: "/usr/bin/GO", b: "/usr/bin/go"},
		{name: "case does not matter on windows", goos: "windows", a: `C:\Go\bin\go.exe`, b: `c:\go\BIN\GO.EXE`, want: true},
		{name: "separators do not matter on windows", goos: "windows", a: `C:\Go\bin\go.exe`, b: "C:/Go/bin/go.exe", want: true},
		{name: "through different links", goos: "linux", a: "/opt/current", b: "/opt/go", links: optLinks, want: true},
		{name: "link to the other", goos: "linux", a: "/usr/bin/go", b: "/opt/go/bin/go", links: map[string]string{"/usr/bin/go": "/opt/go/bin/go"}, want: true},
		{name: "the other is the link", goos: "linux", a: "/opt/go/bin/go", b: "/usr/bin/go", links: map[string]string{"/usr/bin/go": "/opt/go/bin/go"}, want: true},
		{name: "links to different files", goos: "linux", a: "/usr/bin/go", b: "/opt/bin/go", links: map[string]string{"/usr/bin/go": "/a/go", "/opt/bin/go": "/b/go"}},
		{name: "resolved paths differ in case on windows", goos: "windows", a: `C:\a\go.exe`, b: `C:\b\go.exe`, links: map[string]string{`C:\a\go.exe`: `D:\Real\Go.exe`, `C:\b\go.exe`: `d:\real\go.exe`}, want: true},
		{name: "unresolvable paths compare lexically", goos: "linux", a: "/opt/broken", b: "/opt/broken/", fail: true, want: true},
		{name: "unresolvable and different", goos: "linux", a: "/opt/broken", b: "/opt/other", fail: true},
		{name: "unresolvable paths are compared as written", goos: "linux", a: "/usr/bin/go", b: "/opt/go", fail: true},
		{name: "an empty resolution is a failed one", goos: "linux", a: "/usr/bin/go", b: "/opt/go", empty: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := OS{GOOS: tc.goos}
			if got := o.SamePath(tc.a, tc.b, fakeLinks(tc.links, tc.fail, tc.empty)); got != tc.want {
				t.Errorf("SamePath(%q, %q) on %s = %v, want %v", tc.a, tc.b, tc.goos, got, tc.want)
			}
		})
	}
}

func TestGetenv(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		env  []string
		key  string
		want string
	}{
		{name: "present", goos: "linux", env: []string{"SHELL=/bin/zsh", "HOME=/h"}, key: "SHELL", want: "/bin/zsh"},
		{name: "the last assignment wins", goos: "linux", env: []string{"SHELL=/bin/zsh", "SHELL=/bin/bash"}, key: "SHELL", want: "/bin/bash"},
		{name: "a value may contain an equals sign", goos: "linux", env: []string{"A=b=c"}, key: "A", want: "b=c"},
		{name: "an empty value", goos: "linux", env: []string{"GOROOT=/old", "GOROOT="}, key: "GOROOT"},
		{name: "absent", goos: "linux", env: []string{"HOME=/h"}, key: "SHELL"},
		{name: "no environment", goos: "linux", key: "SHELL"},
		{name: "an entry without a value separator is ignored", goos: "linux", env: []string{"SHELL"}, key: "SHELL"},
		{name: "an entry without a value separator keeps the earlier value", goos: "linux", env: []string{"SHELL=/bin/zsh", "SHELL"}, key: "SHELL", want: "/bin/zsh"},
		{name: "names are case-sensitive on unix", goos: "linux", env: []string{"shell=/bin/zsh"}, key: "SHELL"},
		{name: "names are case-sensitive on macOS", goos: "darwin", env: []string{"SHELL=/bin/zsh", "Shell=/bin/bash"}, key: "SHELL", want: "/bin/zsh"},
		{name: "names are case-insensitive on windows", goos: "windows", env: []string{"Path=C:\\a"}, key: "PATH", want: `C:\a`},
		{name: "the last assignment wins whatever its case on windows", goos: "windows", env: []string{`ProgramData=C:\a`, `PROGRAMDATA=C:\b`, `Other=x`}, key: "ProgramData", want: `C:\b`},
		{name: "a longer name is another name", goos: "linux", env: []string{"SHELLS=x"}, key: "SHELL"},
		{name: "a longer name is another name on windows", goos: "windows", env: []string{"PATHEXT=.EXE"}, key: "Path"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (OS{GOOS: tc.goos}).Getenv(tc.env, tc.key); got != tc.want {
				t.Errorf("Getenv(%q, %q) on %s = %q, want %q", tc.env, tc.key, tc.goos, got, tc.want)
			}
		})
	}
}

func TestEnviron(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		env  []string
		want []string
	}{
		{
			name: "linux drops GOROOT and replaces GOTOOLCHAIN", goos: "linux",
			env:  []string{"PATH=/usr/bin", "GOROOT=/old/go", "GOTOOLCHAIN=go1.99", "HOME=/home/u", "GOTOOLCHAIN=auto"},
			want: []string{"PATH=/usr/bin", "HOME=/home/u", "GOTOOLCHAIN=local"},
		},
		{
			name: "linux keeps a longer name", goos: "linux",
			env:  []string{"PATH=/usr/bin", "GOROOT=/stale", "GOTOOLCHAIN=auto", "HOME=/home/u", "GOROOTX=keep"},
			want: []string{"PATH=/usr/bin", "HOME=/home/u", "GOROOTX=keep", "GOTOOLCHAIN=local"},
		},
		{
			name: "linux names are case-sensitive", goos: "linux",
			env:  []string{"goroot=/keep", "Gotoolchain=keep"},
			want: []string{"goroot=/keep", "Gotoolchain=keep", "GOTOOLCHAIN=local"},
		},
		{
			name: "linux lower-case goroot is a different variable", goos: "linux",
			env:  []string{"goroot=lowercase-is-a-different-variable", "GOROOT=/stale"},
			want: []string{"goroot=lowercase-is-a-different-variable", "GOTOOLCHAIN=local"},
		},
		{
			name: "macOS names are case-sensitive", goos: "darwin",
			env:  []string{"GoToolchain=keep", "GOTOOLCHAIN=auto"},
			want: []string{"GoToolchain=keep", "GOTOOLCHAIN=local"},
		},
		{
			name: "linux without an environment", goos: "linux",
			want: []string{"GOTOOLCHAIN=local"},
		},
		{
			name: "windows names are case-insensitive", goos: "windows",
			env:  []string{`Path=C:\Windows`, `goroot=C:\old`, `GoToolchain=auto`, `GOROOT=C:\older`, `SystemRoot=C:\Windows`},
			want: []string{`Path=C:\Windows`, `SystemRoot=C:\Windows`, "GOTOOLCHAIN=local"},
		},
		{
			name: "windows mixed-case names", goos: "windows",
			env:  []string{`Path=C:\Windows`, `GoRoot=C:\stale`, `gotoolchain=go1.30`, `USERPROFILE=C:\Users\u`},
			want: []string{`Path=C:\Windows`, `USERPROFILE=C:\Users\u`, "GOTOOLCHAIN=local"},
		},
		{
			name: "a value that merely mentions GOROOT is kept", goos: "linux",
			env:  []string{"GOROOTX=1", "MY_GOROOT=2", "NOEQUALSIGN"},
			want: []string{"GOROOTX=1", "MY_GOROOT=2", "NOEQUALSIGN", "GOTOOLCHAIN=local"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := slices.Clone(tc.env)
			if got := (OS{GOOS: tc.goos}).Environ(env); !slices.Equal(got, tc.want) {
				t.Errorf("Environ(%q) on %s = %q, want %q", tc.env, tc.goos, got, tc.want)
			}
			if !slices.Equal(env, tc.env) {
				t.Errorf("Environ changed its argument to %q, want %q", env, tc.env)
			}
		})
	}
}
