package verify

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/odinnordico/go-up/internal/i18n"
)

// The messages around the commands that tell the user how to add go to PATH.
const (
	enHead    = "Warning: Go was installed to %s, but 'go' was not found on your PATH."
	esHead    = "Advertencia: Go se instaló en %s, pero el comando 'go' no se encontró en su PATH."
	enNewTerm = "The installer registers %s for new terminals: open a new terminal and run 'go version'. If 'go' is still not found, add the folder manually."
	esNewTerm = "El instalador registra %s para las terminales nuevas: abra una terminal nueva y ejecute 'go version'. Si 'go' sigue sin encontrarse, agregue la carpeta manualmente."
	enPosix   = "To add Go's bin directory to your PATH, append this line to %s and open a new terminal:"
	esPosix   = "Para agregar el directorio bin de Go al PATH, incluya esta línea en %s y abra una terminal nueva:"
	enFish    = "To add Go's bin directory to your PATH, run this command once and open a new terminal:"
	esFish    = "Para agregar el directorio bin de Go al PATH, ejecute este comando una sola vez y abra una terminal nueva:"
	enWindows = "To add Go's bin directory (%s) to your user PATH, run this in PowerShell (it changes nothing if the directory is already there), or add it in 'Edit the system environment variables':"
	esWindows = "Para agregar el directorio bin de Go (%s) al PATH del usuario, ejecute esto en PowerShell (no cambia nada si el directorio ya está), o agréguelo en 'Editar las variables de entorno del sistema':"
	// Set-ItemProperty does not tell the running programs that the environment changed.
	enRefresh  = "Terminals opened before the change, or from Explorer, may not see the new PATH until you open a new terminal or sign out and back in."
	esRefresh  = "Las terminales abiertas antes del cambio, o desde el Explorador, pueden no ver el nuevo PATH hasta que abra una terminal nueva o cierre sesión y vuelva a iniciarla."
	exportLine = `  export PATH="$PATH:/usr/local/go/bin"`
	fishLine   = `  fish_add_path --append '/usr/local/go/bin'`
)

// psLine is the PowerShell command for C:\Program Files\Go\bin, indented as Guidance
// prints it.
var psLine = "  " + powershellFor(`C:\Program Files\Go\bin`)

// powershellFor is the PowerShell command that adds dir, already quoted for a
// single-quoted string, to the user's Path. It reads the raw value without expanding the
// variables in it, does nothing when dir is already there (ignoring case and a trailing
// backslash), joins with a single semicolon, and writes the value back as REG_EXPAND_SZ.
func powershellFor(quotedDir string) string {
	return `$dir = '` + quotedDir + `'; ` +
		`$key = 'HKCU:\Environment'; ` +
		`$path = (Get-Item $key).GetValue('Path', '', 'DoNotExpandEnvironmentNames').TrimEnd(';'); ` +
		`if (-not ($path -split ';' | Where-Object { $_.TrimEnd('\') -eq $dir.TrimEnd('\') })) { ` +
		`Set-ItemProperty -Path $key -Name Path -Type ExpandString ` +
		`-Value $(if ($path) { $path + ';' + $dir } else { $dir }) }`
}

func lines(l ...string) string { return strings.Join(l, "\n") }

// guidanceCase is an installation to verify and the text expected for it. es may be empty,
// and then the Spanish text is only checked to render.
type guidanceCase struct {
	name    string
	l       layout
	env     []string
	target  Target
	path    string // what "go" resolves to; empty means it is not on PATH
	pathErr error  // what looking it up returns, when it is not exec.ErrNotFound
	cmds    map[string]cmdResult
	status  Status
	en, es  string
}

