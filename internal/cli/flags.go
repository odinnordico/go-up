package cli

import (
	"errors"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/odinnordico/go-up/internal/upstream"
)

// options holds the values of the flags of CLI.md §2 that go-up reads so far; the rules for
// the others need only whether they were given. go-up check defines only the flags of a check;
// the others keep their zero value there.
type options struct {
	check, json, version, exitCode bool
	goVersion, mode, goroot        string
}

// addCheckFlags defines the flags that go-up and go-up check share.
func (a *app) addCheckFlags(f *pflag.FlagSet, o *options) {
	f.StringVar(&o.goVersion, "go-version", "", a.text("flag.go_version"))
	f.StringVarP(&o.mode, "mode", "m", "auto", a.text("flag.mode"))
	f.StringVar(&o.goroot, "goroot", "", a.text("flag.goroot"))
	f.BoolVar(&o.json, "json", false, a.text("flag.json"))
	f.BoolVar(&o.exitCode, "exit-code", false, a.text("flag.exit_code"))
}

var (
	// versionConflicts are the flags that --version rejects (CLI.md §2), in the order the error
	// names them.
	versionConflicts = []string{"check", "yes", "go-version", "mode", "silent", "unattended", "force", "goroot", "exit-code", "no-elevate"}
	// checkConflicts are the flags of an installation, and --version, which --check rejects.
	checkConflicts = []string{"yes", "silent", "unattended", "force", "no-elevate", "version"}
)

// validate applies the rules of CLI.md §2 that need no detection. A flag is rejected when it is
// given at all, even as --yes=false; --version and --check reject only when set.
func (a *app) validate(c *cobra.Command, o *options) error {
	given := c.Flags().Changed
	if o.version {
		for _, name := range versionConflicts {
			if given(name) {
				return a.argError("error.flag_conflict", map[string]string{"Flag": "--" + name, "Other": "--version"})
			}
		}
	}
	if o.check {
		for _, name := range checkConflicts {
			if given(name) {
				return a.argError("error.flag_conflict", map[string]string{"Flag": "--" + name, "Other": "--check"})
			}
		}
	}
	if given("exit-code") && !o.check {
		return a.argError("error.exit_code_without_check", nil)
	}
	switch o.mode {
	case "auto", "archive":
	case "installer":
		if a.sys.goos == "linux" {
			return &codedError{code: codeUnsupportedMode, message: a.text("error.installer_on_linux")}
		}
	default:
		return a.argError("error.invalid_mode", map[string]string{"Mode": o.mode})
	}
	if given("goroot") {
		if o.goroot == "" {
			return a.argError("error.empty_flag_value", map[string]string{"Flag": "--goroot"})
		}
		if o.mode == "installer" {
			return a.argError("error.goroot_with_installer", nil)
		}
	}
	if given("go-version") {
		if _, err := upstream.NormalizeVersion(o.goVersion); err != nil {
			return a.argError("error.invalid_go_version", map[string]string{"Version": o.goVersion})
		}
	}
	return nil
}

// flagError localizes the errors of pflag, whose texts are English. A flag of go-up that the
// command does not accept is named as such, as with --check, rather than as unknown.
func (a *app) flagError(c *cobra.Command, err error) error {
	var (
		unknown *pflag.NotExistError
		missing *pflag.ValueRequiredError
		invalid *pflag.InvalidValueError
		syntax  *pflag.InvalidSyntaxError
	)
	switch {
	case errors.As(err, &unknown):
		name, root := unknown.GetSpecifiedName(), c.Root().Flags()
		spelled, known := "--"+name, root.Lookup(name) != nil
		if shorts := unknown.GetSpecifiedShortnames(); shorts != "" {
			// The group starts with the unknown shorthand. pflag reads it as a byte, which
			// mangles a character such as "é", and ShorthandLookup panics on more than one.
			r, _ := utf8.DecodeRuneInString(shorts)
			spelled, known = "-"+string(r), r < utf8.RuneSelf && root.ShorthandLookup(string(r)) != nil
		}
		if known {
			return a.argError("error.flag_conflict", map[string]string{"Flag": spelled, "Other": c.Name()})
		}
		return a.argError("error.unknown_flag", map[string]string{"Flag": spelled})
	case errors.As(err, &missing):
		spelled := "--" + missing.GetSpecifiedName()
		if missing.GetSpecifiedShortnames() != "" {
			spelled = "-" + missing.GetSpecifiedName()
		}
		return a.argError("error.flag_needs_argument", map[string]string{"Flag": spelled})
	case errors.As(err, &invalid):
		return a.argError("error.invalid_flag_value", map[string]string{"Value": invalid.GetValue(), "Flag": "--" + invalid.GetFlag().Name})
	case errors.As(err, &syntax):
		return a.argError("error.bad_flag_syntax", map[string]string{"Flag": syntax.GetSpecifiedFlag()})
	}
	return a.argError("error.invalid_arguments", map[string]string{"Detail": err.Error()})
}

// argError is an invalid_arguments error with the localized message key.
func (a *app) argError(key string, data map[string]string) error {
	return &codedError{code: codeInvalidArguments, message: a.msg(key, data)}
}
