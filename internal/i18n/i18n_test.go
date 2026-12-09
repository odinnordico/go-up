package i18n

import (
	"bytes"
	"errors"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"text/template/parse"
)

func TestEmbeddedCatalogsParity(t *testing.T) {
	t.Parallel()

	locales := SupportedLocales()
	catalogs := make(map[Locale]*Localizer, len(locales))
	for _, loc := range locales {
		localizer, err := New(loc)
		if err != nil {
			t.Fatalf("New(%q) failed: %v", loc, err)
		}
		if localizer.Locale() != loc {
			t.Fatalf("localizer.Locale() = %q, want %q", localizer.Locale(), loc)
		}
		catalogs[loc] = localizer
	}

	baseLocale := LocaleEN
	baseCatalog := catalogs[baseLocale]
	baseKeys := baseCatalog.Keys()
	if len(baseKeys) == 0 {
		t.Fatal("base catalog has no keys")
	}

	for _, loc := range locales {
		if loc == baseLocale {
			continue
		}
		other := catalogs[loc]
		otherKeys := other.Keys()
		if !slices.Equal(baseKeys, otherKeys) {
			t.Fatalf("key mismatch between %q and %q:\n  base:  %v\n  other: %v", baseLocale, loc, baseKeys, otherKeys)
		}

		for _, key := range baseKeys {
			basePlaceholders := extractPlaceholders(t, baseCatalog.templates[key].Root)
			otherPlaceholders := extractPlaceholders(t, other.templates[key].Root)
			if !maps.Equal(basePlaceholders, otherPlaceholders) {
				t.Fatalf("placeholder mismatch for key %q between %q (%v) and %q (%v)",
					key, baseLocale, sortedMapKeys(basePlaceholders), loc, sortedMapKeys(otherPlaceholders))
			}
		}
	}
}

func TestNewValidationAndJSONv2Strictness(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		locale  Locale
		content []byte
		wantErr string
	}{
		{
			name:    "duplicate JSON keys rejected",
			locale:  LocaleEN,
			content: []byte(`{"greeting":"hello","greeting":"hola"}`),
			wantErr: "duplicate object member name",
		},
		{
			name:    "invalid UTF-8 rejected",
			locale:  LocaleEN,
			content: []byte("{\"greeting\":\"hello\xff\"}"),
			wantErr: "invalid UTF-8",
		},
		{
			name:    "empty object rejected",
			locale:  LocaleEN,
			content: []byte(`{}`),
			wantErr: "contains no messages",
		},
		{
			name:    "null document rejected",
			locale:  LocaleEN,
			content: []byte(`null`),
			wantErr: "contains no messages",
		},
		{
			name:    "empty value rejected",
			locale:  LocaleEN,
			content: []byte(`{"greeting":""}`),
			wantErr: "has an empty message",
		},
		{
			name:    "empty key rejected",
			locale:  LocaleEN,
			content: []byte(`{"":"hello"}`),
			wantErr: "contains an empty key",
		},
		{
			name:    "invalid template syntax rejected",
			locale:  LocaleEN,
			content: []byte(`{"greeting":"Hello {{.Name"}`),
			wantErr: "parse template",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fsys := fstest.MapFS{
				"locales/en.json": &fstest.MapFile{Data: tc.content},
			}
			_, err := NewFromFS(fsys, tc.locale)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("NewFromFS error = %v, want substring %q", err, tc.wantErr)
			}
		})
	}

	if _, err := New(Locale("fr")); !errors.Is(err, ErrInvalidLocale) {
		t.Fatalf("New(\"fr\") error = %v, want %v", err, ErrInvalidLocale)
	}
}

func TestFormatAndStrictMissingKey(t *testing.T) {
	t.Parallel()

	loc, err := New(LocaleES419)
	if err != nil {
		t.Fatalf("New(LocaleES419) failed: %v", err)
	}

	msg, err := loc.Format("error.invalid_lang", map[string]string{"Lang": "fr"})
	if err != nil {
		t.Fatalf("Format failed: %v", err)
	}
	if !strings.Contains(msg, `"fr"`) || !strings.Contains(msg, "es-419") {
		t.Fatalf("unexpected formatted message: %q", msg)
	}

	if _, err := loc.Format("error.invalid_lang", map[string]string{}); err == nil {
		t.Fatal("Format with missing template key unexpectedly succeeded")
	}

	if _, err := loc.Text("missing.key"); !errors.Is(err, ErrMessageNotFound) {
		t.Fatalf("Text(missing.key) error = %v, want %v", err, ErrMessageNotFound)
	}
}

