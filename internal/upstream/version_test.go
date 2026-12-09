package upstream

import (
	"errors"
	"testing"
)

func TestNormalizeVersion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{name: "canonical release", input: "go1.27.5", want: "go1.27.5"},
		{name: "missing go prefix", input: "1.27.5", want: "go1.27.5"},
		{name: "bare language version gets patch zero", input: "go1.27", want: "go1.27.0"},
		{name: "bare language version without prefix", input: "1.27", want: "go1.27.0"},
		{name: "pre-1.21 feed name", input: "go1.20", want: "go1.20.0"},
		{name: "pre-1.21 name equals its explicit patch zero", input: "go1.20.0", want: "go1.20.0"},
		{name: "first Go release", input: "go1", want: "go1.0"},
		{name: "release candidate is not a bare language version", input: "go1.27rc1", want: "go1.27rc1"},
		{name: "release candidate without prefix", input: "1.28rc1", want: "go1.28rc1"},
		{name: "beta", input: "go1.27beta1", want: "go1.27beta1"},
		{name: "surrounding whitespace is trimmed", input: " go1.27.5\n", want: "go1.27.5"},
		{name: "custom suffix is preserved", input: "go1.23.4-custom", want: "go1.23.4-custom"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := NormalizeVersion(tc.input)
			if err != nil {
				t.Fatalf("NormalizeVersion(%q) failed: %v", tc.input, err)
			}
			if got != tc.want {
				t.Fatalf("NormalizeVersion(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestNormalizeVersionUnrecognized(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "blank", input: "  \t"},
		{name: "development build", input: "devel go1.28-abc1234"},
		{name: "development marker alone", input: "devel"},
		{name: "development suffix that go/version accepts", input: "go1.28-devel_abc1234"},
		{name: "not a version", input: "banana"},
		{name: "prefix only", input: "go"},
		{name: "v prefix", input: "v1.27.5"},
		{name: "uppercase prefix", input: "GO1.27.5"},
		{name: "leading zero", input: "go1.027.5"},
		{name: "pre-1.21 release candidate form", input: "go1.9.2rc2"},
		{name: "trailing experiment field", input: "go1.27.0 X:boringcrypto"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := NormalizeVersion(tc.input)
			if !errors.Is(err, ErrInvalidVersion) {
				t.Fatalf("NormalizeVersion(%q) = (%q, %v), want error wrapping %v", tc.input, got, err, ErrInvalidVersion)
			}
		})
	}
}
