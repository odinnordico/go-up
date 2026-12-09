// Package cli provides the command-line entrypoint and flag handling for go-up.
// In Phase 1 it acts as a minimal localized stub until Cobra command wiring is
// implemented in Phase 5.
package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/odinnordico/go-up/internal/i18n"
)

const (
	// ExitOK indicates successful execution.
	ExitOK = 0
	// ExitError indicates invalid arguments or a runtime, network, verification,
	// or installation error.
	ExitError = 1
)

// Run executes the CLI with args and standard I/O streams and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(args, stdin, stdout, stderr, os.Getenv, i18n.WindowsPreferredUILanguages)
}

func run(
	args []string,
	_ io.Reader,
	stdout, stderr io.Writer,
	getenv func(string) string,
	windowsLangs func() ([]string, error),
) int {
	langFlag, langSet, missingValue := extractLangFlag(args)
	if missingValue != "" {
		writeArgumentError(stderr, getenv, windowsLangs,
			"error.flag_needs_argument", map[string]string{"Flag": missingValue})
		return ExitError
	}

	var locale i18n.Locale
	var err error
	if langSet {
		locale, err = i18n.ParseLocale(langFlag)
	} else {
		locale, err = i18n.ResolveLocale("", getenv, windowsLangs)
	}
	if err != nil {
		writeArgumentError(stderr, getenv, windowsLangs,
			"error.invalid_lang", map[string]string{"Lang": langFlag})
		return ExitError
	}

	loc, err := i18n.New(locale)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return ExitError
	}

	desc, err := loc.Text("cli.stub.description")
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return ExitError
	}
	notice, err := loc.Format("cli.stub.not_implemented", map[string]string{
		"Locale": string(loc.Locale()),
	})
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return ExitError
	}

	fmt.Fprintln(stdout, desc)
	fmt.Fprintln(stdout, notice)
	return ExitOK
}

// extractLangFlag finds the language flag before the command tree exists, following
// pflag syntax: the last occurrence wins and "--" ends flag parsing. missingValue
// is the spelling of a language flag given without its value.
func extractLangFlag(args []string) (value string, set bool, missingValue string) {
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		flag, val, attached := splitValueFlag(args[i])
		if flag == "" {
			continue
		}
		isLang := flag == "--lang" || flag == "-l"
		if !attached {
			if i+1 == len(args) {
				if isLang {
					return "", false, flag
				}
				break
			}
			i++
			val = args[i]
		}
		if isLang {
			value, set = val, true
		}
	}
	return value, set, ""
}

// splitValueFlag returns the value-taking flag named by arg, if any, together with
// its attached value ("--lang=es", "-les", "-yl=es"). The flags are those listed in
// docs/CLI.md; boolean shorthands may precede a value-taking one in a group.
func splitValueFlag(arg string) (flag, value string, attached bool) {
	if strings.HasPrefix(arg, "--") {
		name, val, hasValue := strings.Cut(arg, "=")
		switch name {
		case "--lang", "--go-version", "--mode", "--goroot":
			return name, val, hasValue
		}
		return "", "", false
	}

	shorts, ok := strings.CutPrefix(arg, "-")
	if !ok {
		return "", "", false
	}
	for i := range len(shorts) {
		switch shorts[i] {
		case 'y', 'c', 'f', 'h':
			// Boolean shorthand: keep scanning the group.
		case 'l', 'm':
			rest := shorts[i+1:]
			// As in pflag, "=" separates the value only when something follows it.
			if len(rest) > 1 && rest[0] == '=' {
				rest = rest[1:]
			}
			return "-" + shorts[i:i+1], rest, rest != ""
		default:
			// Unknown shorthand: the rest of the group cannot be interpreted.
			return "", "", false
		}
	}
	return "", "", false
}

// writeArgumentError prints a localized argument error in the language of the
// environment, because the --lang value cannot be relied on at this point.
func writeArgumentError(
	stderr io.Writer,
	getenv func(string) string,
	windowsLangs func() ([]string, error),
	key string,
	data map[string]string,
) {
	// Resolution without a --lang value never fails.
	locale, _ := i18n.ResolveLocale("", getenv, windowsLangs)

	loc, err := i18n.New(locale)
	if err == nil {
		var msg string
		if msg, err = loc.Format(key, data); err == nil {
			fmt.Fprintln(stderr, msg)
			return
		}
	}
	fmt.Fprintf(stderr, "Error: %v\n", err)
}
