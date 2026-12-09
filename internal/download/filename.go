package download

import (
	"errors"
	"fmt"
	"strings"
)

// validateFilename reports why name cannot be the name of a file in the workspace.
//
// It is stricter than upstream's check and portable on purpose: the same name must be
// safe to create on Windows, where a trailing dot is dropped, a colon opens an alternate
// data stream and device names such as NUL are files in every directory. Only printable
// ASCII is accepted, which also leaves no room for look-alike characters.
func validateFilename(name string) error {
	if name == "" {
		return errors.New("empty file name")
	}
	for i := range len(name) {
		c := name[i]
		if c <= ' ' || c >= 0x7f || strings.IndexByte(`<>:"/\|?*`, c) >= 0 {
			return fmt.Errorf("file name %q contains a character that is not allowed", name)
		}
	}
	if strings.HasSuffix(name, ".") {
		return fmt.Errorf("file name %q ends with a dot", name)
	}
	// Windows reserves a device name whatever extension follows it.
	if stem, _, _ := strings.Cut(name, "."); isReservedDeviceName(stem) {
		return fmt.Errorf("file name %q is a reserved device name", name)
	}
	return nil
}

// isReservedDeviceName reports whether stem, compared without regard to case, is one of
// the names that Windows reserves: CON, PRN, AUX, NUL, COM0 to COM9 and LPT0 to LPT9.
func isReservedDeviceName(stem string) bool {
	switch upper := strings.ToUpper(stem); {
	case upper == "CON", upper == "PRN", upper == "AUX", upper == "NUL":
		return true
	case len(upper) == len("COM1") && (strings.HasPrefix(upper, "COM") || strings.HasPrefix(upper, "LPT")):
		return upper[3] >= '0' && upper[3] <= '9'
	}
	return false
}
