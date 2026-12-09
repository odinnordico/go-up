//go:build !windows

package i18n

// WindowsPreferredUILanguages returns nil on non-Windows platforms.
func WindowsPreferredUILanguages() ([]string, error) {
	return nil, nil
}
