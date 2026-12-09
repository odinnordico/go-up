//go:build windows

package detect

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	modMsi                      = windows.NewLazySystemDLL("msi.dll")
	procMsiEnumRelatedProductsW = modMsi.NewProc("MsiEnumRelatedProductsW")
	procMsiGetProductInfoW      = modMsi.NewProc("MsiGetProductInfoW")
)

// errorUnknownProperty is ERROR_UNKNOWN_PROPERTY, which x/sys does not define.
const errorUnknownProperty syscall.Errno = 1608

const (
	productCodeChars    = 39 // "{GUID}" plus the terminating NUL
	maxProductInfoTries = 3
)

// msiInstallLocations returns the install location of every installed product
// related to upgradeCode, using MsiEnumRelatedProductsW and MsiGetProductInfoW.
// A product without a recorded location yields an empty string, so the caller
// can tell that a product exists even though it cannot be matched to a GOROOT.
func msiInstallLocations(upgradeCode string) ([]string, error) {
	if err := procMsiEnumRelatedProductsW.Find(); err != nil {
		return nil, err
	}
	if err := procMsiGetProductInfoW.Find(); err != nil {
		return nil, err
	}
	code, err := windows.UTF16PtrFromString(upgradeCode)
	if err != nil {
		return nil, err
	}

	var locations []string
	for index := uint32(0); ; index++ {
		var product [productCodeChars]uint16
		r, _, _ := procMsiEnumRelatedProductsW.Call(
			uintptr(unsafe.Pointer(code)), 0, uintptr(index), uintptr(unsafe.Pointer(&product[0])))
		switch errno := syscall.Errno(r); errno {
		case 0:
		case windows.ERROR_NO_MORE_ITEMS:
			return locations, nil
		default:
			return nil, fmt.Errorf("MsiEnumRelatedProducts: %w", errno)
		}

		location, err := msiProductInstallLocation(&product[0])
		if err != nil {
			return nil, err
		}
		locations = append(locations, location)
	}
}

// msiProductInstallLocation reads the InstallLocation property of an installed
// product, which the official Go MSI sets from its install directory.
func msiProductInstallLocation(product *uint16) (string, error) {
	property, err := windows.UTF16PtrFromString("InstallLocation")
	if err != nil {
		return "", err
	}
	size := uint32(windows.MAX_PATH)
	for range maxProductInfoTries {
		buf := make([]uint16, size+1)
		n := uint32(len(buf))
		r, _, _ := procMsiGetProductInfoW.Call(
			uintptr(unsafe.Pointer(product)), uintptr(unsafe.Pointer(property)),
			uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
		switch errno := syscall.Errno(r); errno {
		case 0:
			return windows.UTF16ToString(buf[:n]), nil
		case errorUnknownProperty:
			return "", nil
		case windows.ERROR_MORE_DATA:
			size = n // the length needed, without the terminating NUL
		default:
			return "", fmt.Errorf("MsiGetProductInfo: %w", errno)
		}
	}
	return "", fmt.Errorf("MsiGetProductInfo: %w", windows.ERROR_MORE_DATA)
}
