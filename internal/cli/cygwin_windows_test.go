package cli

import (
	"fmt"
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// pipeClient creates the named pipe \\.\pipe\name and returns the end that a program started
// by the terminal of Cygwin or MSYS2 reads.
func pipeClient(t *testing.T, name string) *os.File {
	t.Helper()
	path, err := windows.UTF16PtrFromString(`\\.\pipe\` + name)
	if err != nil {
		t.Fatal(err)
	}
	server, err := windows.CreateNamedPipe(path, windows.PIPE_ACCESS_DUPLEX|windows.FILE_FLAG_FIRST_PIPE_INSTANCE, windows.PIPE_TYPE_BYTE, 1, 512, 512, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = windows.CloseHandle(server) })
	client, err := windows.CreateFile(path, windows.GENERIC_READ, 0, nil, windows.OPEN_EXISTING, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	f := os.NewFile(uintptr(client), name)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

func TestIsCygwinTerminal(t *testing.T) {
	t.Parallel()

	// A name of its own for each run, since a pipe name can be created only once.
	id := fmt.Sprintf("%x", time.Now().UnixNano())
	if !isTerminal(pipeClient(t, "msys-"+id+"-pty0-from-master")) {
		t.Error("the input of the terminal of MSYS2 is not a terminal")
	}
	if isTerminal(pipeClient(t, "go-up-"+id+"-pty0-from-master")) {
		t.Error("another named pipe is a terminal")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = r.Close(), w.Close() })
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	for _, file := range []*os.File{r, f} {
		if isTerminal(file) {
			t.Errorf("%s is a terminal", file.Name())
		}
	}
}
