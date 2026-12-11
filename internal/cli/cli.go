// Package cli is the command line of go-up: the command tree, the validation of its flags,
// localized help and errors, and the JSON documents described in docs/CLI.md.
package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/odinnordico/go-up/internal/detect"
	"github.com/odinnordico/go-up/internal/i18n"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
	"github.com/odinnordico/go-up/internal/verify"
)

const (
	// ExitOK indicates successful execution.
	ExitOK = 0
	// ExitError indicates invalid arguments or a runtime, network, verification,
	// or installation error.
	ExitError = 1
	// ExitUpdateAvailable indicates that go-up check --exit-code found an installation or an
	// upgrade to make.
	ExitUpdateAvailable = 2
)

// system is what a run takes from the process; tests replace it.
type system struct {
	stdout, stderr io.Writer
	getenv         func(string) string
	windowsLangs   func() ([]string, error)
	// goos is the operating system whose rules the flags are checked against (CLI.md §2), and
	// goos and goarch select the file to install. goarch is the architecture of the machine,
	// which is not the build's when go-up runs emulated (arch.go).
	goos, goarch  string
	readBuildInfo func() (*debug.BuildInfo, bool)
	runPrivileged func(ctx context.Context, args []string, stdout, stderr io.Writer) error
	releases      *upstream.Client
	// detectGo and inspectGOROOT stand for detect.Detector's Detect and Inspect, and suggestCmd
	// for detect.Result.SuggestedUpgradeCmd, which uses what detection found.
	detectGo      func(context.Context) (detect.Result, error)
	inspectGOROOT func(ctx context.Context, goroot string) (detect.Result, error)
	suggestCmd    func(r detect.Result, target string) string
	elevated      func() bool
	guardGOROOT   func(path, home string) (string, install.GOROOTState, error)

	// stdin is where the answer to the confirmation is read, and terminal says whether it is a
	// terminal: go-up asks only on one.
	stdin    io.Reader
	terminal bool
	// The steps of an installation stand for the functions of internal/install that they are
	// named after, and verify for verify.Verifier.Verify. The download uses the HTTP client of
	// releases, the default one unless tests replace it.
	findLeftovers          func(goroot string) (install.Leftovers, error)
	preflight              func(install.PreflightOptions) (install.Elevation, error)
	installArchive         func(context.Context, install.ArchiveOptions) (install.ArchiveResult, error)
	installArchiveElevated func(context.Context, install.ArchiveOptions, install.ElevateOptions) (install.ArchiveResult, error)
	installNative          func(context.Context, install.NativeOptions) (install.NativeResult, error)
	verify                 func(context.Context, verify.Target) (verify.Result, error)
	// goVersion runs a go binary and returns the version it reports, such as "go1.27.5", and
	// readFile reads a file, the VERSION file of a Go whose go cannot run.
	goVersion func(ctx context.Context, goBinary string) (string, error)
	readFile  func(name string) ([]byte, error)
	// installerLocation stands for detect.Detector.MSIInstallLocation, and lookupHome returns
	// the home directory of a user.
	installerLocation func(arch string) (string, error)
	lookupHome        func(username string) (string, error)
}

// Run executes the CLI with args and standard I/O streams and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	ctx, stop := signalContext()
	defer stop()

	localizeMousetrap(os.Getenv, i18n.WindowsPreferredUILanguages)
	return run(ctx, args, newSystem(stdin, stdout, stderr))
}

