package detect

import (
	"path"
	"strings"
)

// Paths are handled as plain strings according to the target operating system
// (d.goos) instead of the host's, so Windows and macOS layouts behave the same
// on any machine and can be tested everywhere.

func (d *Detector) windows() bool { return d.goos == "windows" }

func (d *Detector) isSep(c byte) bool { return c == '/' || (d.windows() && c == '\\') }

// norm returns p in a canonical form for comparisons: cleaned, with forward
// slashes, and lower-cased on Windows.
func (d *Detector) norm(p string) string {
	if d.windows() {
		p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	}
	return path.Clean(p)
}

// split returns the normalized path segments of p.
func (d *Detector) split(p string) []string {
	if p == "" {
		return nil
	}
	return strings.FieldsFunc(d.norm(p), func(r rune) bool { return r == '/' })
}

func (d *Detector) lastSep(p string) int {
	for i := len(p) - 1; i >= 0; i-- {
		if d.isSep(p[i]) {
			return i
		}
	}
	return -1
}

func (d *Detector) trimSep(p string) string {
	for len(p) > 1 && d.isSep(p[len(p)-1]) {
		p = p[:len(p)-1]
	}
	return p
}

// dir returns the parent of p, keeping its original separators.
func (d *Detector) dir(p string) string {
	p = d.trimSep(p)
	switch i := d.lastSep(p); {
	case i < 0:
		return "."
	case i == 0:
		return p[:1]
	default:
		return p[:i]
	}
}

// base returns the last element of p.
func (d *Detector) base(p string) string {
	p = d.trimSep(p)
	return p[d.lastSep(p)+1:]
}

// join concatenates elements with the target separator.
func (d *Detector) join(elem ...string) string {
	sep, trim := "/", "/"
	if d.windows() {
		sep, trim = `\`, `/\`
	}
	parts := make([]string, len(elem))
	for i, e := range elem {
		parts[i] = strings.TrimRight(e, trim)
	}
	return strings.Join(parts, sep)
}

// samePath reports whether a and b name the same location, comparing them
// lexically first and then after resolving symlinks.
func (d *Detector) samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if d.norm(a) == d.norm(b) {
		return true
	}
	return d.norm(d.resolve(a)) == d.norm(d.resolve(b))
}

// resolve returns p with symlinks resolved, or p itself when that fails.
func (d *Detector) resolve(p string) string {
	if r, err := d.evalSymlinks(p); err == nil && r != "" {
		return r
	}
	return p
}

// getenv looks key up in the detector's environment. Names are
// case-insensitive on Windows, and the last assignment wins.
func (d *Detector) getenv(key string) string {
	var value string
	for _, kv := range d.env {
		name, v, ok := strings.Cut(kv, "=")
		if ok && d.sameEnvName(name, key) {
			value = v
		}
	}
	return value
}

func (d *Detector) sameEnvName(a, b string) bool {
	if d.windows() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// goEnviron returns the environment for running go: the detector's own, minus
// GOROOT and GOTOOLCHAIN, plus GOTOOLCHAIN=local. Otherwise a go.mod in the
// working directory could make go switch or download another toolchain, and a
// stale GOROOT would change what go reports.
func (d *Detector) goEnviron() []string {
	env := make([]string, 0, len(d.env)+1)
	for _, kv := range d.env {
		name, _, _ := strings.Cut(kv, "=")
		if d.sameEnvName(name, "GOROOT") || d.sameEnvName(name, "GOTOOLCHAIN") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GOTOOLCHAIN=local")
}

// parseGoVersionOutput extracts the version from `go version` output: the
// first field of a release ("go1.27.5", dropping experiments and os/arch), or
// the whole description of a development build.
func parseGoVersionOutput(out string) (string, bool) {
	line, _, _ := strings.Cut(strings.TrimSpace(out), "\n")
	rest, ok := strings.CutPrefix(strings.TrimSpace(line), "go version ")
	if !ok {
		return "", false
	}
	// The line was trimmed, so rest ends with a non-space character and has a field.
	fields := strings.Fields(rest)
	if fields[0] != "devel" {
		return fields[0], true
	}
	if n := len(fields); n > 1 && strings.Contains(fields[n-1], "/") {
		fields = fields[:n-1]
	}
	return strings.Join(fields, " "), true
}
