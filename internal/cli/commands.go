package cli

import (
	"cmp"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// shells are the shells that completion writes a script for.
var shells = []string{"bash", "zsh", "fish", "powershell"}

// newRoot builds the command tree of CLI.md §1. Everything it shows is localized: go-up
// replaces cobra's help command, help flag, usage text and argument errors, whose texts are
// English, and the completion command, so that its description is localized too.
func (a *app) newRoot() *cobra.Command {
	var o options
	root := &cobra.Command{
		Use:   "go-up " + a.text("help.flags_placeholder"),
		Short: a.text("cmd.root.short"),
		Long:  a.text("cmd.root.long"),
		Args:  a.rootArgs,
		RunE:  func(c *cobra.Command, _ []string) error { return a.runRoot(c, &o) },
		// The flags placeholder is in Use, localized.
		DisableFlagsInUseLine: true,
		SilenceErrors:         true,
		SilenceUsage:          true,
		// cobra's default, which it applies only on its own path to SuggestionsFor.
		SuggestionsMinimumDistance: 2,
	}
	root.SetOut(a.sys.stdout)
	root.SetErr(a.sys.stderr)
	root.SetFlagErrorFunc(a.flagError)
	root.SetUsageFunc(a.usage)
	root.SetHelpFunc(a.help)

	persistent := root.PersistentFlags()
	// run reads the language before the tree exists; the flag is here for parsing and help.
	persistent.StringP("lang", "l", "", a.text("flag.lang"))
	persistent.BoolP("help", "h", false, a.text("flag.help"))

	f := root.Flags()
	f.BoolVarP(&o.yes, "yes", "y", false, a.text("flag.yes"))
	f.BoolVarP(&o.check, "check", "c", false, a.text("flag.check"))
	f.BoolVar(&o.silent, "silent", false, a.text("flag.silent"))
	f.BoolVar(&o.unattended, "unattended", false, a.text("flag.unattended"))
	f.BoolVarP(&o.force, "force", "f", false, a.text("flag.force"))
	f.BoolVar(&o.noElevate, "no-elevate", false, a.text("flag.no_elevate"))
	f.BoolVar(&o.version, "version", false, a.text("flag.version"))
	a.addCheckFlags(f, &o)
	// Registering fails only for a flag that does not exist or already has a function.
	_ = root.RegisterFlagCompletionFunc("lang", cobra.FixedCompletions([]cobra.Completion{"en", "es", "es-419"}, cobra.ShellCompDirectiveNoFileComp))
	_ = root.RegisterFlagCompletionFunc("mode", a.completeModes)

	root.AddCommand(a.newCheck(), a.newVersion(), a.newCompletion())
	root.SetHelpCommand(a.newHelp())
	return root
}

// newCheck builds go-up check, which is go-up --check with only the flags of a check.
func (a *app) newCheck() *cobra.Command {
	var o options
	cmd := &cobra.Command{
		Use:   "check " + a.text("help.flags_placeholder"),
		Short: a.text("cmd.check.short"),
		Long:  a.text("cmd.check.long"),
		Args:  a.noArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			o.check = true
			return a.runRoot(c, &o)
		},
		DisableFlagsInUseLine: true,
	}
	a.addCheckFlags(cmd.Flags(), &o)
	_ = cmd.RegisterFlagCompletionFunc("mode", a.completeModes)
	return cmd
}

// completeModes completes --mode with the modes of this system.
func (a *app) completeModes(*cobra.Command, []string, string) ([]cobra.Completion, cobra.ShellCompDirective) {
	modes := []cobra.Completion{"auto", "archive"}
	if a.sys.goos != "linux" {
		modes = append(modes, "installer")
	}
	return modes, cobra.ShellCompDirectiveNoFileComp
}

// runRoot runs go-up and go-up check once their flags have been checked.
func (a *app) runRoot(c *cobra.Command, o *options) error {
	if err := a.validate(c, o); err != nil {
		return err
	}
	if o.version {
		return a.printVersion(c.OutOrStdout(), o.json)
	}
	if o.check {
		return a.check(c.Context(), c.OutOrStdout(), o)
	}
	return a.install(c.Context(), c.OutOrStdout(), o)
}

func (a *app) newVersion() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:                   "version " + a.text("help.flags_placeholder"),
		Short:                 a.text("cmd.version.short"),
		Args:                  a.noArgs,
		RunE:                  func(c *cobra.Command, _ []string) error { return a.printVersion(c.OutOrStdout(), asJSON) },
		DisableFlagsInUseLine: true,
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text("flag.json"))
	return cmd
}

func (a *app) newCompletion() *cobra.Command {
	return &cobra.Command{
		Use:       "completion " + strings.Join(shells, "|"),
		Short:     a.text("cmd.completion.short"),
		Long:      a.text("cmd.completion.long"),
		ValidArgs: shells,
		Args:      a.completionArgs,
		RunE: func(c *cobra.Command, args []string) error {
			root, w := c.Root(), c.OutOrStdout()
			switch args[0] {
			case "bash":
				return root.GenBashCompletionV2(w, true)
			case "zsh":
				return root.GenZshCompletion(w)
			case "fish":
				return root.GenFishCompletion(w, true)
			default:
				return root.GenPowerShellCompletionWithDesc(w)
			}
		},
		DisableFlagsInUseLine: true,
	}
}

// newHelp builds go-up help [command], which replaces cobra's, whose texts are English.
func (a *app) newHelp() *cobra.Command {
	return &cobra.Command{
		Use:               "help " + a.text("help.command_placeholder"),
		Short:             a.text("cmd.help.short"),
		ValidArgsFunction: helpTopics,
		RunE: func(c *cobra.Command, args []string) error {
			// Every command has an Args validator, so Find leaves unknown words in rest instead
			// of failing.
			cmd, rest, _ := c.Root().Find(args)
			if len(rest) > 0 {
				return a.argError("error.unknown_help_topic", map[string]string{"Topic": strings.Join(args, " ")})
			}
			return a.writeHelp(cmd)
		},
		DisableFlagsInUseLine: true,
	}
}

