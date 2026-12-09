package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunStub(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		args         []string
		env          map[string]string
		windowsLangs []string
		wantCode     int
		wantStdout   string
		wantStderr   string
	}{
		{
			name:       "defaults to English",
			args:       nil,
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "lang flag selects Spanish",
			args:       []string{"--lang", "es-419"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "env fallback selects Spanish",
			args:       nil,
			env:        map[string]string{"LANG": "es_MX.UTF-8"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:         "Spanish Windows UI without variables selects Spanish",
			windowsLangs: []string{"es-MX"},
			wantCode:     ExitOK,
			wantStdout:   "configuración regional activa: es-419",
		},
		{
			name:         "Spanish Windows UI localizes argument errors",
			args:         []string{"--lang=fr"},
			windowsLangs: []string{"es-MX"},
			wantCode:     ExitError,
			wantStderr:   `Idioma no compatible "fr"`,
		},
		{
			name:       "short flag with separate value",
			args:       []string{"-l", "es"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "short flag with equals value",
			args:       []string{"-l=es"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "short flag with attached value",
			args:       []string{"-les"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "short flag closing a boolean group",
			args:       []string{"-ycfhl", "es"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "attached value inside a boolean group",
			args:       []string{"-ylen", "--check"},
			env:        map[string]string{"LANG": "es_MX.UTF-8"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "last language flag wins",
			args:       []string{"--lang", "es", "--lang=en"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "overridden invalid value is not an error",
			args:       []string{"--lang=fr", "-l", "es"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "double dash ends flag parsing",
			args:       []string{"--", "-l", "es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "attached mode value is not read as language flag",
			args:       []string{"-minstaller"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "value consumed by another flag is not read as language flag",
			args:       []string{"--goroot", "--lang=es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "lang flag after a subcommand",
			args:       []string{"check", "-l", "es"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "later flag without a value keeps the language",
			args:       []string{"-l", "es", "--goroot"},
			wantCode:   ExitOK,
			wantStdout: "configuración regional activa: es-419",
		},
		{
			name:       "short mode flag consumes a separate value",
			args:       []string{"-m", "-l", "es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "mode flag consumes the next argument",
			args:       []string{"--mode", "--lang=es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "go-version flag consumes the next argument",
			args:       []string{"--go-version", "--lang=es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "bare equals sign is the attached value",
			args:       []string{"-l=", "es"},
			wantCode:   ExitError,
			wantStderr: `Unsupported language "="`,
		},
		{
			name:       "unknown shorthand hides the rest of its group",
			args:       []string{"-xl", "es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "positional argument is not a shorthand group",
			args:       []string{"l", "es"},
			wantCode:   ExitOK,
			wantStdout: "active locale: en",
		},
		{
			name:       "invalid lang returns error",
			args:       []string{"--lang=fr"},
			wantCode:   ExitError,
			wantStderr: `Unsupported language "fr"`,
		},
		{
			name:       "empty explicit lang returns localized error",
			args:       []string{"--lang", ""},
			env:        map[string]string{"LANG": "es_MX.UTF-8"},
			wantCode:   ExitError,
			wantStderr: `Idioma no compatible ""`,
		},
		{
			name:       "missing lang flag value returns error",
			args:       []string{"--lang"},
			wantCode:   ExitError,
			wantStderr: "Flag --lang requires an argument.",
		},
		{
			name:       "missing short flag value in a group returns localized error",
			args:       []string{"-yl"},
			env:        map[string]string{"LANG": "es_MX.UTF-8"},
			wantCode:   ExitError,
			wantStderr: "La opción -l requiere un argumento.",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			getenv := func(key string) string {
				return tc.env[key]
			}
			windowsLangs := func() ([]string, error) {
				return tc.windowsLangs, nil
			}
			code := run(tc.args, strings.NewReader(""), &stdout, &stderr, getenv, windowsLangs)
			if code != tc.wantCode {
				t.Fatalf("exit code = %d, want %d (stdout=%q stderr=%q)", code, tc.wantCode, stdout.String(), stderr.String())
			}
			if tc.wantStdout != "" && !strings.Contains(stdout.String(), tc.wantStdout) {
				t.Fatalf("stdout = %q, want substring %q", stdout.String(), tc.wantStdout)
			}
			if tc.wantStderr != "" && !strings.Contains(stderr.String(), tc.wantStderr) {
				t.Fatalf("stderr = %q, want substring %q", stderr.String(), tc.wantStderr)
			}
		})
	}
}
