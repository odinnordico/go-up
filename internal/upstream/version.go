package upstream

import (
	"errors"
	"fmt"
	"go/version"
	"strings"
)

// ErrInvalidVersion indicates a version that is empty, malformed, or a development build.
var ErrInvalidVersion = errors.New("invalid Go version")

// NormalizeVersion returns v in the canonical form used to compare versions.
//
// A missing "go" prefix is added ("1.27.5" becomes "go1.27.5"), and a bare language
// version gets a ".0" patch ("go1.27" becomes "go1.27.0"). Without the latter,
// go/version sorts "go1.27" below "go1.27rc1". Feed entries for releases before Go 1.21
// are published as "go1.20", so both sides of a comparison must be normalized.
//
// A development build (it contains "devel") or any other value that go/version does not
// accept returns an error wrapping ErrInvalidVersion. Callers pass the bare version token,
// not the full output of "go version".
func NormalizeVersion(v string) (string, error) {
	normalized := strings.TrimSpace(v)
	if normalized == "" || strings.Contains(normalized, "devel") {
		return "", fmt.Errorf("%w: %q", ErrInvalidVersion, v)
	}
	if !strings.HasPrefix(normalized, "go") {
		normalized = "go" + normalized
	}
	if !version.IsValid(normalized) {
		return "", fmt.Errorf("%w: %q", ErrInvalidVersion, v)
	}
	if version.Lang(normalized) == normalized {
		normalized += ".0"
	}
	return normalized, nil
}
