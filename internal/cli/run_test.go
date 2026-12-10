package cli

import (
	"bytes"
	"runtime"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

// TestRun runs the entry point of main, with the real environment of the process. It is not
// parallel: Run sets the message cobra shows on Windows when go-up is started from Explorer.
func TestRun(t *testing.T) {
	t.Setenv("GO_UP_LANG", "es-419")

	var stdout, stderr bytes.Buffer
	if code := Run([]string{"version", "--json"}, strings.NewReader(""), &stdout, &stderr); code != ExitOK || stderr.Len() != 0 {
		t.Fatalf("Run(version --json) = %d, stderr %q", code, stderr.String())
	}
	var info buildInfo
	decodeOne(t, stdout.String(), &info)
	if info.GoVersion != runtime.Version() || info.OS != runtime.GOOS || info.Version == "" {
		t.Fatalf("version = %+v", info)
	}
	if !strings.HasPrefix(cobra.MousetrapHelpText, "Esta es una herramienta de línea de comandos.") {
		t.Fatalf("MousetrapHelpText = %q, want the message in the language of the environment", cobra.MousetrapHelpText)
	}

	// The privileged step is install.RunPrivileged, which answers a request it cannot read with
	// its document.
	stdout.Reset()
	if code := Run([]string{"__install"}, strings.NewReader(""), &stdout, &stderr); code != ExitOK {
		t.Fatalf("Run(__install) = %d, stderr %q", code, stderr.String())
	}
	if !strings.HasPrefix(stdout.String(), `{"status":"error"`) {
		t.Fatalf("Run(__install) wrote %q, want the document of the privileged step", stdout.String())
	}

	// The rules of the flags are those of the system go-up runs on.
	if runtime.GOOS == "linux" {
		stdout.Reset()
		stderr.Reset()
		if code := Run([]string{"--mode=installer"}, strings.NewReader(""), &stdout, &stderr); code != ExitError || !strings.HasPrefix(stderr.String(), "El modo installer no está disponible en Linux") {
			t.Fatalf("Run(--mode=installer) = %d, stderr %q; want unsupported_mode", code, stderr.String())
		}
	}
}
