//go:build !linux && !darwin

package install

// syncDisks does nothing where there is no cheap way to flush every file system.
func syncDisks() {}
