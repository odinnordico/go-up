package detect

import (
	"errors"
	"slices"
	"testing"
)

func TestPathHelpers(t *testing.T) {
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
		{name: "unix top level", goos: "linux", path: "/go", dir: "/", base: "go", norm: "/go", split: []string{"go"}},
		{name: "unix relative name", goos: "linux", path: "go", dir: ".", base: "go", norm: "go", split: []string{"go"}},
		{name: "unix keeps case", goos: "darwin", path: "/usr/local/Cellar/go", dir: "/usr/local/Cellar", base: "go", norm: "/usr/local/Cellar/go", split: []string{"usr", "local", "Cellar", "go"}},
		{name: "unix dot segments", goos: "linux", path: "/usr/./local/../local/go", dir: "/usr/./local/../local", base: "go", norm: "/usr/local/go", split: []string{"usr", "local", "go"}},
		{name: "unix backslash is an ordinary character", goos: "linux", path: `/tmp/a\b/go`, dir: `/tmp/a\b`, base: "go", norm: `/tmp/a\b/go`, split: []string{"tmp", `a\b`, "go"}},
		{name: "windows file", goos: "windows", path: `C:\Program Files\Go\bin\go.exe`, dir: `C:\Program Files\Go\bin`, base: "go.exe", norm: "c:/program files/go/bin/go.exe", split: []string{"c:", "program files", "go", "bin", "go.exe"}},
		{name: "windows trailing separator", goos: "windows", path: `C:\Program Files\Go\`, dir: `C:\Program Files`, base: "Go", norm: "c:/program files/go", split: []string{"c:", "program files", "go"}},
		{name: "windows mixed separators", goos: "windows", path: `C:/Users\U/sdk`, dir: `C:/Users\U`, base: "sdk", norm: "c:/users/u/sdk", split: []string{"c:", "users", "u", "sdk"}},
		{name: "windows UNC path", goos: "windows", path: `\\server\share\Go`, dir: `\\server\share`, base: "Go", norm: "/server/share/go", split: []string{"server", "share", "go"}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := &Detector{goos: tc.goos}
			if got := d.dir(tc.path); got != tc.dir {
				t.Errorf("dir(%q) = %q, want %q", tc.path, got, tc.dir)
			}
			if got := d.base(tc.path); got != tc.base {
				t.Errorf("base(%q) = %q, want %q", tc.path, got, tc.base)
			}
			if got := d.norm(tc.path); got != tc.norm {
				t.Errorf("norm(%q) = %q, want %q", tc.path, got, tc.norm)
			}
			if got := d.split(tc.path); !slices.Equal(got, tc.split) {
				t.Errorf("split(%q) = %q, want %q", tc.path, got, tc.split)
			}
		})
	}
}

func TestJoin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goos string
		elem []string
		want string
	}{
		{goos: "linux", elem: []string{"/usr/local/go", "bin", "go"}, want: "/usr/local/go/bin/go"},
		{goos: "linux", elem: []string{"/usr/local/go/", "VERSION"}, want: "/usr/local/go/VERSION"},
		{goos: "linux", elem: []string{"/", "go"}, want: "/go"},
		{goos: "windows", elem: []string{`C:\Program Files`, "Go"}, want: `C:\Program Files\Go`},
		{goos: "windows", elem: []string{`C:\Program Files\`, "Go", "bin", "go.exe"}, want: `C:\Program Files\Go\bin\go.exe`},
		{goos: "windows", elem: []string{`C:/ProgramData/`, "chocolatey"}, want: `C:/ProgramData\chocolatey`},
	}
	for _, tc := range tests {
		if got := (&Detector{goos: tc.goos}).join(tc.elem...); got != tc.want {
			t.Errorf("join(%q) on %s = %q, want %q", tc.elem, tc.goos, got, tc.want)
		}
	}
}

func TestParseGoVersionOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		out  string
		want string
		ok   bool
	}{
		{name: "release", out: "go version go1.27.5 linux/amd64\n", want: "go1.27.5", ok: true},
		{name: "windows line ending", out: "go version go1.27.5 windows/arm64\r\n", want: "go1.27.5", ok: true},
		{name: "release candidate", out: "go version go1.28rc1 darwin/arm64\n", want: "go1.28rc1", ok: true},
		{name: "experiments are dropped", out: "go version go1.27.5 X:nojsonv2,boringcrypto linux/amd64\n", want: "go1.27.5", ok: true},
		{name: "devel keeps its description", out: "go version devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000 linux/amd64\n", want: "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000", ok: true},
		{name: "extra lines are ignored", out: "go version go1.27.5 linux/amd64\nwarning: something\n", want: "go1.27.5", ok: true},
		{name: "not a go version line", out: "mise: no version is set for go\n"},
		{name: "empty", out: ""},
		{name: "prefix only", out: "go version \n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseGoVersionOutput(tc.out)
			if got != tc.want || ok != tc.ok {
				t.Errorf("parseGoVersionOutput(%q) = (%q, %v), want (%q, %v)", tc.out, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestResolveAndSamePath(t *testing.T) {
	t.Parallel()

	links := map[string]string{"/opt/current": "/opt/go-1.27.5", "/opt/go": "/opt/go-1.27.5"}
	d := &Detector{goos: "linux", evalSymlinks: func(p string) (string, error) {
		switch {
		case p == "/opt/broken":
			return "", errors.New("too many levels of symbolic links")
		case p == "/opt/empty":
			return "", nil
		case links[p] != "":
			return links[p], nil
		}
		return p, nil
	}}

	resolveTests := []struct{ path, want string }{
		{"/opt/current", "/opt/go-1.27.5"},
		{"/opt/plain", "/opt/plain"},
		{"/opt/broken", "/opt/broken"}, // a failed resolution falls back to the path itself
		{"/opt/empty", "/opt/empty"},
	}
	for _, tc := range resolveTests {
		if got := d.resolve(tc.path); got != tc.want {
			t.Errorf("resolve(%q) = %q, want %q", tc.path, got, tc.want)
		}
	}

	sameTests := []struct {
		name string
		a, b string
		want bool
	}{
		{"empty first", "", "/opt/go", false},
		{"empty second", "/opt/go", "", false},
		{"both empty", "", "", false},
		{"identical", "/opt/go", "/opt/go", true},
		{"trailing slash and dot segments", "/opt/go/", "/opt/./go", true},
		{"through different links", "/opt/current", "/opt/go", true},
		{"different trees", "/opt/go", "/opt/go-1.28", false},
		{"unresolvable paths compare lexically", "/opt/broken", "/opt/broken/", true},
		{"unresolvable and different", "/opt/broken", "/opt/other", false},
	}
	for _, tc := range sameTests {
		if got := d.samePath(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: samePath(%q, %q) = %v, want %v", tc.name, tc.a, tc.b, got, tc.want)
		}
	}
}
