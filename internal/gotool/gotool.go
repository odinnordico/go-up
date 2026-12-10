// Package gotool holds the helpers shared by the packages that inspect, download, install
// and verify Go toolchains: checking a published SHA-256 digest, reading the output of
// "go version", preparing the environment go runs in, and handling paths by the rules of
// a target operating system.
package gotool

import "strings"

// sha256HexLen is the length of a SHA-256 digest written in hexadecimal.
const sha256HexLen = 64

// IsSHA256Hex reports whether s is a SHA-256 digest in exactly 64 lowercase hexadecimal
// digits.
func IsSHA256Hex(s string) bool {
	if len(s) != sha256HexLen {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ParseVersion extracts the first line of the output of "go version", such as
// "go version go1.27.5 linux/amd64", and the version on it, "go1.27.5", dropping
// experiments and os/arch. A development build yields the version "devel"; see
// ParseVersionDescription.
func ParseVersion(out string) (line, version string, ok bool) {
	line, _, _ = strings.Cut(strings.TrimSpace(out), "\n")
	line = strings.TrimSpace(line)
	rest, ok := strings.CutPrefix(line, "go version ")
	if !ok {
		return "", "", false
	}
	// The line was trimmed, so rest ends with a non-space character and has a field.
	return line, strings.Fields(rest)[0], true
}

// ParseVersionDescription extracts the version from the output of "go version" as
// ParseVersion does, except for a development build, which yields its whole description
// without the trailing os/arch, such as "devel go1.28-abc1234 Tue Dec 8 10:00:00 2026 +0000".
func ParseVersionDescription(out string) (string, bool) {
	line, version, ok := ParseVersion(out)
	if !ok || version != "devel" {
		return version, ok
	}
	fields := strings.Fields(strings.TrimPrefix(line, "go version "))
	if n := len(fields); n > 1 && strings.Contains(fields[n-1], "/") {
		fields = fields[:n-1]
	}
	return strings.Join(fields, " "), true
}
