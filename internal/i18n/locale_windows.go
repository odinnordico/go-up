//go:build windows

package i18n

import "golang.org/x/sys/windows"

// WindowsPreferredUILanguages returns the user's preferred Windows UI language tags
// ordered by priority.
func WindowsPreferredUILanguages() ([]string, error) {
	return windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
}
