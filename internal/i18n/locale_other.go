//go:build !windows

package i18n

// windowsPreferredUILanguages returns nil on non-Windows platforms.
func windowsPreferredUILanguages() ([]string, error) {
	return nil, nil
}