// newSystem returns the system of the process, with stdin, stdout and stderr as its streams.
func newSystem(stdin io.Reader, stdout, stderr io.Writer) system {
	// Every go that go-up runs, to detect Go, to check an installation and to verify it, gets the
	// same environment.
	goEnv := goEnviron(runtime.GOOS, install.IsElevated(), os.Environ())
	detector := detect.New(goEnv)
	return system{
		stdout:                 stdout,
		stderr:                 stderr,
		getenv:                 os.Getenv,
		windowsLangs:           i18n.WindowsPreferredUILanguages,
		goos:                   runtime.GOOS,
		goarch:                 nativeArch(),
		readBuildInfo:          debug.ReadBuildInfo,
		runPrivileged:          install.RunPrivileged,
		releases:               &upstream.Client{},
		detectGo:               detector.Detect,
		inspectGOROOT:          detector.Inspect,
		suggestCmd:             detect.Result.SuggestedUpgradeCmd,
		elevated:               install.IsElevated,
		guardGOROOT:            install.GuardGOROOT,
		stdin:                  stdin,
		terminal:               isTerminal(stdin),
		findLeftovers:          install.FindLeftovers,
		preflight:              install.Preflight,
		installArchive:         install.InstallArchive,
		installArchiveElevated: install.InstallArchiveElevated,
		installNative:          install.InstallNative,
		verify:                 verify.New(goEnv).Verify,
		goVersion: goRunner{
			env:     goEnv,
			timeout: goVersionTimeout,
			stderr:  stderr,
		}.version,
		readFile:          os.ReadFile,
		installerLocation: detector.MSIInstallLocation,
		lookupHome:        lookupHome,
	}
}

// lookupHome returns the home directory of the user called name.
func lookupHome(name string) (string, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return "", err
	}
	return u.HomeDir, nil
}

// isTerminal reports whether r is a terminal: a console, or on Windows the terminal of Cygwin
// or MSYS2, such as mintty in Git Bash, which connects programs through pipes instead.
func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	return ok && (term.IsTerminal(int(f.Fd())) || isCygwinTerminal(f))
}

// signalContext returns the context of a run, which SIGINT, SIGTERM and, on Unix, SIGHUP (the
// terminal was closed) cancel, so that the run stops and removes its temporary files. The
// handler is released after the first signal, so that a second one ends the process instead of
// waiting for the cleanup. A signal the process started with ignored, as SIGHUP under nohup or
// SIGINT in a background job, stays ignored: catching it would install a handler for it.
func signalContext() (context.Context, context.CancelFunc) {
	var signals []os.Signal
	for _, sig := range runSignals {
		if !signal.Ignored(sig) {
			signals = append(signals, sig)
		}
	}
	if len(signals) == 0 {
		// NotifyContext with no signals would be cancelled by any signal.
		return context.WithCancel(context.Background())
	}
	ctx, stop := signal.NotifyContext(context.Background(), signals...)
	go func() { <-ctx.Done(); stop() }()
	return ctx, stop
}

// localizeMousetrap translates the message that cobra shows on Windows when go-up is started
// from Explorer, which passes no arguments: the language is that of the environment.
func localizeMousetrap(getenv func(string) string, windowsLangs func() ([]string, error)) {
	// Resolution without a --lang value never fails.
	locale, _ := i18n.ResolveLocale("", getenv, windowsLangs)
	cobra.MousetrapHelpText = (&app{loc: localizer(locale)}).text("mousetrap")
}

func run(ctx context.Context, args []string, sys system) int {
	if len(args) > 0 && args[0] == install.PrivilegedCommand {
		return runPrivileged(ctx, args[1:], sys)
	}

	pre := preParse(args)
	// Resolution without a --lang value never fails. Errors in the --lang value itself are
	// reported in this language, since the value cannot be relied on.
	envLocale, _ := i18n.ResolveLocale("", sys.getenv, sys.windowsLangs)
	a := &app{loc: localizer(envLocale), sys: sys, json: pre.json}
	if pre.langSet {
		locale, err := i18n.ParseLocale(pre.lang)
		switch {
		case err == nil:
			a.loc = localizer(locale)
		case !completing(args):
			return a.fail(a.argError("error.invalid_lang", map[string]string{"Lang": pre.lang}))
		}
	}
	if pre.testFlag != "" {
		return a.fail(a.argError("error.unknown_flag", map[string]string{"Flag": pre.testFlag}))
	}
	return a.execute(ctx, args)
}

