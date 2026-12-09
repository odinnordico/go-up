//go:build !windows

package detect

import "errors"

// msiInstallLocations is only meaningful on Windows.
func msiInstallLocations(string) ([]string, error) {
	return nil, errors.ErrUnsupported
}
