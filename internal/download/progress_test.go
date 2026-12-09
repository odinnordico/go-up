package download

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/odinnordico/go-up/internal/i18n"
)

const mib = 1 << 20

func localizer(t *testing.T, locale i18n.Locale) *i18n.Localizer {
	t.Helper()
	loc, err := i18n.New(locale)
	if err != nil {
		t.Fatalf("load %s catalog: %v", locale, err)
	}
	return loc
}

// countingWriter records what is written and can be made to fail.
type countingWriter struct {
	out    strings.Builder
	writes int
	err    error
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.writes++
	if w.err != nil {
		return 0, w.err
	}
	return w.out.Write(p)
}

func TestReporter(t *testing.T) {
	t.Parallel()

	const total = 100 * mib
	type update struct{ downloaded, total int64 }
	line := func(pct int) update { return update{int64(pct) * total / 100, total} }

	tests := []struct {
		name    string
		locale  i18n.Locale
		tty     bool
		updates []update
		closed  bool // call Close before comparing
		want    string
	}{
		{
			name: "plain output prints every tenth of the file", locale: i18n.LocaleEN,
			updates: []update{line(0), line(5), line(10), line(15), line(19), line(20), line(100)},
			want: "Downloading go.tar.gz... 0% (0.0 MiB of 100.0 MiB)\n" +
				"Downloading go.tar.gz... 10% (10.0 MiB of 100.0 MiB)\n" +
				"Downloading go.tar.gz... 20% (20.0 MiB of 100.0 MiB)\n" +
				"Downloading go.tar.gz... 100% (100.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "plain output prints once when a report skips several tenths", locale: i18n.LocaleEN,
			updates: []update{line(0), line(35), line(36), line(100)},
			want: "Downloading go.tar.gz... 0% (0.0 MiB of 100.0 MiB)\n" +
				"Downloading go.tar.gz... 35% (35.0 MiB of 100.0 MiB)\n" +
				"Downloading go.tar.gz... 100% (100.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "plain output has nothing to finish", locale: i18n.LocaleEN,
			updates: []update{line(0), line(30)}, closed: true,
			want: "Downloading go.tar.gz... 0% (0.0 MiB of 100.0 MiB)\n" +
				"Downloading go.tar.gz... 30% (30.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "terminal rewrites one line and ends it at 100%", locale: i18n.LocaleEN, tty: true,
			updates: []update{line(0), line(50), line(100)},
			want: "\rDownloading go.tar.gz... 0% (0.0 MiB of 100.0 MiB)" +
				"\rDownloading go.tar.gz... 50% (50.0 MiB of 100.0 MiB)" +
				"\rDownloading go.tar.gz... 100% (100.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "terminal output left open is ended by Close", locale: i18n.LocaleEN, tty: true,
			updates: []update{line(0), line(30)}, closed: true,
			want: "\rDownloading go.tar.gz... 0% (0.0 MiB of 100.0 MiB)" +
				"\rDownloading go.tar.gz... 30% (30.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "terminal output ended at 100% gets no second newline", locale: i18n.LocaleEN, tty: true,
			updates: []update{line(50), line(100)}, closed: true,
			want: "\rDownloading go.tar.gz... 50% (50.0 MiB of 100.0 MiB)" +
				"\rDownloading go.tar.gz... 100% (100.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "Close without any report writes nothing", locale: i18n.LocaleEN, tty: true, closed: true,
		},
		{
			name: "Spanish", locale: i18n.LocaleES419,
			updates: []update{line(50)},
			want:    "Descargando go.tar.gz... 50% (50.0 MiB de 100.0 MiB)\n",
		},
		{
			name: "more bytes than expected counts as 100%", locale: i18n.LocaleEN,
			updates: []update{{2 * total, total}},
			want:    "Downloading go.tar.gz... 100% (100.0 MiB of 100.0 MiB)\n",
		},
		{
			name: "a report without a total is ignored", locale: i18n.LocaleEN,
			updates: []update{{5, 0}, {5, -1}},
		},
		{
			name: "fractions of a mebibyte", locale: i18n.LocaleEN,
			updates: []update{{mib + mib/2, 3 * mib}},
			want:    "Downloading go.tar.gz... 50% (1.5 MiB of 3.0 MiB)\n",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var out strings.Builder
			r := newReporter(&out, localizer(t, tc.locale), "go.tar.gz", tc.tty)
			for _, u := range tc.updates {
				r.Update(u.downloaded, u.total)
			}
			if tc.closed {
				if err := r.Close(); err != nil {
					t.Fatalf("Close failed: %v", err)
				}
			}
			if got := out.String(); got != tc.want {
				t.Errorf("output =\n%q\nwant\n%q", got, tc.want)
			}
		})
	}
}

