//go:build !unix

package install

import "io/fs"

// ownerOf cannot tell who owns a file here, and nothing runs as root to need it.
func ownerOf(fs.FileInfo) (int, bool) { return 0, false }