// completing reports whether args are a request of a completion script, in which the value of
// --lang may be only partly typed.
func completing(args []string) bool {
	return len(args) > 0 && (args[0] == cobra.ShellCompRequestCmd || args[0] == cobra.ShellCompNoDescRequestCmd)
}

// runPrivileged runs the privileged step (see install.RunPrivileged), which sudo starts as
// the hidden command install.PrivilegedCommand. Its arguments are its own: no flag of go-up
// may read them, and --version in particular must not take --version=go1.27.5. The step is
// not part of the command tree, so it appears in no help and no completion.
func runPrivileged(ctx context.Context, args []string, sys system) int {
	if err := sys.runPrivileged(ctx, args, sys.stdout, sys.stderr); err != nil {
		fmt.Fprintln(sys.stderr, err)
		return install.PrivilegedNoResultStatus
	}
	return ExitOK
}

// localizer loads the embedded catalog of locale, which the tests of internal/i18n check.
func localizer(locale i18n.Locale) *i18n.Localizer {
	loc, err := i18n.New(locale)
	if err != nil {
		panic(err)
	}
	return loc
}

// app is one run of the command line: the language it speaks and where it reports.
type app struct {
	loc *i18n.Localizer
	sys system
	// json reports errors as a JSON document. It is read from the arguments before they are
	// parsed, so that an error in parsing them is reported the same way.
	json bool
	// helpErr is the error of the help shown for --help, which cobra's help function cannot
	// return.
	helpErr error
	// status is the exit status of a run that succeeds: ExitOK, or ExitUpdateAvailable.
	status int
}

// execute runs the command that args name and returns the exit status.
func (a *app) execute(ctx context.Context, args []string) int {
	root := a.newRoot()
	// Given nil, cobra would read os.Args.
	root.SetArgs(append([]string{}, args...))
	err := root.ExecuteContext(ctx)
	if err == nil {
		err = a.helpErr
	}
	if err != nil {
		return a.fail(err)
	}
	return a.status
}

// msg returns the localized message key filled with data. A message missing from the
// catalog, which the tests rule out, is shown as the error that names it.
func (a *app) msg(key string, data any) string {
	s, err := a.loc.Format(key, data)
	if err != nil {
		return err.Error()
	}
	return s
}

// text returns the localized message key, which takes no data.
func (a *app) text(key string) string { return a.msg(key, nil) }

// preParsed is what run needs from the arguments before the command tree exists: the
// language, whether errors are to be reported as JSON, and the first flag that pflag would skip.
type preParsed struct {
	lang     string
	langSet  bool
	json     bool
	testFlag string
}

// preParse reads the language and --json flags following pflag syntax: the last occurrence
// wins, "--" ends flag parsing, and a flag that takes a value consumes the next argument. A
// language flag without a value is left to the parser, which reports it.
//
// It also finds the first flag that starts with -test., which pflag skips without a word, for
// go test.
//
// cobra takes the name of a command out of the arguments before pflag reads them, even after a
// group of shorthands that ends in a flag taking a value: in go-up -hl check, pflag would give
// "check" to -l, while cobra runs check and gives -l the next word. preParse reads the
// arguments as pflag does, so it takes "check" as the language and the run fails as an
// unsupported language, rather than run check with a language that was not meant as one.
func preParse(args []string) preParsed {
	var p preParsed
	for i := 0; i < len(args); i++ {
		if args[i] == "--" {
			break
		}
		if strings.HasPrefix(args[i], "-test.") && p.testFlag == "" {
			p.testFlag = args[i]
		}
		if name, val, hasValue := strings.Cut(args[i], "="); name == "--json" {
			// An invalid value is an error of the flag, reported as text.
			p.json = true
			if hasValue {
				p.json, _ = strconv.ParseBool(val)
			}
			continue
		}
		flag, val, attached := splitValueFlag(args[i])
		if flag == "" {
			continue
		}
		if !attached {
			if i+1 == len(args) {
				break
			}
			i++
			val = args[i]
		}
		if flag == "--lang" || flag == "-l" {
			p.lang, p.langSet = val, true
		}
	}
	return p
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
