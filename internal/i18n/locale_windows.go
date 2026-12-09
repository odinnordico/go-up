//go:build windows

package i18n

import "golang.org/x/sys/windows"

// windowsPreferredUILanguages returns the user's preferred Windows UI language tags
// ordered by priority.
func windowsPreferredUILanguages() ([]string, error) {
	return windows.GetUserPreferredUILanguages(windows.MUI_LANGUAGE_NAME)
}
