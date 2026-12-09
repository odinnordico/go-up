package download

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/odinnordico/go-up/internal/i18n"
)

// Reporter renders download progress as localized text. Its Update method is meant to
// be Downloader.Progress; go-up leaves Progress nil in --json mode so that nothing is
// written.
//
// On a terminal it keeps one line up to date with a carriage return, and never emits
// escape sequences, which legacy Windows consoles print literally. Anywhere else, such
// as a CI log, it prints a new line for every tenth of the file.
//
// Errors of the writer or of the catalog do not interrupt the download: the first one is
// kept, further output stops, and Close returns it. A Reporter is not safe for
// concurrent use.
type Reporter struct {
	w    io.Writer
	loc  *i18n.Localizer
	name string
	tty  bool

	lastTenth int  // plain output: the last tenth printed, -1 before the first
	open      bool // terminal: the line being rewritten has no newline yet
	err       error
}

// NewReporter returns a Reporter that writes to w, usually os.Stderr, messages about the
// file called filename.
func NewReporter(w io.Writer, loc *i18n.Localizer, filename string) *Reporter {
	return newReporter(w, loc, filename, isTerminal(w))
}

func newReporter(w io.Writer, loc *i18n.Localizer, filename string, tty bool) *Reporter {
	r := &Reporter{w: w, loc: loc, name: filename, tty: tty, lastTenth: -1}
	if loc == nil {
		r.err = errors.New("download: no localizer for the progress messages")
	}
	return r
}

// Update reports that downloaded of total bytes have been received. A total that is not
// positive is ignored.
func (r *Reporter) Update(downloaded, total int64) {
	if r.err != nil || total <= 0 {
		return
	}
	done := min(downloaded, total)
	percent := int(done * 100 / total)
	if !r.tty {
		tenth := percent / 10
		if tenth <= r.lastTenth {
			return
		}
		r.lastTenth = tenth
	}

	msg, err := r.loc.Format("download.progress", map[string]any{
		"File":    r.name,
		"Percent": percent,
		"Done":    formatMiB(done),
		"Total":   formatMiB(total),
	})
	if err != nil {
		r.err = err
		return
	}
	switch {
	case !r.tty:
		msg += "\n"
	case done == total:
		msg = "\r" + msg + "\n"
		r.open = false
	default:
		msg = "\r" + msg
		r.open = true
	}
	if _, err := io.WriteString(r.w, msg); err != nil {
		r.err = err
	}
}

// Close ends the line that is still being rewritten, which is what an interrupted or
// failed download leaves behind, and returns the first error that Reporter met. It is
// safe to call more than once.
func (r *Reporter) Close() error {
	if r.open && r.err == nil {
		r.open = false
		_, r.err = io.WriteString(r.w, "\n")
	}
	return r.err
}

// formatMiB writes a size in mebibytes, as the artifact size is shown elsewhere.
func formatMiB(n int64) string {
	return fmt.Sprintf("%.1f MiB", float64(n)/(1<<20))
}

// isTerminal reports whether w is a character device, which is how a terminal looks to
// os.File.Stat on every platform. It is also true for the null device, where the output
// is discarded anyway.
func isTerminal(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}
