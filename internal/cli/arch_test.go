package cli

import (
	"debug/pe"
	"errors"
	"testing"
)

func TestRosettaArch(t *testing.T) {
	errNoSysctl := errors.New("no such sysctl")
	tests := []struct {
		name       string
		goarch     string
		translated uint32
		err        error
		want       string
	}{
		{name: "Apple silicon, arm64 build", goarch: "arm64", translated: 0, want: "arm64"},
		{name: "Apple silicon, amd64 build under Rosetta", goarch: "amd64", translated: 1, want: "arm64"},
		{name: "Intel Mac, amd64 build", goarch: "amd64", translated: 0, want: "amd64"},
		{name: "sysctl missing, as before macOS 11", goarch: "amd64", err: errNoSysctl, want: "amd64"},
		{name: "sysctl missing, arm64 build", goarch: "arm64", err: errNoSysctl, want: "arm64"},
		{name: "a value other than 1 is not translation", goarch: "amd64", translated: 2, want: "amd64"},
		{name: "an error wins over a value", goarch: "amd64", translated: 1, err: errNoSysctl, want: "amd64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := rosettaArch(tt.goarch, func(name string) (uint32, error) {
				if name != "sysctl.proc_translated" {
					return 0, errNoSysctl
				}
				return tt.translated, tt.err
			})
			if got != tt.want {
				t.Errorf("rosettaArch(%q) = %q, want %q", tt.goarch, got, tt.want)
			}
		})
	}
}

func TestMachineArch(t *testing.T) {
	errNoAPI := errors.New("IsWow64Process2 not found")
	tests := []struct {
		name    string
		goarch  string
		machine uint16
		err     error
		want    string
	}{
		{name: "amd64 machine, amd64 build", goarch: "amd64", machine: pe.IMAGE_FILE_MACHINE_AMD64, want: "amd64"},
		{name: "arm64 machine, arm64 build", goarch: "arm64", machine: pe.IMAGE_FILE_MACHINE_ARM64, want: "arm64"},
		{name: "arm64 machine, amd64 build emulated", goarch: "amd64", machine: pe.IMAGE_FILE_MACHINE_ARM64, want: "arm64"},
		{name: "API missing, as before Windows 10 1709", goarch: "amd64", err: errNoAPI, want: "amd64"},
		{name: "API missing, arm64 build", goarch: "arm64", err: errNoAPI, want: "arm64"},
		{name: "an error wins over a machine", goarch: "amd64", machine: pe.IMAGE_FILE_MACHINE_ARM64, err: errNoAPI, want: "amd64"},
		{name: "another machine type, which has no release of go-up", goarch: "amd64", machine: pe.IMAGE_FILE_MACHINE_I386, want: "amd64"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := machineArch(tt.goarch, func() (uint16, error) { return tt.machine, tt.err })
			if got != tt.want {
				t.Errorf("machineArch(%q) = %q, want %q", tt.goarch, got, tt.want)
			}
		})
	}
}