func guidanceCases() []guidanceCase {
	missing := func(l layout) guidanceCase { return guidanceCase{l: l, status: StatusPathMissing} }
	with := func(c guidanceCase, name string, env []string, target Target, en, es string) guidanceCase {
		c.name, c.env, c.target, c.en, c.es = name, env, target, en, es
		return c
	}
	bash, zsh, fish := []string{"SHELL=/bin/bash"}, []string{"SHELL=/bin/zsh"}, []string{"SHELL=/usr/bin/fish"}
	const linuxBin, windowsBin = "/usr/local/go/bin/go", `C:\Program Files\Go\bin\go.exe`

	return []guidanceCase{
		{
			name: "ok", l: linux, path: linuxBin, status: StatusOK,
			en: "Verified: go version go1.27.5 linux/amd64",
			es: "Verificado: go version go1.27.5 linux/amd64",
		},
		{
			name: "shadowed", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/local/go/bin/go", status: StatusShadowed,
			cmds: map[string]cmdResult{"/usr/local/go/bin/go": {out: versionLine("go1.27.0")}},
			en: lines(
				"Warning: Go was installed to /opt/go/bin/go, but 'go' on your PATH resolves to /usr/local/go/bin/go (go1.27.0).",
				"Ensure /opt/go/bin appears before /usr/local/go/bin in your PATH."),
			es: lines(
				"Advertencia: Go se instaló en /opt/go/bin/go, pero el comando 'go' en su PATH apunta a /usr/local/go/bin/go (go1.27.0).",
				"Asegúrese de que /opt/go/bin aparezca antes que /usr/local/go/bin en su variable PATH."),
		},
		{
			name: "shadowed by a go that cannot say its version", l: linux, target: Target{GOROOT: "/opt/go"}, path: "/usr/local/go/bin/go", status: StatusShadowed,
			cmds: map[string]cmdResult{"/usr/local/go/bin/go": {err: errExit}},
			en: lines(
				"Warning: Go was installed to /opt/go/bin/go, but 'go' on your PATH resolves to /usr/local/go/bin/go, whose version could not be read.",
				"Ensure /opt/go/bin appears before /usr/local/go/bin in your PATH."),
			es: lines(
				"Advertencia: Go se instaló en /opt/go/bin/go, pero el comando 'go' en su PATH apunta a /usr/local/go/bin/go, cuya versión no se pudo leer.",
				"Asegúrese de que /opt/go/bin aparezca antes que /usr/local/go/bin en su variable PATH."),
		},
		{
			name: "shadowed on windows", l: windows, target: Target{GOROOT: `C:\Go`}, path: windowsBin, status: StatusShadowed,
			cmds: map[string]cmdResult{windowsBin: {out: versionLine("go1.27.0")}},
			en: lines(
				`Warning: Go was installed to C:\Go\bin\go.exe, but 'go' on your PATH resolves to C:\Program Files\Go\bin\go.exe (go1.27.0).`,
				`Ensure C:\Go\bin appears before C:\Program Files\Go\bin in your PATH.`),
		},
		{
			name: "found through a relative PATH entry", l: linux, path: "go", pathErr: &exec.Error{Name: "go", Err: exec.ErrDot}, status: StatusShadowed,
			en: lines(
				"Warning: Go was installed to /usr/local/go/bin/go, but 'go' on your PATH was found through a relative or empty entry (go), which depends on the current directory. It was not run.",
				"Remove that entry from your PATH, or run go-up from another directory: adding the new bin directory to PATH cannot fix it."),
			es: lines(
				"Advertencia: Go se instaló en /usr/local/go/bin/go, pero el comando 'go' en su PATH se encontró mediante una entrada relativa o vacía (go), que depende del directorio actual. No se ejecutó.",
				"Elimine esa entrada de su PATH o ejecute go-up desde otro directorio: agregar el nuevo directorio bin al PATH no lo soluciona."),
		},
		{
			name: "found through a relative PATH entry on windows", l: windows, path: `.\go.exe`, pathErr: &exec.Error{Name: "go", Err: exec.ErrDot}, status: StatusShadowed,
			en: lines(
				`Warning: Go was installed to C:\Program Files\Go\bin\go.exe, but 'go' on your PATH was found through a relative or empty entry (.\go.exe), which depends on the current directory. It was not run.`,
				"Remove that entry from your PATH, or run go-up from another directory: adding the new bin directory to PATH cannot fix it."),
			es: lines(
				`Advertencia: Go se instaló en C:\Program Files\Go\bin\go.exe, pero el comando 'go' en su PATH se encontró mediante una entrada relativa o vacía (.\go.exe), que depende del directorio actual. No se ejecutó.`,
				"Elimine esa entrada de su PATH o ejecute go-up desde otro directorio: agregar el nuevo directorio bin al PATH no lo soluciona."),
		},
		{
			name: "reboot required", l: windows, target: Target{RebootRequired: true, Installer: true}, status: StatusRebootRequired,
			en: "Go was installed (go1.27.5), but Windows must restart to finish the installation. Restart your computer, then run 'go version' to verify it.",
			es: "Go se instaló (go1.27.5), pero Windows debe reiniciarse para completar la instalación. Reinicie su equipo y luego ejecute 'go version' para verificarlo.",
		},
		with(missing(linux), "missing with bash", bash, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.bashrc"), exportLine),
			lines(fmt.Sprintf(esHead, linuxBin), fmt.Sprintf(esPosix, "~/.bashrc"), exportLine)),
		with(missing(linux), "missing with zsh", zsh, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.zshrc"), exportLine), ""),
		with(missing(darwin), "missing with bash on macOS", bash, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.bash_profile"), exportLine), ""),
		with(missing(linux), "missing with a login zsh", []string{"SHELL=-zsh"}, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.zshrc"), exportLine), ""),
		with(missing(darwin), "missing on macOS without SHELL", nil, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.zshrc"), exportLine),
			lines(fmt.Sprintf(esHead, linuxBin), fmt.Sprintf(esPosix, "~/.zshrc"), exportLine)),
		with(missing(darwin), "missing with fish on macOS", []string{"SHELL=/opt/homebrew/bin/fish"}, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), enFish, fishLine), ""),
		with(missing(linux), "missing with another shell", []string{"SHELL=/bin/sh"}, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.profile"), exportLine), ""),
		with(missing(linux), "missing without a shell", nil, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enPosix, "~/.profile"), exportLine), ""),
		with(missing(linux), "missing with fish", fish, Target{},
			lines(fmt.Sprintf(enHead, linuxBin), enFish, fishLine),
			lines(fmt.Sprintf(esHead, linuxBin), esFish, fishLine)),
		with(missing(windows), "missing on windows", nil, Target{},
			lines(fmt.Sprintf(enHead, windowsBin), fmt.Sprintf(enWindows, `C:\Program Files\Go\bin`), psLine, enRefresh),
			lines(fmt.Sprintf(esHead, windowsBin), fmt.Sprintf(esWindows, `C:\Program Files\Go\bin`), psLine, esRefresh)),
		with(missing(windows), "missing on windows ignores SHELL", fish, Target{},
			lines(fmt.Sprintf(enHead, windowsBin), fmt.Sprintf(enWindows, `C:\Program Files\Go\bin`), psLine, enRefresh), ""),
		with(missing(darwin), "missing after the pkg", zsh, Target{Installer: true},
			lines(fmt.Sprintf(enHead, linuxBin), fmt.Sprintf(enNewTerm, "/usr/local/go/bin"), fmt.Sprintf(enPosix, "~/.zshrc"), exportLine),
			lines(fmt.Sprintf(esHead, linuxBin), fmt.Sprintf(esNewTerm, "/usr/local/go/bin"), fmt.Sprintf(esPosix, "~/.zshrc"), exportLine)),
		with(missing(windows), "missing after the msi", nil, Target{Installer: true},
			lines(fmt.Sprintf(enHead, windowsBin), fmt.Sprintf(enNewTerm, `C:\Program Files\Go\bin`), fmt.Sprintf(enWindows, `C:\Program Files\Go\bin`), psLine, enRefresh),
			lines(fmt.Sprintf(esHead, windowsBin), fmt.Sprintf(esNewTerm, `C:\Program Files\Go\bin`), fmt.Sprintf(esWindows, `C:\Program Files\Go\bin`), psLine, esRefresh)),
	}
}