func TestReporterCloseIsIdempotent(t *testing.T) {
	t.Parallel()

	var out strings.Builder
	r := newReporter(&out, localizer(t, i18n.LocaleEN), "go.tar.gz", true)
	r.Update(0, 10)
	for range 2 {
		if err := r.Close(); err != nil {
			t.Fatalf("Close failed: %v", err)
		}
	}
	if got := strings.Count(out.String(), "\n"); got != 1 {
		t.Errorf("newlines = %d, want 1 in %q", got, out.String())
	}
}

func TestReporterErrors(t *testing.T) {
	t.Parallel()

	t.Run("a failing writer is reported by Close and not written to again", func(t *testing.T) {
		t.Parallel()
		w := &countingWriter{err: errDisk}
		r := newReporter(w, localizer(t, i18n.LocaleEN), "go.tar.gz", false)
		r.Update(0, 10)
		r.Update(10, 10)
		if err := r.Close(); !errors.Is(err, errDisk) {
			t.Errorf("Close = %v, want the write error", err)
		}
		if w.writes != 1 {
			t.Errorf("writes = %d, want 1 (the first failure stops the output)", w.writes)
		}
	})

	t.Run("an open line is not ended on a writer that already failed", func(t *testing.T) {
		t.Parallel()
		w := &countingWriter{}
		r := newReporter(w, localizer(t, i18n.LocaleEN), "go.tar.gz", true)
		r.Update(0, 10)
		w.err = errDisk
		r.Update(5, 10)
		if err := r.Close(); !errors.Is(err, errDisk) {
			t.Errorf("Close = %v, want the write error", err)
		}
		if w.writes != 2 {
			t.Errorf("writes = %d, want 2: one that worked and one that failed", w.writes)
		}
	})

	t.Run("a failure while ending the line is reported", func(t *testing.T) {
		t.Parallel()
		w := &countingWriter{}
		r := newReporter(w, localizer(t, i18n.LocaleEN), "go.tar.gz", true)
		r.Update(0, 10)
		w.err = errDisk
		if err := r.Close(); !errors.Is(err, errDisk) {
			t.Errorf("Close = %v, want the write error", err)
		}
	})

	t.Run("a nil localizer is reported by Close and does not panic", func(t *testing.T) {
		t.Parallel()
		for _, tty := range []bool{false, true} {
			var out strings.Builder
			r := newReporter(&out, nil, "go.tar.gz", tty)
			r.Update(0, 10)
			r.Update(10, 10)
			if err := r.Close(); err == nil {
				t.Errorf("tty=%v: Close = nil, want an error about the missing localizer", tty)
			}
			if out.Len() != 0 {
				t.Errorf("tty=%v: output = %q, want none", tty, out.String())
			}
		}
		if err := NewReporter(&strings.Builder{}, nil, "go.tar.gz").Close(); err == nil {
			t.Error("NewReporter with a nil localizer: Close = nil, want an error")
		}
	})

	t.Run("a catalog without the message is reported by Close", func(t *testing.T) {
		t.Parallel()
		fsys := fstest.MapFS{"locales/en.json": {Data: []byte(`{"other.key": "x"}`)}}
		loc, err := i18n.NewFromFS(fsys, i18n.LocaleEN)
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		r := newReporter(&out, loc, "go.tar.gz", false)
		r.Update(0, 10)
		if err := r.Close(); !errors.Is(err, i18n.ErrMessageNotFound) {
			t.Errorf("Close = %v, want ErrMessageNotFound", err)
		}
		if out.Len() != 0 {
			t.Errorf("output = %q, want none", out.String())
		}
	})
}

func TestIsTerminal(t *testing.T) {
	t.Parallel()

	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = devNull.Close() })

	regular, err := os.Create(filepath.Join(t.TempDir(), "out.txt"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = regular.Close() })

	closed, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	_ = closed.Close()

	tests := []struct {
		name string
		w    io.Writer
		want bool
	}{
		{name: "character device", w: devNull, want: true},
		{name: "regular file", w: regular},
		{name: "closed device", w: closed},
		{name: "not a file", w: &strings.Builder{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTerminal(tc.w); got != tc.want {
				t.Errorf("isTerminal = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNewReporterDetectsTheTerminal(t *testing.T) {
	t.Parallel()

	loc := localizer(t, i18n.LocaleEN)
	if r := NewReporter(&strings.Builder{}, loc, "x"); r.tty {
		t.Error("a strings.Builder is not a terminal")
	}
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = devNull.Close() })
	if r := NewReporter(devNull, loc, "x"); !r.tty {
		t.Error("a character device must be treated as a terminal")
	}
}
