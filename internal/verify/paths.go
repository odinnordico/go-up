package verify

import (
	"path"
	"strings"
)

// Paths are handled as plain strings according to the target operating system (v.goos)
// instead of the host's, so Windows and macOS layouts behave the same on any machine and
// can be tested everywhere. The helpers mirror those of internal/detect, which keeps its
// own private.

func (v *Verifier) windows() bool { return v.goos == "windows" }

func (v *Verifier) isSep(c byte) bool { return c == '/' || (v.windows() && c == '\\') }

// isAbs reports whether p is absolute on the target OS: it starts with "/", or on Windows
// with a drive letter and a separator, or with two separators, as a UNC path does. A path
// that is rooted but names no drive ("\go"), or a drive but no root ("C:go"), is not.
func (v *Verifier) isAbs(p string) bool {
	if !v.windows() {
		return strings.HasPrefix(p, "/")
	}
	if len(p) < 3 {
		return false
	}
	letter := p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z'
	return letter && p[1] == ':' && v.isSep(p[2]) || v.isSep(p[0]) && v.isSep(p[1]) && !v.isSep(p[2])
}

func (v *Verifier) goExe() string {
	if v.windows() {
		return "go.exe"
	}
	return "go"
}

// norm returns p in a canonical form for comparisons: cleaned, with forward slashes, and
// lower-cased on Windows.
func (v *Verifier) norm(p string) string {
	if v.windows() {
		p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	}
	return path.Clean(p)
}

// dir returns the parent of p, keeping its original separators.
func (v *Verifier) dir(p string) string {
	for len(p) > 1 && v.isSep(p[len(p)-1]) {
		p = p[:len(p)-1]
	}
	last := -1
	for i := len(p) - 1; i >= 0; i-- {
		if v.isSep(p[i]) {
			last = i
			break
		}
	}
	switch last {
	case -1:
		return "."
	case 0:
		return p[:1]
	default:
		return p[:last]
	}
}

// join concatenates elements with the target separator.
func (v *Verifier) join(elem ...string) string {
	sep, trim := "/", "/"
	if v.windows() {
		sep, trim = `\`, `/\`
	}
	parts := make([]string, len(elem))
	for i, e := range elem {
		parts[i] = strings.TrimRight(e, trim)
	}
	return strings.Join(parts, sep)
}

// samePath reports whether a and b name the same file, comparing them lexically first and
// then after resolving symlinks. "go" on PATH is often a link to the real binary.
func (v *Verifier) samePath(a, b string) bool {
	if v.norm(a) == v.norm(b) {
		return true
	}
	return v.norm(v.resolve(a)) == v.norm(v.resolve(b))
}

// resolve returns p with symlinks resolved, or p itself when that fails.
func (v *Verifier) resolve(p string) string {
	if r, err := v.evalSymlinks(p); err == nil && r != "" {
		return r
	}
	return p
}

// getenv looks key up in the verifier's environment. Names are case-insensitive on
// Windows, and the last assignment wins.
func (v *Verifier) getenv(key string) string {
	var value string
	for _, kv := range v.env {
		name, val, ok := strings.Cut(kv, "=")
		if ok && v.sameEnvName(name, key) {
			value = val
		}
	}
	return value
}

func (v *Verifier) sameEnvName(a, b string) bool {
	if v.windows() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// goEnviron returns the environment for running go: the verifier's own, minus GOROOT and
// GOTOOLCHAIN, plus GOTOOLCHAIN=local. Otherwise a go.mod in the working directory could
// make go switch or download another toolchain, and a stale GOROOT would change what go
// reports.
func (v *Verifier) goEnviron() []string {
	env := make([]string, 0, len(v.env)+1)
	for _, kv := range v.env {
		name, _, _ := strings.Cut(kv, "=")
		if v.sameEnvName(name, "GOROOT") || v.sameEnvName(name, "GOTOOLCHAIN") {
			continue
		}
		env = append(env, kv)
	}
	return append(env, "GOTOOLCHAIN=local")
}

// shell returns the user's login shell when it is one the guidance has a form for. A login
// shell may be named with a leading dash ("-zsh"). On macOS, where zsh is the default, an
// unset SHELL means zsh.
func (v *Verifier) shell() string {
	if v.windows() {
		return ""
	}
	sh := v.getenv("SHELL")
	if sh == "" && v.goos == "darwin" {
		return "zsh"
	}
	switch name := strings.TrimPrefix(path.Base(sh), "-"); name {
	case "bash", "zsh", "fish":
		return name
	}
	return ""
}
