package cli

import "regexp"

// cygwinPTYName matches the name of the pipe through which the terminal of Cygwin or MSYS2
// (mintty in Git Bash, for example) connects a Windows program in place of a console, as
// GetFileInformationByHandleEx reports it: \msys-<hex>-pty<N>-from-master for the input,
// -to-master for the output. It is the rule of github.com/mattn/go-isatty.
var cygwinPTYName = regexp.MustCompile(`^\\(cygwin|msys)-[0-9a-fA-F]+-pty[0-9]+-(from|to)-master$`)
