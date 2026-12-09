package cli

import (
	"bytes"
	"strings"
	"testing"
)

func TestRunStub(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args       []string
		env        map[string]string
		wantCode   int
		wantStdout string
		wantStderr string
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
			name:       "invalid lang returns usage error",
			args:       []string{"--lang=fr"},
			wantCode:   ExitUsage,
			wantStderr: `Unsupported language "fr"`,
		},
		{
			name:       "empty explicit lang returns localized usage error",
			args:       []string{"--lang", ""},
			env:        map[string]string{"LANG": "es_MX.UTF-8"},
			wantCode:   ExitUsage,
			wantStderr: `Idioma no compatible ""`,
		},
		{
			name:       "missing lang flag value returns usage error",
			args:       []string{"--lang"},
			wantCode:   ExitUsage,
			wantStderr: "--lang requires an argument",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var stdout, stderr bytes.Buffer
			code := run(tc.args, strings.NewReader(""), &stdout, &stderr, func(key string) string {
				return tc.env[key]
			})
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