// verify runs Verify for the case on a fake system.
func (c guidanceCase) verify(t *testing.T) Result {
	t.Helper()
	f := newFake(c.l.goos)
	f.env = c.env
	f.path = c.path
	f.pathErr = c.pathErr
	if c.path == "" {
		f.pathErr = exec.ErrNotFound
	}
	if c.target.GOROOT == "" {
		c.target.GOROOT = c.l.goroot
	}
	if c.target.Version == "" {
		c.target.Version = target
	}
	v := f.verifier()
	f.cmd(v.target().Join(c.target.GOROOT, "bin", v.target().GoExe()), versionLine(target))
	for bin, r := range c.cmds {
		f.cmds[bin+" version"] = r
	}
	res, err := v.Verify(t.Context(), c.target)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if res.Status != c.status {
		t.Fatalf("Status = %q, want %q", res.Status, c.status)
	}
	return res
}

func newLocalizer(t *testing.T, locale i18n.Locale) *i18n.Localizer {
	t.Helper()
	loc, err := i18n.New(locale)
	if err != nil {
		t.Fatalf("i18n.New(%q) failed: %v", locale, err)
	}
	return loc
}

// catalog returns a localizer for English whose messages are the given ones.
func catalog(t *testing.T, messages map[string]string) *i18n.Localizer {
	t.Helper()
	data, err := json.Marshal(messages)
	if err != nil {
		t.Fatalf("encode catalog: %v", err)
	}
	loc, err := i18n.NewFromFS(fstest.MapFS{"locales/en.json": {Data: data}}, i18n.LocaleEN)
	if err != nil {
		t.Fatalf("i18n.NewFromFS failed: %v", err)
	}
	return loc
}

