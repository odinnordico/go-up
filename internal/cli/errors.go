package cli

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/odinnordico/go-up/internal/download"
	"github.com/odinnordico/go-up/internal/install"
	"github.com/odinnordico/go-up/internal/upstream"
	"github.com/odinnordico/go-up/internal/verify"
)

// Codes of the errors that go-up reports (CLI.md §5.3).
const (
	codeArtifactNotFound      = "artifact_not_found"
	codeChecksumMismatch      = "checksum_mismatch"
	codeConfirmationRequired  = "confirmation_required"
	codeElevationRequired     = "elevation_required"
	codeFilesystem            = "filesystem_error"
	codeInstallFailed         = "install_failed"
	codeInternal              = "internal_error"
	codeInterrupted           = "interrupted"
	codeInvalidArguments      = "invalid_arguments"
	codeLeftoverBackup        = "leftover_backup"
	codeNetwork               = "network"
	codePackageManagerManaged = "package_manager_managed"
	codeRollbackFailed        = "rollback_failed"
	codeUnsafeGOROOT          = "unsafe_goroot"
	codeUnsupportedMode       = "unsupported_mode"
	codeVerificationFailed    = "verification_failed"
	codeVersionNotFound       = "version_not_found"
)

// codedError is an error that go-up describes itself, such as one in its arguments: its code
// and its localized message.
type codedError struct {
	code    string
	message string
}

func (e *codedError) Error() string { return e.message }

// errorCodes maps the sentinel errors of the other packages to a code and a message, which
// shows the error's own text as {{.Detail}}. The first match wins, since an error can wrap
// several: a failed rollback matters more than anything else, since the user must restore the
// backup; an interruption explains whatever failed after it; and the other sentinels are more
// telling than ErrInstallFailed, which they are reported together with.
var errorCodes = []struct {
	err  error
	code string
	key  string
}{
	{install.ErrRollbackFailed, codeRollbackFailed, "error.rollback_failed"},
	{context.Canceled, codeInterrupted, "error.interrupted"},
	{install.ErrElevationRequired, codeElevationRequired, "error.elevation_required"},
	{install.ErrUnsafeGOROOT, codeUnsafeGOROOT, "error.unsafe_goroot"},
	{install.ErrLeftoverBackup, codeLeftoverBackup, "error.leftover_backup"},
	{install.ErrVerificationFailed, codeVerificationFailed, "error.verification_failed"},
	{verify.ErrVerificationFailed, codeVerificationFailed, "error.verification_failed"},
	// Also the private copy of the privileged step.
	{download.ErrChecksumMismatch, codeChecksumMismatch, "error.checksum_mismatch"},
	{install.ErrInstallerBusy, codeInstallFailed, "error.installer_busy"},
	// Also ErrInvalidArchive and a native installer's *InstallerExitError.
	{install.ErrInstallFailed, codeInstallFailed, "error.install_failed"},
	{upstream.ErrNetwork, codeNetwork, "error.network"},
	{download.ErrNetwork, codeNetwork, "error.network"},
	{upstream.ErrVersionNotFound, codeVersionNotFound, "error.version_not_found"},
	{upstream.ErrArtifactNotFound, codeArtifactNotFound, "error.artifact_not_found"},
	// The published name, digest, size or URL of the file cannot be used, which upstream also
	// reports as ErrArtifactNotFound when it selects a file: there is no file to install.
	{download.ErrInvalidArtifact, codeArtifactNotFound, "error.artifact_not_found"},
	{upstream.ErrInvalidVersion, codeInvalidArguments, "error.invalid_arguments"},
}

// describe returns the code and the localized message of err: those of the first sentinel in
// errorCodes that err wraps; filesystem_error for a local file operation that failed, which the
// other packages report as the operating system's error, with no sentinel; and internal_error
// for anything else, which none of them is meant to return.
func (a *app) describe(err error) (code, message string) {
	var coded *codedError
	if errors.As(err, &coded) {
		return coded.code, coded.message
	}
	detail := map[string]string{"Detail": detailOf(err)}
	for _, e := range errorCodes {
		if errors.Is(err, e.err) {
			return e.code, a.msg(e.key, detail)
		}
	}
	if isFileError(err) {
		return codeFilesystem, a.msg("error.filesystem_error", detail)
	}
	return codeInternal, a.msg("error.internal_error", detail)
}

// isFileError reports whether err is the operating system's error for a file operation, or the
// privileged step's permission_denied, which it reports as fs.ErrPermission.
func isFileError(err error) bool {
	var (
		pathErr    *fs.PathError
		linkErr    *os.LinkError
		syscallErr *os.SyscallError
	)
	return errors.As(err, &pathErr) || errors.As(err, &linkErr) || errors.As(err, &syscallErr) || errors.Is(err, fs.ErrPermission)
}

// detailOf returns the text of err without the texts of the sentinels it wraps that it starts
// with, which the message says in its own words: "installation failed: extract: …" becomes
// "extract: …".
func detailOf(err error) string {
	text := err.Error()
	for trimmed := true; trimmed; {
		trimmed = false
		for _, e := range errorCodes {
			if rest, ok := strings.CutPrefix(text, e.err.Error()+": "); ok && errors.Is(err, e.err) {
				text, trimmed = rest, true
			}
		}
	}
	return text
}

// errorDocument is the error output of CLI.md §5.3.
type errorDocument struct {
	Status  string `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// fail reports err, as a JSON document on stdout with --json and as a message on stderr
// without it, and returns the exit status of an error.
func (a *app) fail(err error) int {
	code, message := a.describe(err)
	if !a.json {
		fmt.Fprintln(a.sys.stderr, message)
		return ExitError
	}
	if err := writeJSON(a.sys.stdout, errorDocument{Status: "error", Code: code, Message: message}); err != nil {
		// stdout is gone; stderr is the only place left.
		fmt.Fprintln(a.sys.stderr, message)
	}
	return ExitError
}

// writeJSON writes v to w as one indented JSON document, or nothing if v cannot be encoded, so
// that stdout never holds a partial document. Invalid UTF-8, as in an argument echoed by an
// error message, is written as U+FFFD instead of failing the document.
func writeJSON(w io.Writer, v any) error {
	var b bytes.Buffer
	if err := json.MarshalWrite(&b, v, jsontext.WithIndent("  "), jsontext.AllowInvalidUTF8(true)); err != nil {
		return err
	}
	b.WriteByte('\n')
	_, err := w.Write(b.Bytes())
	return err
}
