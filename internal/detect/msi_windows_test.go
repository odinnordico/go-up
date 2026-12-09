//go:build windows

package detect

import "testing"

// TestMSIInstallLocationsSmoke runs the real Windows Installer queries. The
// machine may or may not have the official Go MSI, so only the absence of
// errors is checked. A product that records no install location is logged
// (run with -v): on a machine with the official MSI installed it means Detect
// reports installer_location_missing instead of recognizing the MSI.
func TestMSIInstallLocationsSmoke(t *testing.T) {
	for _, code := range msiUpgradeCodes {
		locations, err := msiInstallLocations(code)
		if err != nil {
			t.Fatalf("msiInstallLocations(%s) failed: %v", code, err)
		}
		for _, l := range locations {
			if l == "" {
				t.Logf("msiInstallLocations(%s): a product records no InstallLocation", code)
			}
		}
	}
}
