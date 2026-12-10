package gotool

import (
	"strings"
	"testing"
)

func TestIsSHA256Hex(t *testing.T) {
	t.Parallel()

	const valid = "174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"
	tests := []struct {
		name string
		s    string
		want bool
	}{
		{name: "valid digest", s: valid, want: true},
		{name: "every hexadecimal digit", s: strings.Repeat("0123456789abcdef", 4), want: true},
		{name: "empty", s: ""},
		{name: "short digest", s: valid[:63]},
		{name: "long digest", s: valid + "0"},
		{name: "upper-case digest", s: strings.ToUpper(valid)},
		{name: "a character outside hexadecimal", s: "g" + valid[1:]},
		{name: "no hexadecimal digit at all", s: strings.Repeat("g", 64)},
		{name: "the character before 0", s: valid[:63] + "/"},
		{name: "the character after 9", s: valid[:63] + ":"},
		{name: "the character before a", s: valid[:63] + "`"},
		{name: "a multi-byte character that fills the length", s: valid[:62] + "é"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := IsSHA256Hex(tc.s); got != tc.want {
				t.Errorf("IsSHA256Hex(%q) = %v, want %v", tc.s, got, tc.want)
			}
		})
	}
}

func TestParseVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		out     string
		line    string
		version string // ParseVersion
		desc    string // ParseVersionDescription
		ok      bool
	}{
		{name: "release", out: "go version go1.27.5 linux/amd64\n", line: "go version go1.27.5 linux/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "windows line ending", out: "go version go1.27.5 windows/arm64\r\n", line: "go version go1.27.5 windows/arm64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "windows line ends", out: "go version go1.27.5 windows/amd64\r\n", line: "go version go1.27.5 windows/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "windows line ends after the first line", out: "go version go1.27.5 windows/amd64\r\nsomething\r\n", line: "go version go1.27.5 windows/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "release candidate", out: "go version go1.28rc1 darwin/arm64\n", line: "go version go1.28rc1 darwin/arm64", version: "go1.28rc1", desc: "go1.28rc1", ok: true},
		{name: "experiments are dropped", out: "go version go1.27.5 X:nojsonv2,boringcrypto linux/amd64\n", line: "go version go1.27.5 X:nojsonv2,boringcrypto linux/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "experiment without a line end", out: "go version go1.27.5 X:boringcrypto linux/amd64", line: "go version go1.27.5 X:boringcrypto linux/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "devel keeps its description", out: "go version devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000 linux/amd64\n", line: "go version devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000 linux/amd64", version: "devel", desc: "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000", ok: true},
		{name: "development build", out: "go version devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000 linux/amd64\n", line: "go version devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000 linux/amd64", version: "devel", desc: "devel go1.28-abc1234 Mon Dec 7 10:00:00 2026 +0000", ok: true},
		{name: "short development build without a line end", out: "go version devel go1.28-abc linux/amd64", line: "go version devel go1.28-abc linux/amd64", version: "devel", desc: "devel go1.28-abc", ok: true},
		{name: "devel without os/arch keeps every field", out: "go version devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000\n", line: "go version devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000", version: "devel", desc: "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000", ok: true},
		{name: "extra lines are ignored", out: "go version go1.27.5 linux/amd64\nwarning: something\n", line: "go version go1.27.5 linux/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "leading blank lines", out: "\n\ngo version go1.27.5 linux/amd64\n", line: "go version go1.27.5 linux/amd64", version: "go1.27.5", desc: "go1.27.5", ok: true},
		{name: "padding and extra lines", out: "  go version go1.27rc1 darwin/arm64  \nextra\n", line: "go version go1.27rc1 darwin/arm64", version: "go1.27rc1", desc: "go1.27rc1", ok: true},
		{name: "not a go version line", out: "mise: no version is set for go\n"},
		{name: "a different program", out: "version 1.2.3\n"},
		{name: "a bare version", out: "go1.27.5\n"},
		{name: "prefix only", out: "go version \n"},
		{name: "prefix without a version", out: "go version\n"},
		{name: "prefix with only spaces after it", out: "go version   \n"},
		{name: "empty", out: ""},
		{name: "the prefix is on the second line", out: "hello\ngo version go1.27.5 linux/amd64\n"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line, version, ok := ParseVersion(tc.out)
			if line != tc.line || version != tc.version || ok != tc.ok {
				t.Errorf("ParseVersion(%q) = (%q, %q, %v), want (%q, %q, %v)", tc.out, line, version, ok, tc.line, tc.version, tc.ok)
			}
			desc, ok := ParseVersionDescription(tc.out)
			if desc != tc.desc || ok != tc.ok {
				t.Errorf("ParseVersionDescription(%q) = (%q, %v), want (%q, %v)", tc.out, desc, ok, tc.desc, tc.ok)
			}
		})
	}
}
