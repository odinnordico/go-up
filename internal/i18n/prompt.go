package i18n

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// ErrInvalidConfirmation indicates an unrecognized yes/no confirmation answer.
var ErrInvalidConfirmation = errors.New("invalid confirmation response")

// ParseConfirmation parses a localized confirmation response where empty input defaults to false.
// English accepts y/yes/n/no/empty; Latin American Spanish additionally accepts s/si/sí.
func ParseConfirmation(locale Locale, input string) (bool, error) {
	canonical := locale
	if !isCanonicalLocale(canonical) {
		parsed, err := ParseLocale(string(locale))
		if err != nil {
			return false, err
		}
		canonical = parsed
	}

	answer := strings.ToLower(strings.TrimSpace(input))
	switch answer {
	case "", "n", "no":
		return false, nil
	case "y", "yes":
		return true, nil
	case "s", "si", "sí":
		if canonical == LocaleES419 {
			return true, nil
		}
		return false, fmt.Errorf("%w: %q", ErrInvalidConfirmation, strings.TrimSpace(input))
	default:
		return false, fmt.Errorf("%w: %q", ErrInvalidConfirmation, strings.TrimSpace(input))
	}
}

// Confirm writes a localized yes/no confirmation prompt to w and reads lines from r until
// a valid answer or EOF is reached.
func Confirm(r io.Reader, w io.Writer, loc *Localizer, question string) (bool, error) {
	if loc == nil {
		return false, errors.New("i18n: localizer is nil")
	}
	if r == nil {
		return false, errors.New("i18n: input reader is nil")
	}
	if w == nil {
		return false, errors.New("i18n: output writer is nil")
	}

	suffix, err := loc.Text("prompt.confirm_suffix")
	if err != nil {
		return false, err
	}
	invalidMsg, err := loc.Text("prompt.confirm_invalid")
	if err != nil {
		return false, err
	}

	reader := bufio.NewReader(r)
	promptText := fmt.Sprintf("%s %s ", strings.TrimSpace(question), suffix)

	for {
		if _, err := io.WriteString(w, promptText); err != nil {
			return false, err
		}

		line, readErr := reader.ReadString('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return false, readErr
		}
		if errors.Is(readErr, io.EOF) && line == "" {
			return false, io.EOF
		}

		accepted, parseErr := ParseConfirmation(loc.Locale(), line)
		if parseErr == nil {
			return accepted, nil
		}

		if _, err := fmt.Fprintln(w, invalidMsg); err != nil {
			return false, err
		}
		if errors.Is(readErr, io.EOF) {
			return false, io.EOF
		}
	}
}
