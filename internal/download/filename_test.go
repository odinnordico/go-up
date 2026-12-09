package download

import "testing"

func TestValidateFilename(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		file    string
		wantErr bool
	}{
		{name: "release archive", file: "go1.27.5.linux-amd64.tar.gz"},
		{name: "windows installer", file: "go1.27.5.windows-arm64.msi"},
		{name: "release candidate", file: "go1.28rc1.darwin-arm64.pkg"},
		{name: "underscore", file: "go_1.27.zip"},
		{name: "leading dot", file: ".hidden"},
		{name: "device name as a prefix of a longer stem", file: "console.tar.gz"},
		{name: "device name followed by digits beyond the reserved range", file: "COM10.zip"},
		{name: "COM followed by a letter", file: "COMA.zip"},
		{name: "LPT followed by a letter", file: "LPTX.zip"},
		{name: "empty", file: "", wantErr: true},
		{name: "dot", file: ".", wantErr: true},
		{name: "dot dot", file: "..", wantErr: true},
		{name: "trailing dot", file: "go1.27.5.", wantErr: true},
		{name: "unix separator", file: "dir/go.tar.gz", wantErr: true},
		{name: "windows separator", file: `dir\go.tar.gz`, wantErr: true},
		{name: "parent traversal", file: "../go.tar.gz", wantErr: true},
		{name: "absolute path", file: "/etc/passwd", wantErr: true},
		{name: "drive letter", file: "C:go.zip", wantErr: true},
		{name: "alternate data stream", file: "go.zip:stream", wantErr: true},
		{name: "space", file: "go 1.27.zip", wantErr: true},
		{name: "trailing space", file: "go.zip ", wantErr: true},
		{name: "tab", file: "go\t.zip", wantErr: true},
		{name: "NUL byte", file: "go\x00.zip", wantErr: true},
		{name: "DEL", file: "go\x7f.zip", wantErr: true},
		{name: "non-ASCII", file: "gö.zip", wantErr: true},
		{name: "wildcard", file: "go*.zip", wantErr: true},
		{name: "question mark", file: "go?.zip", wantErr: true},
		{name: "quote", file: `go".zip`, wantErr: true},
		{name: "less-than", file: "go<.zip", wantErr: true},
		{name: "greater-than", file: "go>.zip", wantErr: true},
		{name: "pipe", file: "go|x.zip", wantErr: true},
		{name: "CON", file: "CON", wantErr: true},
		{name: "con lower case", file: "con", wantErr: true},
		{name: "NUL with an extension", file: "NUL.tar.gz", wantErr: true},
		{name: "PRN", file: "PRN.txt", wantErr: true},
		{name: "AUX", file: "Aux.zip", wantErr: true},
		{name: "COM1", file: "COM1", wantErr: true},
		{name: "COM9 with an extension", file: "com9.msi", wantErr: true},
		{name: "COM0", file: "COM0", wantErr: true},
		{name: "LPT1", file: "LPT1.pkg", wantErr: true},
		{name: "LPT9", file: "lpt9", wantErr: true},
		{name: "LPT0", file: "LPT0", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateFilename(tc.file)
			if (err != nil) != tc.wantErr {
				t.Errorf("validateFilename(%q) = %v, want error: %v", tc.file, err, tc.wantErr)
			}
		})
	}
}
