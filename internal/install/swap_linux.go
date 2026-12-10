package install

import "golang.org/x/sys/unix"

// syncDisks asks the system to write everything it holds in memory to disk. It is best effort:
// one call, and no flush file by file, so that the new tree is on disk before the backup goes.
// On Linux sync(2) returns nothing.
func syncDisks() { unix.Sync() }
