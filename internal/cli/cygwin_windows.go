package cli

import (
	"encoding/binary"
	"os"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// isCygwinTerminal reports whether f is a pipe whose name is that of the terminal of Cygwin or
// MSYS2 (cygwinPTYName).
func isCygwinTerminal(f *os.File) bool {
	h := windows.Handle(f.Fd())
	if t, err := windows.GetFileType(h); err != nil || t != windows.FILE_TYPE_PIPE {
		return false
	}
	// FILE_NAME_INFO: the length of the name in bytes, then the name in UTF-16, unterminated.
	buf := make([]byte, 4+2*windows.MAX_PATH)
	if err := windows.GetFileInformationByHandleEx(h, windows.FileNameInfo, &buf[0], uint32(len(buf))); err != nil {
		return false
	}
	name := make([]uint16, min(int(binary.LittleEndian.Uint32(buf)), len(buf)-4)/2)
	for i := range name {
		name[i] = binary.LittleEndian.Uint16(buf[4+2*i:])
	}
	return cygwinPTYName.MatchString(string(utf16.Decode(name)))
}
