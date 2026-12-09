// Package i18n provides locale resolution, embedded bilingual message catalogs,
// template formatting, and localized user confirmation prompts.
package i18n

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
)

// Locale identifies a supported UI language tag.
type Locale string

const (
	// LocaleEN is the canonical English locale.
	LocaleEN Locale = "en"
	// LocaleES419 is the canonical Latin American Spanish locale.
	LocaleES419 Locale = "es-419"
)

// ErrInvalidLocale indicates a locale value that is malformed or not supported.
var ErrInvalidLocale = errors.New("unsupported locale")

// envLocaleOrder defines the environment variable precedence checked when --lang
// is not supplied.
var envLocaleOrder = [...]string{
	"GO_UP_LANG",
	"LC_ALL",
	"LC_MESSAGES",
	"LANG",
}

// SupportedLocales returns all supported canonical locales in deterministic order.
func SupportedLocales() []Locale {
	return []Locale{LocaleEN, LocaleES419}
}

// ParseLocale normalizes a BCP-47 or POSIX locale string to a supported canonical Locale.
// It returns ErrInvalidLocale if the value is empty, malformed, or unsupported.
func ParseLocale(raw string) (Locale, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: %q", ErrInvalidLocale, raw)
	}

	base, ok := stripLocaleQualifiers(trimmed)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrInvalidLocale, raw)
	}

	parts, ok := splitLocaleSubtags(base)
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrInvalidLocale, raw)
	}

	if len(parts) == 1 && (strings.EqualFold(parts[0], "c") || strings.EqualFold(parts[0], "posix")) {
		return LocaleEN, nil
	}

	switch strings.ToLower(parts[0]) {
	case "en":
		return LocaleEN, nil
	case "es":
		return LocaleES419, nil
	default:
		return "", fmt.Errorf("%w: %q", ErrInvalidLocale, raw)
	}
}

// ResolveLocale determines the active locale using the configured precedence chain:
// --lang > GO_UP_LANG > LC_ALL > LC_MESSAGES > LANG > Windows UI language > en.
//
// An invalid non-empty langFlag returns an error, whereas unsupported values in
// environment variables or OS preferences silently fall back to English.
func ResolveLocale(langFlag string, getenv func(string) string) (Locale, error) {
	return resolveLocale(langFlag, getenv, windowsPreferredUILanguages)
}

func resolveLocale(
	langFlag string,
	getenv func(string) string,
	windowsLangs func() ([]string, error),
) (Locale, error) {
	if langFlag != "" {
		return ParseLocale(langFlag)
	}

	if getenv == nil {
		getenv = os.Getenv
	}

	for _, envKey := range envLocaleOrder {
		val := strings.TrimSpace(getenv(envKey))
		if val == "" {
			continue
		}
		loc, err := ParseLocale(val)
		if err != nil {
			return LocaleEN, nil
		}
		return loc, nil
	}

	if windowsLangs != nil {
		if langs, err := windowsLangs(); err == nil {
			for _, tag := range langs {
				if loc, err := ParseLocale(tag); err == nil {
					return loc, nil
				}
			}
		}
	}

	return LocaleEN, nil
}

func stripLocaleQualifiers(locale string) (string, bool) {
	base := locale
	if before, modifier, hasAt := strings.Cut(base, "@"); hasAt {
		if modifier == "" {
			return "", false
		}
		base = before
	}
	if before, codeset, hasDot := strings.Cut(base, "."); hasDot {
		if codeset == "" {
			return "", false
		}
		base = before
	}
	return base, base != ""
}

func splitLocaleSubtags(base string) ([]string, bool) {
	parts := strings.FieldsFunc(base, func(r rune) bool {
		return r == '-' || r == '_'
	})
	if len(parts) == 0 {
		return nil, false
	}

	// Reject leading, trailing, or consecutive separators that FieldsFunc elides.
	reconstructed := strings.Join(parts, "-")
	normalized := strings.ReplaceAll(base, "_", "-")
	if reconstructed != normalized {
		return nil, false
	}

	for _, part := range parts {
		if !isASCIIAlphaNum(part) {
			return nil, false
		}
	}
	return parts, true
}

func isASCIIAlphaNum(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		b := s[i]
		isDigit := b >= '0' && b <= '9'
		isUpper := b >= 'A' && b <= 'Z'
		isLower := b >= 'a' && b <= 'z'
		if !isDigit && !isUpper && !isLower {
			return false
		}
	}
	return true
}

func isCanonicalLocale(locale Locale) bool {
	return slices.Contains(SupportedLocales(), locale)
}
