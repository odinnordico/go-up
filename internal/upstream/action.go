package upstream

import (
	"go/version"
	"strings"
)

// Action is what go-up must do to move the local Go installation to the target version.
type Action string

const (
	// ActionNone leaves the installation as it is.
	ActionNone Action = "none"
	// ActionInstall installs Go where none is present.
	ActionInstall Action = "install"
	// ActionUpgrade replaces an older installation.
	ActionUpgrade Action = "upgrade"
	// ActionDowngrade replaces a newer installation; it requires an explicit target.
	ActionDowngrade Action = "downgrade"
	// ActionReplace replaces an unrecognized installation; it requires an explicit target.
	ActionReplace Action = "replace"
	// ActionReinstall reinstalls the version that is already installed; it requires Force.
	ActionReinstall Action = "reinstall"
)

// ActionOptions carries the flags that change how the installed and target versions
// are resolved.
type ActionOptions struct {
	// Explicit reports that the target was requested with --go-version instead of
	// being the latest stable release.
	Explicit bool
	// Force reinstalls the target when it is already installed.
	Force bool
}

// ResolveAction compares the installed version with the target and returns the action
// to take, following the table in docs/DESIGN.md §3.2.
//
// installed is the version text reported by the local Go, or empty when Go is not
// installed. A value that cannot be normalized (a development build, for example) is
// unrecognized: it is reported but not replaced, unless the target is explicit.
// target must be a valid version; otherwise the error wraps ErrInvalidVersion.
func ResolveAction(installed, target string, opts ActionOptions) (Action, error) {
	want, err := NormalizeVersion(target)
	if err != nil {
		return "", err
	}

	if strings.TrimSpace(installed) == "" {
		return ActionInstall, nil
	}

	have, err := NormalizeVersion(installed)
	if err != nil {
		if opts.Explicit {
			return ActionReplace, nil
		}
		return ActionNone, nil
	}

	switch cmp := version.Compare(have, want); {
	case cmp < 0:
		return ActionUpgrade, nil
	case cmp == 0:
		if opts.Force {
			return ActionReinstall, nil
		}
		return ActionNone, nil
	default:
		if opts.Explicit {
			return ActionDowngrade, nil
		}
		return ActionNone, nil
	}
}