func TestGuidance(t *testing.T) {
	t.Parallel()

	for _, tc := range guidanceCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res := tc.verify(t)
			for _, l := range []struct {
				locale i18n.Locale
				want   string
			}{{i18n.LocaleEN, tc.en}, {i18n.LocaleES419, tc.es}} {
				got, err := res.Guidance(newLocalizer(t, l.locale))
				if err != nil {
					t.Fatalf("Guidance(%s) failed: %v", l.locale, err)
				}
				switch {
				case l.want != "" && got != l.want:
					t.Errorf("Guidance(%s) =\n%s\nwant\n%s", l.locale, got, l.want)
				case l.want == "" && got == "":
					t.Errorf("Guidance(%s) is empty", l.locale)
				}
			}
		})
	}
}

// TestGuidanceUsesEveryCatalogKey checks that the cases above reach each verify.* message
// of the catalogs, so that none is dead and none is missing: a catalog whose messages are
// their own keys shows which ones Guidance picked.
func TestGuidanceUsesEveryCatalogKey(t *testing.T) {
	t.Parallel()

	var catalogKeys []string
	for _, k := range newLocalizer(t, i18n.LocaleEN).Keys() {
		if strings.HasPrefix(k, "verify.") {
			catalogKeys = append(catalogKeys, k)
		}
	}
	identity := make(map[string]string, len(catalogKeys))
	for _, k := range catalogKeys {
		identity[k] = k
	}
	loc := catalog(t, identity)

	used := map[string]bool{}
	for _, tc := range guidanceCases() {
		got, err := tc.verify(t).Guidance(loc)
		if err != nil {
			t.Fatalf("%s: Guidance failed: %v", tc.name, err)
		}
		for line := range strings.SplitSeq(got, "\n") {
			if !strings.HasPrefix(line, "  ") { // the rest are the commands
				used[line] = true
			}
		}
	}
	var usedKeys []string
	for k := range used {
		usedKeys = append(usedKeys, k)
	}
	slices.Sort(usedKeys)
	if !slices.Equal(usedKeys, catalogKeys) {
		t.Errorf("keys used by Guidance:\n  %q\nverify.* keys in the catalog:\n  %q", usedKeys, catalogKeys)
	}
}

func TestGuidanceErrors(t *testing.T) {
	t.Parallel()

	empty := catalog(t, map[string]string{"unrelated": "x"})
	onlyHead := catalog(t, map[string]string{"verify.path_missing": "head"})
	tests := []struct {
		name string
		res  Result
		loc  *i18n.Localizer
		want error // nil means any error
	}{
		{name: "no localizer", res: Result{Status: StatusOK}},
		{name: "a status that has no guidance", res: Result{}, loc: empty},
		{name: "ok without its message", res: Result{Status: StatusOK}, loc: empty, want: i18n.ErrMessageNotFound},
		{name: "reboot without its message", res: Result{Status: StatusRebootRequired}, loc: empty, want: i18n.ErrMessageNotFound},
		{name: "shadow without its message", res: Result{Status: StatusShadowed, PathVersion: "go1.27.0"}, loc: empty, want: i18n.ErrMessageNotFound},
		{name: "shadow of unknown version without its message", res: Result{Status: StatusShadowed}, loc: empty, want: i18n.ErrMessageNotFound},
		{name: "missing go without its first message", res: Result{Status: StatusPathMissing}, loc: empty, want: i18n.ErrMessageNotFound},
		{name: "missing go without the way to add it", res: Result{Status: StatusPathMissing}, loc: onlyHead, want: i18n.ErrMessageNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.res.Guidance(tc.loc)
			if err == nil {
				t.Fatalf("Guidance succeeded with %q, want an error", got)
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("error = %v, want one wrapping %v", err, tc.want)
			}
			if got != "" {
				t.Errorf("Guidance returned %q with its error, want nothing", got)
			}
		})
	}
}

func TestAddPathCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		dir  string
		fn   func(string) string
		want string
	}{
		{name: "posix", dir: "/usr/local/go/bin", fn: posixAddPath, want: `export PATH="$PATH:/usr/local/go/bin"`},
		{name: "posix with spaces", dir: "/home/u/my go/bin", fn: posixAddPath, want: `export PATH="$PATH:/home/u/my go/bin"`},
		{name: "posix escapes the characters that are special in double quotes", dir: "/a\\b\"c$d`e", fn: posixAddPath, want: "export PATH=\"$PATH:/a\\\\b\\\"c\\$d\\`e\""},
		{name: "posix keeps single quotes", dir: "/home/o'brien/go/bin", fn: posixAddPath, want: `export PATH="$PATH:/home/o'brien/go/bin"`},
		{name: "fish appends", dir: "/usr/local/go/bin", fn: fishAddPath, want: `fish_add_path --append '/usr/local/go/bin'`},
		{name: "fish escapes backslashes and single quotes", dir: `/a\b'c`, fn: fishAddPath, want: `fish_add_path --append '/a\\b\'c'`},
		{name: "fish keeps double quotes and dollars", dir: `/a"b$c`, fn: fishAddPath, want: `fish_add_path --append '/a"b$c'`},
		{
			name: "powershell", dir: `C:\Program Files\Go\bin`, fn: powershellAddPath,
			want: `$dir = 'C:\Program Files\Go\bin'; $key = 'HKCU:\Environment'; ` +
				`$path = (Get-Item $key).GetValue('Path', '', 'DoNotExpandEnvironmentNames').TrimEnd(';'); ` +
				`if (-not ($path -split ';' | Where-Object { $_.TrimEnd('\') -eq $dir.TrimEnd('\') })) { ` +
				`Set-ItemProperty -Path $key -Name Path -Type ExpandString -Value $(if ($path) { $path + ';' + $dir } else { $dir }) }`,
		},
		{name: "powershell keeps double quotes and dollars", dir: `C:\a"b$c`, fn: powershellAddPath, want: powershellFor(`C:\a"b$c`)},
		// PowerShell reads all of these as single quotes, so each is doubled.
		{name: "powershell doubles the ASCII single quote", dir: `C:\O'Brien`, fn: powershellAddPath, want: powershellFor(`C:\O''Brien`)},
		{name: "powershell doubles the left single quotation mark", dir: "C:\\O\u2018Brien", fn: powershellAddPath, want: powershellFor("C:\\O\u2018\u2018Brien")},
		{name: "powershell doubles the right single quotation mark", dir: "C:\\O\u2019Brien", fn: powershellAddPath, want: powershellFor("C:\\O\u2019\u2019Brien")},
		{name: "powershell doubles the single low-9 quotation mark", dir: "C:\\O\u201aBrien", fn: powershellAddPath, want: powershellFor("C:\\O\u201a\u201aBrien")},
		{name: "powershell doubles the single high-reversed-9 quotation mark", dir: "C:\\O\u201bBrien", fn: powershellAddPath, want: powershellFor("C:\\O\u201b\u201bBrien")},
		{name: "powershell doubles every one of them", dir: "'\u2018\u2019\u201a\u201b", fn: powershellAddPath, want: powershellFor("''\u2018\u2018\u2019\u2019\u201a\u201a\u201b\u201b")},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.fn(tc.dir); got != tc.want {
				t.Errorf("command for %q = %s, want %s", tc.dir, got, tc.want)
			}
		})
	}
}

// TestPowershellAddPathNeverRewritesThePath pins what the command leaves alone: it must
// not go through the .NET or setx routes, which expand %VARIABLES% in the user's Path or
// truncate it, and must read the raw value.
func TestPowershellAddPathNeverRewritesThePath(t *testing.T) {
	t.Parallel()

	cmd := powershellAddPath(`C:\Go\bin`)
	for _, want := range []string{
		"GetValue('Path', '', 'DoNotExpandEnvironmentNames')",
		"-Type ExpandString",
		"if (-not (",
		"TrimEnd(';')",
		"if ($path)",
	} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	for _, banned := range []string{"setx", "SetEnvironmentVariable", "$env:Path"} {
		if strings.Contains(strings.ToLower(cmd), strings.ToLower(banned)) {
			t.Errorf("command contains %q:\n%s", banned, cmd)
		}
	}
	if strings.Contains(cmd, "\n") {
		t.Errorf("command spans several lines, want one that can be pasted:\n%s", cmd)
	}
}

func TestStartupFile(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goos  string
		shell string
		want  string
	}{
		{goos: "linux", shell: "zsh", want: "~/.zshrc"},
		{goos: "darwin", shell: "zsh", want: "~/.zshrc"},
		{goos: "linux", shell: "bash", want: "~/.bashrc"},
		{goos: "darwin", shell: "bash", want: "~/.bash_profile"},
		{goos: "linux", want: "~/.profile"},
		{goos: "darwin", want: "~/.profile"},
	}

	for _, tc := range tests {
		t.Run(tc.goos+"/"+tc.shell, func(t *testing.T) {
			t.Parallel()
			if got := startupFile(tc.goos, tc.shell); got != tc.want {
				t.Errorf("startupFile(%q, %q) = %q, want %q", tc.goos, tc.shell, got, tc.want)
			}
		})
	}
}