func TestParseLocale(t *testing.T) {
	t.Parallel()

	valid := []struct {
		raw  string
		want Locale
	}{
		{raw: "en", want: LocaleEN},
		{raw: "EN-US", want: LocaleEN},
		{raw: "en_US.UTF-8", want: LocaleEN},
		{raw: "en_GB@euro", want: LocaleEN},
		{raw: "C", want: LocaleEN},
		{raw: "C.UTF-8", want: LocaleEN},
		{raw: "POSIX", want: LocaleEN},
		{raw: "es", want: LocaleES419},
		{raw: "es-419", want: LocaleES419},
		{raw: "es_MX.UTF-8", want: LocaleES419},
		{raw: "es_AR.UTF-8", want: LocaleES419},
		{raw: "es_CO", want: LocaleES419},
		{raw: "  es_419@latin  ", want: LocaleES419},
	}

	for _, tc := range valid {
		got, err := ParseLocale(tc.raw)
		if err != nil {
			t.Errorf("ParseLocale(%q) failed: %v", tc.raw, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseLocale(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	invalid := []string{
		"",
		"   ",
		"fr",
		"pt-BR",
		"esperanto",
		"cs_CZ.UTF-8",
		"ca_ES.UTF-8",
		"es-",
		"-es",
		"es--419",
		"c-419",
		"es@",
		"es.",
	}

	for _, raw := range invalid {
		if got, err := ParseLocale(raw); !errors.Is(err, ErrInvalidLocale) {
			t.Errorf("ParseLocale(%q) = (%q, %v), want error wrapping %v", raw, got, err, ErrInvalidLocale)
		}
	}
}

func TestResolveLocalePrecedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		langFlag    string
		env         map[string]string
		windowsLang []string
		windowsErr  error
		want        Locale
		wantErr     bool
	}{
		{
			name:     "lang flag overrides all environment and OS settings",
			langFlag: "en",
			env: map[string]string{
				"GO_UP_LANG": "es-419",
				"LC_ALL":     "es_MX.UTF-8",
			},
			windowsLang: []string{"es-MX"},
			want:        LocaleEN,
		},
		{
			name:     "invalid lang flag returns validation error",
			langFlag: "fr",
			env: map[string]string{
				"GO_UP_LANG": "es-419",
			},
			wantErr: true,
		},
		{
			name: "GO_UP_LANG overrides POSIX vars and Windows",
			env: map[string]string{
				"GO_UP_LANG": "es",
				"LC_ALL":     "en_US.UTF-8",
			},
			windowsLang: []string{"en-US"},
			want:        LocaleES419,
		},
		{
			name: "LC_ALL overrides LC_MESSAGES and LANG",
			env: map[string]string{
				"LC_ALL":      "en_US.UTF-8",
				"LC_MESSAGES": "es_MX.UTF-8",
				"LANG":        "es_AR.UTF-8",
			},
			want: LocaleEN,
		},
		{
			name: "unsupported LC_ALL falls back silently to en instead of reading LANG",
			env: map[string]string{
				"LC_ALL": "fr_FR.UTF-8",
				"LANG":   "es_MX.UTF-8",
			},
			want: LocaleEN,
		},
		{
			name: "LC_MESSAGES overrides LANG when LC_ALL is empty",
			env: map[string]string{
				"LC_ALL":      "",
				"LC_MESSAGES": "es_AR.UTF-8",
				"LANG":        "C",
			},
			want: LocaleES419,
		},
		{
			name: "LANG POSIX C falls back to en",
			env: map[string]string{
				"LANG": "C",
			},
			windowsLang: []string{"es-MX"},
			want:        LocaleEN,
		},
		{
			name: "LANG es_MX resolves to es-419",
			env: map[string]string{
				"LANG": "es_MX.UTF-8",
			},
			want: LocaleES419,
		},
		{
			name: "empty env vars fall through to Windows UI language list",
			env: map[string]string{
				"GO_UP_LANG": "",
				"LC_ALL":     "   ",
				"LANG":       "",
			},
			windowsLang: []string{"fr-FR", "es-CO", "en-US"},
			want:        LocaleES419,
		},
		{
			name:        "Windows UI error falls back silently to en",
			windowsLang: nil,
			windowsErr:  errors.New("kernel32 unavailable"),
			want:        LocaleEN,
		},
		{
			name:        "Windows unsupported languages fall back to en",
			windowsLang: []string{"ja-JP", "de-DE"},
			want:        LocaleEN,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			getenv := func(key string) string {
				return tc.env[key]
			}
			winFn := func() ([]string, error) {
				return tc.windowsLang, tc.windowsErr
			}

			got, err := ResolveLocale(tc.langFlag, getenv, winFn)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("ResolveLocale returned (%q, nil), want error", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ResolveLocale failed: %v", err)
			}
			if got != tc.want {
				t.Fatalf("ResolveLocale = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseConfirmation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		locale  Locale
		input   string
		want    bool
		wantErr bool
	}{
		{locale: LocaleEN, input: "y", want: true},
		{locale: LocaleEN, input: " YES ", want: true},
		{locale: LocaleEN, input: "n", want: false},
		{locale: LocaleEN, input: "no", want: false},
		{locale: LocaleEN, input: "", want: false},
		{locale: LocaleEN, input: "s", wantErr: true},
		{locale: LocaleEN, input: "sí", wantErr: true},
		{locale: LocaleEN, input: "maybe", wantErr: true},
		{locale: LocaleES419, input: "s", want: true},
		{locale: LocaleES419, input: "si", want: true},
		{locale: LocaleES419, input: " SÍ ", want: true},
		{locale: LocaleES419, input: "y", want: true},
		{locale: LocaleES419, input: "yes", want: true},
		{locale: LocaleES419, input: "n", want: false},
		{locale: LocaleES419, input: "NO", want: false},
		{locale: LocaleES419, input: "  ", want: false},
		{locale: LocaleES419, input: "tal vez", wantErr: true},
	}

	for _, tc := range tests {
		got, err := ParseConfirmation(tc.locale, tc.input)
		if tc.wantErr {
			if !errors.Is(err, ErrInvalidConfirmation) {
				t.Errorf("ParseConfirmation(%q, %q) = (%v, %v), want %v", tc.locale, tc.input, got, err, ErrInvalidConfirmation)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseConfirmation(%q, %q) failed: %v", tc.locale, tc.input, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseConfirmation(%q, %q) = %v, want %v", tc.locale, tc.input, got, tc.want)
		}
	}
}

func TestConfirmInteractive(t *testing.T) {
	t.Parallel()

	esLoc, err := New(LocaleES419)
	if err != nil {
		t.Fatalf("New(LocaleES419) failed: %v", err)
	}

	const invalidMsg = "Por favor responda sí (s) o no (n)."

	tests := []struct {
		name       string
		input      string
		want       bool
		wantErr    error
		wantOutput []string
	}{
		{
			name:       "reprompts on invalid input and accepts sí",
			input:      "tal vez\nsí\n",
			want:       true,
			wantOutput: []string{"[s/N]", invalidMsg},
		},
		{
			name:       "blank line defaults to false",
			input:      "\n",
			wantOutput: []string{"[s/N]"},
		},
		{
			name:    "EOF without input returns io.EOF",
			input:   "",
			wantErr: io.EOF,
		},
		{
			name:       "EOF after invalid answer exits without looping",
			input:      "invalid",
			wantErr:    io.EOF,
			wantOutput: []string{invalidMsg},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			accepted, err := Confirm(strings.NewReader(tc.input), &out, esLoc, "¿Desea continuar?")
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("Confirm error = %v, want %v", err, tc.wantErr)
			}
			if accepted != tc.want {
				t.Fatalf("Confirm = %v, want %v", accepted, tc.want)
			}
			for _, want := range tc.wantOutput {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("output = %q, want substring %q", out.String(), want)
				}
			}
		})
	}
}

func extractPlaceholders(t *testing.T, node parse.Node) map[string]struct{} {
	t.Helper()
	out := make(map[string]struct{})
	collectPlaceholders(node, out)
	return out
}

func collectPlaceholders(node parse.Node, out map[string]struct{}) {
	if node == nil {
		return
	}

	switch n := node.(type) {
	case *parse.ListNode:
		if n == nil {
			return
		}
		for _, child := range n.Nodes {
			collectPlaceholders(child, out)
		}
	case *parse.ActionNode:
		if n == nil {
			return
		}
		collectPlaceholders(n.Pipe, out)
	case *parse.PipeNode:
		if n == nil {
			return
		}
		for _, cmd := range n.Cmds {
			collectPlaceholders(cmd, out)
		}
	case *parse.CommandNode:
		if n == nil {
			return
		}
		for _, arg := range n.Args {
			collectPlaceholders(arg, out)
		}
	case *parse.FieldNode:
		out[n.String()] = struct{}{}
	case *parse.VariableNode:
		if len(n.Ident) > 0 && n.Ident[0] != "$" {
			out[n.String()] = struct{}{}
		}
	case *parse.ChainNode:
		collectPlaceholders(n.Node, out)
	case *parse.IfNode:
		collectPlaceholders(n.Pipe, out)
		collectPlaceholders(n.List, out)
		collectPlaceholders(n.ElseList, out)
	case *parse.RangeNode:
		collectPlaceholders(n.Pipe, out)
		collectPlaceholders(n.List, out)
		collectPlaceholders(n.ElseList, out)
	case *parse.WithNode:
		collectPlaceholders(n.Pipe, out)
		collectPlaceholders(n.List, out)
		collectPlaceholders(n.ElseList, out)
	case *parse.TemplateNode:
		collectPlaceholders(n.Pipe, out)
	}
}

func sortedMapKeys(m map[string]struct{}) []string {
	keys := slices.Collect(maps.Keys(m))
	slices.Sort(keys)
	return keys
}
