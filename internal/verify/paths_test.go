package verify

import (
	"errors"
	"testing"
)

func TestDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		path string
		want string
	}{
		{name: "unix file", goos: "linux", path: "/usr/local/go/bin/go", want: "/usr/local/go/bin"},
		{name: "unix top-level file", goos: "linux", path: "/go", want: "/"},
		{name: "unix trailing slash", goos: "linux", path: "/usr/bin/", want: "/usr"},
		{name: "unix without a directory", goos: "linux", path: "go", want: "."},
		{name: "unix empty", goos: "linux", path: "", want: "."},
		{name: "unix root", goos: "linux", path: "/", want: "/"},
		{name: "unix keeps a backslash in a name", goos: "darwin", path: `/usr/a\go`, want: "/usr"},
		{name: "windows file", goos: "windows", path: `C:\Program Files\Go\bin\go.exe`, want: `C:\Program Files\Go\bin`},
		{name: "windows forward slashes", goos: "windows", path: "C:/Go/bin/go.exe", want: "C:/Go/bin"},
		{name: "windows mixed separators", goos: "windows", path: `C:/Go\bin/go.exe`, want: `C:/Go\bin`},
		{name: "windows trailing backslash", goos: "windows", path: `C:\Go\bin\`, want: `C:\Go`},
		{name: "windows without a directory", goos: "windows", path: "go.exe", want: "."},
		{name: "windows rooted without a drive", goos: "windows", path: `\go.exe`, want: `\`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (&Verifier{goos: tc.goos}).dir(tc.path); got != tc.want {
				t.Errorf("dir(%q) = %q, want %q", tc.path, got, tc.want)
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
		{name: "unix trailing slashes", goos: "darwin", elem: []string{"/usr/local/go/", "bin/", "go"}, want: "/usr/local/go/bin/go"},
		{name: "unix keeps a backslash", goos: "linux", elem: []string{`/a\`, "b"}, want: `/a\/b`},
		{name: "windows", goos: "windows", elem: []string{`C:\Program Files\Go`, "bin", "go.exe"}, want: `C:\Program Files\Go\bin\go.exe`},
		{name: "windows trailing separators", goos: "windows", elem: []string{`C:\Go\`, `bin/`, "go.exe"}, want: `C:\Go\bin\go.exe`},
		{name: "windows forward slashes in the root", goos: "windows", elem: []string{"C:/Go/", "bin"}, want: `C:/Go\bin`},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (&Verifier{goos: tc.goos}).join(tc.elem...); got != tc.want {
				t.Errorf("join(%q) = %q, want %q", tc.elem, got, tc.want)
			}
		})
	}
}

func TestNorm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		goos string
		path string
		want string
	}{
		{name: "unix cleans", goos: "linux", path: "/usr/local/../go/./bin/", want: "/usr/go/bin"},
		{name: "unix keeps case", goos: "linux", path: "/Usr/Go", want: "/Usr/Go"},
		{name: "windows folds case and separators", goos: "windows", path: `C:\Program Files\..\GO\Bin`, want: "c:/go/bin"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (&Verifier{goos: tc.goos}).norm(tc.path); got != tc.want {
				t.Errorf("norm(%q) = %q, want %q", tc.path, got, tc.want)
			}
		})
	}
}

func TestSamePath(t *testing.T) {
	t.Parallel()

	errLink := errors.New("not a link")
	tests := []struct {
		name  string
		goos  string
		a, b  string
		links map[string]string
		fail  bool // evalSymlinks fails for every path
		empty bool // evalSymlinks answers with an empty path
		want  bool
	}{
		{name: "identical", goos: "linux", a: "/usr/bin/go", b: "/usr/bin/go", want: true},
		{name: "cleaned", goos: "linux", a: "/usr/bin/../bin/go", b: "/usr/bin/go", want: true},
		{name: "different files", goos: "linux", a: "/usr/bin/go", b: "/opt/go/bin/go"},
		{name: "case matters on unix", goos: "linux", a: "/usr/bin/GO", b: "/usr/bin/go"},
		{name: "case does not matter on windows", goos: "windows", a: `C:\Go\bin\go.exe`, b: `c:\go\BIN\GO.EXE`, want: true},
		{name: "separators do not matter on windows", goos: "windows", a: `C:\Go\bin\go.exe`, b: "C:/Go/bin/go.exe", want: true},
		{name: "link to the other", goos: "linux", a: "/usr/bin/go", b: "/opt/go/bin/go", links: map[string]string{"/usr/bin/go": "/opt/go/bin/go"}, want: true},
		{name: "the other is the link", goos: "linux", a: "/opt/go/bin/go", b: "/usr/bin/go", links: map[string]string{"/usr/bin/go": "/opt/go/bin/go"}, want: true},
		{name: "links to different files", goos: "linux", a: "/usr/bin/go", b: "/opt/bin/go", links: map[string]string{"/usr/bin/go": "/a/go", "/opt/bin/go": "/b/go"}},
		{name: "resolved paths differ in case on windows", goos: "windows", a: `C:\a\go.exe`, b: `C:\b\go.exe`, links: map[string]string{`C:\a\go.exe`: `D:\Real\Go.exe`, `C:\b\go.exe`: `d:\real\go.exe`}, want: true},
		{name: "unresolvable paths are compared as written", goos: "linux", a: "/usr/bin/go", b: "/opt/go", fail: true},
		{name: "an empty resolution is a failed one", goos: "linux", a: "/usr/bin/go", b: "/opt/go", empty: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &Verifier{goos: tc.goos, evalSymlinks: func(p string) (string, error) {
				switch {
				case tc.fail:
					return "", errLink
				case tc.empty:
					return "", nil
				}
				if to, ok := tc.links[p]; ok {
					return to, nil
				}
				return p, nil
			}}
			if got := v.samePath(tc.a, tc.b); got != tc.want {
				t.Errorf("samePath(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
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
		{name: "absent", goos: "linux", env: []string{"HOME=/h"}, key: "SHELL"},
		{name: "an entry without a value separator is ignored", goos: "linux", env: []string{"SHELL"}, key: "SHELL"},
		{name: "an entry without a value separator keeps the earlier value", goos: "linux", env: []string{"SHELL=/bin/zsh", "SHELL"}, key: "SHELL", want: "/bin/zsh"},
		{name: "names are case-sensitive on unix", goos: "linux", env: []string{"shell=/bin/zsh"}, key: "SHELL"},
		{name: "names are case-insensitive on windows", goos: "windows", env: []string{"Path=C:\\a"}, key: "PATH", want: `C:\a`},
		{name: "a longer name is another name", goos: "linux", env: []string{"SHELLS=x"}, key: "SHELL"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (&Verifier{goos: tc.goos, env: tc.env}).getenv(tc.key); got != tc.want {
				t.Errorf("getenv(%q) = %q, want %q", tc.key, got, tc.want)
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
		{name: "unix root", goos: "darwin", path: "/", want: true},
		{name: "unix relative", goos: "linux", path: "usr/local/go"},
		{name: "unix dot", goos: "linux", path: "./go"},
		{name: "unix empty", goos: "linux", path: ""},
		{name: "unix does not know drives", goos: "linux", path: `C:\Go`},
		{name: "unix does not know UNC", goos: "darwin", path: `\\server\share`},
		{name: "windows drive", goos: "windows", path: `C:\Program Files\Go`, want: true},
		{name: "windows lower-case drive", goos: "windows", path: `d:\go`, want: true},
		{name: "windows drive with a forward slash", goos: "windows", path: "C:/Go", want: true},
		{name: "windows drive root", goos: "windows", path: `C:\`, want: true},
		{name: "windows UNC", goos: "windows", path: `\\server\share\Go`, want: true},
		{name: "windows UNC with forward slashes", goos: "windows", path: "//server/share/Go", want: true},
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
		{name: "windows two separators and nothing else", goos: "windows", path: `\\`},
		{name: "windows empty", goos: "windows", path: ""},
		{name: "windows relative", goos: "windows", path: `Go\bin`},
		{name: "windows drive-relative", goos: "windows", path: "C:Go"},
		{name: "windows drive only", goos: "windows", path: "C:"},
		{name: "windows rooted without a drive", goos: "windows", path: `\Go`},
		{name: "windows Unix-style", goos: "windows", path: "/usr/local/go"},
		{name: "windows a digit is not a drive", goos: "windows", path: `1:\Go`},
		{name: "windows a single character", goos: "windows", path: "C"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := (&Verifier{goos: tc.goos}).isAbs(tc.path); got != tc.want {
				t.Errorf("isAbs(%q) on %s = %v, want %v", tc.path, tc.goos, got, tc.want)
			}
		})
	}
}

func TestShell(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		goos  string
		shell string
		want  string
	}{
		{name: "bash", goos: "linux", shell: "/bin/bash", want: "bash"},
		{name: "zsh on macOS", goos: "darwin", shell: "/bin/zsh", want: "zsh"},
		{name: "fish", goos: "linux", shell: "/usr/local/bin/fish", want: "fish"},
		{name: "a name without a directory", goos: "linux", shell: "bash", want: "bash"},
		{name: "a version in the directory", goos: "linux", shell: "/opt/bash-5.2/bin/bash", want: "bash"},
		{name: "sh", goos: "linux", shell: "/bin/sh"},
		{name: "another shell", goos: "linux", shell: "/bin/tcsh"},
		{name: "a name that starts like a known shell", goos: "linux", shell: "/bin/bashful"},
		{name: "a login shell is named with a leading dash", goos: "darwin", shell: "-zsh", want: "zsh"},
		{name: "a login bash", goos: "linux", shell: "-bash", want: "bash"},
		{name: "a login fish with a directory", goos: "linux", shell: "/usr/bin/-fish", want: "fish"},
		{name: "a login sh is still unknown", goos: "linux", shell: "-sh"},
		{name: "only one dash is removed", goos: "linux", shell: "--zsh"},
		{name: "not set", goos: "linux"},
		{name: "not set on macOS, where zsh is the default", goos: "darwin", want: "zsh"},
		{name: "set to something else on macOS", goos: "darwin", shell: "/bin/sh"},
		{name: "set to an unknown shell on macOS", goos: "darwin", shell: "/usr/local/bin/xonsh"},
		{name: "set to bash on macOS", goos: "darwin", shell: "/bin/bash", want: "bash"},
		{name: "not set on Windows", goos: "windows"},
		{name: "Git Bash on Windows is still Windows", goos: "windows", shell: "/usr/bin/bash"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &Verifier{goos: tc.goos}
			if tc.shell != "" {
				v.env = []string{"SHELL=" + tc.shell}
			}
			if got := v.shell(); got != tc.want {
				t.Errorf("shell() = %q, want %q", got, tc.want)
			}
		})
	}
}
