package install

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Leftovers are what an interrupted run leaves next to GOROOT, found by their names.
type Leftovers struct {
	// Backups are .go-up-backup-<name>+* directories, which may hold the previous installation.
	// They are never deleted automatically.
	Backups []string
	// Staging are .go-up-staging-<name>+* directories, which hold nothing of value.
	Staging []string
}

// FindLeftovers lists the backup and staging directories of interrupted runs next to goroot, as
// absolute paths in name order. Only those of this GOROOT count: their names carry the name of
// the directory (see leftoverTag), so that what was left for ~/sdk/go1.27 does not stand in the
// way of ~/sdk/go1.28. A link at goroot is followed, and the leftovers are next to the
// directory it points to. When goroot is missing or empty and a backup exists, the previous
// installation is only in the backup and the error is ErrLeftoverBackup, together with the
// leftovers found.
func FindLeftovers(goroot string) (Leftovers, error) {
	abs, err := filepath.Abs(goroot)
	if err != nil {
		return Leftovers{}, installFailed("locate "+goroot, err)
	}
	resolved, exists, err := resolveGOROOT(abs)
	if err != nil {
		return Leftovers{}, err
	}
	missing := !exists
	if exists {
		if missing, err = isEmptyDir(resolved); err != nil {
			return Leftovers{}, installFailed("read "+resolved, err)
		}
	}
	left, err := scanLeftovers(resolved)
	if err != nil {
		return Leftovers{}, err
	}
	if missing && len(left.Backups) > 0 {
		return left, left.backupError()
	}
	return left, nil
}

// maxTagBytes bounds the name of GOROOT in the names of its leftovers.
const maxTagBytes = 64

// leftoverTag is what ties the leftovers of a GOROOT to it: its name, with every character that
// is not a letter, a digit, a dot, an underscore or a hyphen replaced by an underscore and cut
// to maxTagBytes, followed by a plus sign. The plus sign cannot be in the name, so the tag of
// go1.27 is not the beginning of that of go1.27-beta.
func leftoverTag(goroot string) string {
	var b strings.Builder
	for _, r := range filepath.Base(goroot) {
		if b.Len() == maxTagBytes {
			break
		}
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String() + "+"
}

// scanLeftovers lists the leftover directories of goroot, which is resolved, next to it.
func scanLeftovers(goroot string) (Leftovers, error) {
	parent, tag := filepath.Dir(goroot), leftoverTag(goroot)
	entries, err := os.ReadDir(parent)
	if err != nil {
		return Leftovers{}, installFailed("read "+parent, err)
	}
	var left Leftovers
	for _, e := range entries {
		switch {
		case !e.IsDir():
		case strings.HasPrefix(e.Name(), backupPrefix+tag):
			left.Backups = append(left.Backups, filepath.Join(parent, e.Name()))
		case strings.HasPrefix(e.Name(), stagingPrefix+tag):
			left.Staging = append(left.Staging, filepath.Join(parent, e.Name()))
		}
	}
	return left, nil
}

func (l Leftovers) warnings() []ArchiveWarning {
	var warnings []ArchiveWarning
	for _, b := range l.Backups {
		warnings = append(warnings, ArchiveWarning{Code: ArchiveWarnLeftoverBackup, Detail: b})
	}
	for _, s := range l.Staging {
		warnings = append(warnings, ArchiveWarning{Code: ArchiveWarnLeftoverStaging, Detail: s})
	}
	return warnings
}

func (l Leftovers) backupError() error {
	return fmt.Errorf("%w: %s", ErrLeftoverBackup, strings.Join(l.Backups, ", "))
}

// backupName returns a path next to goroot for the backup of the previous installation. The
// random part makes a clash with an existing name practically impossible.
func backupName(goroot string) string {
	return filepath.Join(filepath.Dir(goroot), backupPrefix+leftoverTag(goroot)+rand.Text())
}

// restoreTarget is what stands where a backup is to be put back.
type restoreTarget int

const (
	// restoreFree: nothing is there.
	restoreFree restoreTarget = iota
	// restoreEmptyDir: an empty directory, which a move would put the backup inside of.
	restoreEmptyDir
	// restoreOccupied: files, a link or something that cannot be told.
	restoreOccupied
)

// RestoreCommand returns the shell command that puts backup back as goroot, for the system
// go-up runs on: a POSIX command, or PowerShell on Windows. What is at goroot is looked at,
// because moving a directory onto one that exists puts it inside, not in its place: an empty
// directory is removed first, in the same command. When something else is there, such as a
// tree that is only partly removed after a failed rollback, occupied is true and the command
// is only right once the user has looked at it and removed or moved it; nothing is ever
// printed that deletes files.
func RestoreCommand(backup, goroot string) (command string, occupied bool) {
	target := restoreOccupied
	switch info, err := os.Lstat(goroot); {
	case errors.Is(err, fs.ErrNotExist):
		target = restoreFree
	case err == nil && info.IsDir():
		if empty, err := isEmptyDir(goroot); err == nil && empty {
			target = restoreEmptyDir
		}
	}
	return restoreCommand(runtime.GOOS, backup, goroot, target), target == restoreOccupied
}

func restoreCommand(goos, backup, goroot string, target restoreTarget) string {
	if goos == "windows" {
		move := "Move-Item -LiteralPath " + psQuote(backup) + " -Destination " + psQuote(goroot)
		if target == restoreEmptyDir {
			return "Remove-Item -LiteralPath " + psQuote(goroot) + "; " + move
		}
		return move
	}
	move := "mv -- " + shellQuote(backup) + " " + shellQuote(goroot)
	if target == restoreEmptyDir {
		return "rmdir -- " + shellQuote(goroot) + " && " + move
	}
	return move
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// psQuote quotes s as a PowerShell string that is taken literally. PowerShell treats the
// typographic single quotes as quotes too, and each is escaped by doubling it.
func psQuote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		b.WriteRune(r)
		if r == '\'' || r == '\u2018' || r == '\u2019' || r == '\u201a' || r == '\u201b' {
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}
