package verify

import "testing"

func TestShell(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		goos  string
		shell string
		want  string
	}{
		{name: "bash", goos: "linux", shell: "/bin/bash", want: "bash"},
		{name: "zsh on macOS", goos: "darwin", shell: "/bin/zsh", want: "zsh"},
		{name: "fish", goos: "linux", shell: "/usr/local/bin/fish", want: "fish"},
		{name: "a name without a directory", goos: "linux", shell: "bash", want: "bash"},
		{name: "a version in the directory", goos: "linux", shell: "/opt/bash-5.2/bin/bash", want: "bash"},
		{name: "sh", goos: "linux", shell: "/bin/sh"},
		{name: "another shell", goos: "linux", shell: "/bin/tcsh"},
		{name: "a name that starts like a known shell", goos: "linux", shell: "/bin/bashful"},
		{name: "a login shell is named with a leading dash", goos: "darwin", shell: "-zsh", want: "zsh"},
		{name: "a login bash", goos: "linux", shell: "-bash", want: "bash"},
		{name: "a login fish with a directory", goos: "linux", shell: "/usr/bin/-fish", want: "fish"},
		{name: "a login sh is still unknown", goos: "linux", shell: "-sh"},
		{name: "only one dash is removed", goos: "linux", shell: "--zsh"},
		{name: "not set", goos: "linux"},
		{name: "not set on macOS, where zsh is the default", goos: "darwin", want: "zsh"},
		{name: "set to something else on macOS", goos: "darwin", shell: "/bin/sh"},
		{name: "set to an unknown shell on macOS", goos: "darwin", shell: "/usr/local/bin/xonsh"},
		{name: "set to bash on macOS", goos: "darwin", shell: "/bin/bash", want: "bash"},
		{name: "not set on Windows", goos: "windows"},
		{name: "Git Bash on Windows is still Windows", goos: "windows", shell: "/usr/bin/bash"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := &Verifier{goos: tc.goos}
			if tc.shell != "" {
				v.env = []string{"SHELL=" + tc.shell}
			}
			if got := v.shell(); got != tc.want {
				t.Errorf("shell() = %q, want %q", got, tc.want)
			}
		})
	}
}
