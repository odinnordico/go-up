package gotool

import (
	"path"
	"strings"
)

// OS handles paths and environments by the rules of the target operating system instead of
// the host's, so that Windows and macOS layouts behave the same on any machine and can be
// tested everywhere. Paths are plain strings; on Windows both "/" and "\" separate their
// elements, and names compare without regard to case.
type OS struct {
	// GOOS names the target operating system, as runtime.GOOS does.
	GOOS string
}

func (o OS) windows() bool { return o.GOOS == "windows" }

func (o OS) isSep(c byte) bool { return c == '/' || (o.windows() && c == '\\') }

// IsAbs reports whether p is absolute: it starts with "/", or on Windows with a drive letter
// and a separator, or with two separators, as a UNC path does. A path that is rooted but
// names no drive ("\go"), or a drive but no root ("C:go"), is not.
func (o OS) IsAbs(p string) bool {
	if !o.windows() {
		return strings.HasPrefix(p, "/")
	}
	if len(p) < 3 {
		return false
	}
	letter := p[0] >= 'a' && p[0] <= 'z' || p[0] >= 'A' && p[0] <= 'Z'
	return letter && p[1] == ':' && o.isSep(p[2]) || o.isSep(p[0]) && o.isSep(p[1]) && !o.isSep(p[2])
}

// GoExe returns the file name of the go binary: go.exe on Windows, go elsewhere.
func (o OS) GoExe() string {
	if o.windows() {
		return "go.exe"
	}
	return "go"
}

// Norm returns p in a canonical form for comparisons: cleaned, with forward slashes, and
// lower-cased on Windows.
func (o OS) Norm(p string) string {
	if o.windows() {
		p = strings.ToLower(strings.ReplaceAll(p, `\`, "/"))
	}
	return path.Clean(p)
}

// Split returns the normalized elements of p.
func (o OS) Split(p string) []string {
	if p == "" {
		return nil
	}
	return strings.FieldsFunc(o.Norm(p), func(r rune) bool { return r == '/' })
}

func (o OS) lastSep(p string) int {
	for i := len(p) - 1; i >= 0; i-- {
		if o.isSep(p[i]) {
			return i
		}
	}
	return -1
}

func (o OS) trimSep(p string) string {
	for len(p) > 1 && o.isSep(p[len(p)-1]) {
		p = p[:len(p)-1]
	}
	return p
}

// Dir returns the parent of p, keeping its original separators.
func (o OS) Dir(p string) string {
	p = o.trimSep(p)
	switch i := o.lastSep(p); {
	case i < 0:
		return "."
	case i == 0:
		return p[:1]
	default:
		return p[:i]
	}
}

// Base returns the last element of p.
func (o OS) Base(p string) string {
	p = o.trimSep(p)
	return p[o.lastSep(p)+1:]
}

// Join concatenates elem with the separator of the target, dropping the trailing
// separators of each element.
func (o OS) Join(elem ...string) string {
	sep, trim := "/", "/"
	if o.windows() {
		sep, trim = `\`, `/\`
	}
	parts := make([]string, len(elem))
	for i, e := range elem {
		parts[i] = strings.TrimRight(e, trim)
	}
	return strings.Join(parts, sep)
}

// SamePath reports whether a and b name the same location, comparing them lexically first
// and then after resolving symlinks with evalSymlinks, as Resolve does. An empty path names
// no location. "go" on PATH is often a link to the real binary.
func (o OS) SamePath(a, b string, evalSymlinks func(string) (string, error)) bool {
	if a == "" || b == "" {
		return false
	}
	if o.Norm(a) == o.Norm(b) {
		return true
	}
	return o.Norm(Resolve(a, evalSymlinks)) == o.Norm(Resolve(b, evalSymlinks))
}

// Resolve returns p with symlinks resolved by evalSymlinks, such as filepath.EvalSymlinks,
// or p itself when that fails or yields nothing.
func Resolve(p string, evalSymlinks func(string) (string, error)) string {
	if r, err := evalSymlinks(p); err == nil && r != "" {
		return r
	}
	return p
}

// Getenv looks key up in env, a list of KEY=VALUE pairs as os.Environ returns them. Names
// are case-insensitive on Windows, and the last assignment wins.
func (o OS) Getenv(env []string, key string) string {
	var value string
	for _, kv := range env {
		name, v, ok := strings.Cut(kv, "=")
		if ok && o.sameEnvName(name, key) {
			value = v
		}
	}
	return value
}

func (o OS) sameEnvName(a, b string) bool {
	if o.windows() {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Environ returns the environment for running go: env minus GOROOT and GOTOOLCHAIN, plus
// GOTOOLCHAIN=local. Otherwise a go.mod in the working directory could make go switch to,
// or download, another toolchain, and a stale GOROOT would change what go reports.
func (o OS) Environ(env []string) []string {
	out := make([]string, 0, len(env)+1)
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if o.sameEnvName(name, "GOROOT") || o.sameEnvName(name, "GOTOOLCHAIN") {
			continue
		}
		out = append(out, kv)
	}
	return append(out, "GOTOOLCHAIN=local")
}