// helpTopics completes the command that go-up help shows the help of.
func helpTopics(c *cobra.Command, args []string, toComplete string) ([]cobra.Completion, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var topics []cobra.Completion
	for _, cmd := range c.Root().Commands() {
		if (cmd.IsAvailableCommand() || cmd == c) && strings.HasPrefix(cmd.Name(), toComplete) {
			topics = append(topics, cobra.CompletionWithDesc(cmd.Name(), cmd.Short))
		}
	}
	return topics, cobra.ShellCompDirectiveNoFileComp
}

// help shows the help of c for --help. cobra's help function returns no error, so it is kept
// for execute to report.
func (a *app) help(c *cobra.Command, _ []string) {
	a.helpErr = a.writeHelp(c)
}

// writeHelp writes the help of c, as cobra's help function does but returning the error of the
// write. Help is text, so it is refused with --json, whose output is one JSON document. Words
// left over for go-up itself are refused as without --help: go-up -hl es check is not a request
// for the help of go-up.
func (a *app) writeHelp(c *cobra.Command) error {
	if f := c.Flags().Lookup("json"); f != nil && f.Value.String() == "true" {
		return a.argError("error.flag_conflict", map[string]string{"Flag": "--help", "Other": "--json"})
	}
	if !c.HasParent() {
		if err := a.rootArgs(c, c.Flags().Args()); err != nil {
			return err
		}
	}
	_, err := io.WriteString(c.OutOrStdout(), strings.TrimRightFunc(cmp.Or(c.Long, c.Short), unicode.IsSpace)+"\n\n"+c.UsageString())
	return err
}

// rootArgs refuses arguments: a word after go-up names a command, maybe misspelled, or one put
// after a group of shorthands that took the word before it as its value (go-up -yl es check).
func (a *app) rootArgs(c *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	for _, sub := range c.Commands() {
		if sub.Name() == args[0] {
			return a.argError("error.command_after_flags", map[string]string{"Command": args[0]})
		}
	}
	msg := a.msg("error.unknown_command", map[string]string{"Command": args[0]})
	if suggestions := c.SuggestionsFor(args[0]); len(suggestions) > 0 {
		msg += " " + a.msg("error.did_you_mean", map[string]string{"Suggestions": strings.Join(suggestions, ", ")})
	}
	return &codedError{code: codeInvalidArguments, message: msg}
}

func (a *app) noArgs(c *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	return a.argError("error.no_arguments", map[string]string{"Command": c.CommandPath(), "Args": strings.Join(args, " ")})
}

func (a *app) completionArgs(_ *cobra.Command, args []string) error {
	switch {
	case len(args) != 1:
		return a.argError("error.completion_shell", nil)
	case !slices.Contains(shells, args[0]):
		return a.argError("error.unsupported_shell", map[string]string{"Shell": args[0]})
	}
	return nil
}

// usage writes the usage text of c, as cobra's does but with localized headings and flags.
func (a *app) usage(c *cobra.Command) error {
	var b strings.Builder
	b.WriteString(a.text("help.usage"))
	if c.Runnable() {
		b.WriteString("\n  " + c.UseLine())
	}
	if c.HasAvailableSubCommands() {
		b.WriteString("\n  " + c.CommandPath() + " " + a.text("help.command_placeholder"))
		b.WriteString("\n\n" + a.text("help.commands"))
		for _, sub := range c.Commands() {
			if sub.IsAvailableCommand() || sub.Name() == "help" {
				fmt.Fprintf(&b, "\n  %-*s %s", sub.NamePadding(), sub.Name(), sub.Short)
			}
		}
	}
	if c.HasAvailableLocalFlags() {
		b.WriteString("\n\n" + a.text("help.flags") + "\n" + a.flagUsages(c.LocalFlags()))
	}
	if c.HasAvailableInheritedFlags() {
		b.WriteString("\n\n" + a.text("help.global_flags") + "\n" + a.flagUsages(c.InheritedFlags()))
	}
	if c.HasAvailableSubCommands() {
		b.WriteString("\n\n" + a.msg("help.more", map[string]string{"Command": c.CommandPath()}))
	}
	b.WriteString("\n")
	_, err := io.WriteString(c.OutOrStderr(), b.String())
	return err
}

// valueKeys name the value of the flags that take one, in the help.
var valueKeys = map[string]string{
	"go-version": "help.value.version",
	"goroot":     "help.value.path",
	"lang":       "help.value.language",
	"mode":       "help.value.mode",
}

// flagUsages lists flags in the layout of pflag's FlagUsages, but with the localized name of
// each value instead of its type, and without pflag's English "(default ...)": a description
// states its default itself.
func (a *app) flagUsages(flags *pflag.FlagSet) string {
	var names, usages []string
	width := 0
	flags.VisitAll(func(f *pflag.Flag) {
		name := "      --" + f.Name
		if f.Shorthand != "" {
			name = "  -" + f.Shorthand + ", --" + f.Name
		}
		if key, ok := valueKeys[f.Name]; ok {
			name += " " + a.text(key)
		}
		names, usages = append(names, name), append(usages, f.Usage)
		width = max(width, utf8.RuneCountInString(name))
	})
	lines := make([]string, len(names))
	for i, name := range names {
		lines[i] = name + strings.Repeat(" ", width-utf8.RuneCountInString(name)) + "   " + usages[i]
	}
	return strings.Join(lines, "\n")
}
