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
	// ExitError indicates a runtime, network, verification, or installation error.
	ExitError = 1
	// ExitUsage indicates invalid flags or CLI arguments.
	ExitUsage = 2
)

// Run executes the CLI with args and standard I/O streams and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	return run(args, stdin, stdout, stderr, os.Getenv)
}

func run(args []string, _ io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	langFlag, langSet, err := extractLangFlag(args)
	if err != nil {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return ExitUsage
	}

	var locale i18n.Locale
	if langSet {
		locale, err = i18n.ParseLocale(langFlag)
	} else {
		locale, err = i18n.ResolveLocale("", getenv)
	}
	if err != nil {
		writeInvalidLocaleError(stderr, getenv, langFlag)
		return ExitUsage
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

func extractLangFlag(args []string) (value string, set bool, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		if val, ok := strings.CutPrefix(arg, "--lang="); ok {
			return val, true, nil
		}
		if arg == "--lang" {
			if i+1 >= len(args) {
				return "", true, fmt.Errorf("flag --lang requires an argument")
			}
			return args[i+1], true, nil
		}
	}
	return "", false, nil
}

func writeInvalidLocaleError(stderr io.Writer, getenv func(string) string, langFlag string) {
	fallbackLocale, err := i18n.ResolveLocale("", getenv)
	if err != nil {
		fallbackLocale = i18n.LocaleEN
	}

	loc, err := i18n.New(fallbackLocale)
	if err == nil {
		if msg, fmtErr := loc.Format("error.invalid_lang", map[string]string{"Lang": langFlag}); fmtErr == nil {
			fmt.Fprintln(stderr, msg)
			return
		}
	}
	fmt.Fprintf(stderr, "Unsupported language %q\n", langFlag)
}
