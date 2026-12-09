package upstream

import (
	"errors"
	"testing"
)

func TestResolveAction(t *testing.T) {
	t.Parallel()

	const devel = "devel go1.28-abc1234"

	tests := []struct {
		name      string
		installed string
		target    string
		opts      ActionOptions
		want      Action
	}{
		// Latest stable (no --go-version).
		{name: "latest: not installed", installed: "", target: "go1.27.5", want: ActionInstall},
		{name: "latest: older", installed: "go1.27.0", target: "go1.27.5", want: ActionUpgrade},
		{name: "latest: equal", installed: "go1.27.5", target: "go1.27.5", want: ActionNone},
		{name: "latest: equal with force", installed: "go1.27.5", target: "go1.27.5", opts: ActionOptions{Force: true}, want: ActionReinstall},
		{name: "latest: newer is reported as up to date", installed: "go1.28rc1", target: "go1.27.5", want: ActionNone},
		{name: "latest: newer with force is still up to date", installed: "go1.28rc1", target: "go1.27.5", opts: ActionOptions{Force: true}, want: ActionNone},
		{name: "latest: older with force is still an upgrade", installed: "go1.27.0", target: "go1.27.5", opts: ActionOptions{Force: true}, want: ActionUpgrade},
		{name: "latest: development build is not replaced", installed: devel, target: "go1.27.5", want: ActionNone},
		{name: "latest: development suffix is not replaced", installed: "go1.28-devel_abc1234", target: "go1.27.5", want: ActionNone},
		{name: "latest: invalid version is not replaced", installed: "banana", target: "go1.27.5", want: ActionNone},
		{name: "latest: unrecognized with force is not replaced", installed: devel, target: "go1.27.5", opts: ActionOptions{Force: true}, want: ActionNone},

		// Explicit --go-version.
		{name: "explicit: not installed", installed: "", target: "go1.27.5", opts: ActionOptions{Explicit: true}, want: ActionInstall},
		{name: "explicit: older", installed: "go1.27.0", target: "go1.27.5", opts: ActionOptions{Explicit: true}, want: ActionUpgrade},
		{name: "explicit: equal", installed: "go1.27.5", target: "go1.27.5", opts: ActionOptions{Explicit: true}, want: ActionNone},
		{name: "explicit: equal with force", installed: "go1.27.5", target: "go1.27.5", opts: ActionOptions{Explicit: true, Force: true}, want: ActionReinstall},
		{name: "explicit: older with force is still an upgrade", installed: "go1.27.0", target: "go1.27.5", opts: ActionOptions{Explicit: true, Force: true}, want: ActionUpgrade},
		{name: "explicit: newer is a downgrade", installed: "go1.28rc1", target: "go1.27.5", opts: ActionOptions{Explicit: true}, want: ActionDowngrade},
		{name: "explicit: newer with force is still a downgrade", installed: "go1.28rc1", target: "go1.27.5", opts: ActionOptions{Explicit: true, Force: true}, want: ActionDowngrade},
		{name: "explicit: development build is replaced", installed: devel, target: "go1.27.5", opts: ActionOptions{Explicit: true}, want: ActionReplace},
		{name: "explicit: development build with force is replaced", installed: devel, target: "go1.27.5", opts: ActionOptions{Explicit: true, Force: true}, want: ActionReplace},
		{name: "explicit: invalid version is replaced", installed: "banana", target: "go1.27.5", opts: ActionOptions{Explicit: true}, want: ActionReplace},

		// Normalization applies to both sides.
		{name: "not installed ignores force", installed: "", target: "go1.27.5", opts: ActionOptions{Force: true}, want: ActionInstall},
		{name: "blank installed version means not installed", installed: " \n", target: "go1.27.5", want: ActionInstall},
		{name: "bare language version equals its patch zero", installed: "go1.27", target: "go1.27.0", want: ActionNone},
		{name: "release candidate is older than the bare language target", installed: "go1.27rc1", target: "go1.27", want: ActionUpgrade},
		{name: "bare language version is newer than its release candidate", installed: "go1.27", target: "go1.27rc1", opts: ActionOptions{Explicit: true}, want: ActionDowngrade},
		{name: "pre-1.21 name equals explicit patch zero", installed: "go1.20", target: "1.20.0", want: ActionNone},
		{name: "target without go prefix", installed: "go1.27.0", target: "1.27.5", want: ActionUpgrade},
		{name: "minor version ordering is numeric", installed: "go1.9.2", target: "go1.10.0", want: ActionUpgrade},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ResolveAction(tc.installed, tc.target, tc.opts)
			if err != nil {
				t.Fatalf("ResolveAction(%q, %q, %+v) failed: %v", tc.installed, tc.target, tc.opts, err)
			}
			if got != tc.want {
				t.Fatalf("ResolveAction(%q, %q, %+v) = %q, want %q", tc.installed, tc.target, tc.opts, got, tc.want)
			}
		})
	}
}

func TestResolveActionInvalidTarget(t *testing.T) {
	t.Parallel()

	// The target is validated first, whatever the installed state is: an invalid target
	// must not turn into "install" or "replace".
	tests := []struct {
		name      string
		installed string
		target    string
		opts      ActionOptions
	}{
		{name: "empty target, older installed", installed: "go1.27.0", target: ""},
		{name: "invalid target, older installed", installed: "go1.27.0", target: "banana"},
		{name: "development target, older installed", installed: "go1.27.0", target: "devel go1.28-abc1234"},
		{name: "empty target, not installed", installed: "", target: ""},
		{name: "invalid target, not installed", installed: "", target: "banana"},
		{name: "development target, not installed", installed: "", target: "devel go1.28-abc1234"},
		{name: "invalid target, blank installed", installed: " \n", target: "banana"},
		{name: "invalid target, unrecognized installed", installed: "devel go1.28-abc1234", target: "banana"},
		{name: "invalid target, unrecognized installed, explicit", installed: "devel go1.28-abc1234", target: "banana", opts: ActionOptions{Explicit: true}},
		{name: "invalid target, not installed, explicit and force", installed: "", target: "banana", opts: ActionOptions{Explicit: true, Force: true}},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ResolveAction(tc.installed, tc.target, tc.opts)
			if !errors.Is(err, ErrInvalidVersion) {
				t.Fatalf("ResolveAction(%q, %q, %+v) = (%q, %v), want error wrapping %v", tc.installed, tc.target, tc.opts, got, err, ErrInvalidVersion)
			}
		})
	}
}
