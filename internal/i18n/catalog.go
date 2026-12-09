package i18n

import (
	"bytes"
	"embed"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"text/template"
)

//go:embed locales/*.json
var embeddedLocales embed.FS

// ErrMessageNotFound indicates that a translation key does not exist in the catalog.
var ErrMessageNotFound = errors.New("message key not found")

// Localizer formats localized messages and templates for a single canonical Locale.
type Localizer struct {
	locale    Locale
	templates map[string]*template.Template
}

// New loads the embedded message catalog for the requested locale.
func New(locale Locale) (*Localizer, error) {
	return NewFromFS(embeddedLocales, locale)
}

// NewFromFS loads the message catalog from fsys at locales/<locale>.json, decoding it
// with encoding/json/v2 (which rejects duplicate keys and invalid UTF-8) and pre-parsing
// every message as a strict text/template.
func NewFromFS(fsys fs.FS, locale Locale) (*Localizer, error) {
	if fsys == nil {
		return nil, errors.New("i18n: filesystem is nil")
	}

	canonical, err := ParseLocale(string(locale))
	if err != nil {
		return nil, err
	}

	path := fmt.Sprintf("locales/%s.json", canonical)
	f, err := fsys.Open(path)
	if err != nil {
		return nil, fmt.Errorf("i18n: open catalog %s: %w", path, err)
	}
	defer f.Close()

	var raw map[string]string
	if err := json.UnmarshalRead(f, &raw); err != nil {
		return nil, fmt.Errorf("i18n: decode catalog %s: %w", path, err)
	}
	if len(raw) == 0 {
		return nil, fmt.Errorf("i18n: catalog %s contains no messages", path)
	}

	templates := make(map[string]*template.Template, len(raw))
	for key, msg := range raw {
		if key == "" {
			return nil, fmt.Errorf("i18n: catalog %s contains an empty key", path)
		}
		if msg == "" {
			return nil, fmt.Errorf("i18n: catalog %s key %q has an empty message", path, key)
		}
		tmpl, err := template.New(key).Option("missingkey=error").Parse(msg)
		if err != nil {
			return nil, fmt.Errorf("i18n: parse template %s[%q]: %w", path, key, err)
		}
		templates[key] = tmpl
	}

	return &Localizer{
		locale:    canonical,
		templates: templates,
	}, nil
}

// Locale returns the canonical locale of the loaded catalog.
func (l *Localizer) Locale() Locale {
	return l.locale
}

// HasKey reports whether key exists in the loaded catalog.
func (l *Localizer) HasKey(key string) bool {
	_, ok := l.templates[key]
	return ok
}

// Keys returns all message keys in sorted order.
func (l *Localizer) Keys() []string {
	keys := slices.Collect(maps.Keys(l.templates))
	slices.Sort(keys)
	return keys
}

// Format renders the localized template for key with data.
func (l *Localizer) Format(key string, data any) (string, error) {
	tmpl, ok := l.templates[key]
	if !ok {
		return "", fmt.Errorf("%w: %q", ErrMessageNotFound, key)
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, data); err != nil {
		return "", fmt.Errorf("i18n: execute template %q: %w", key, err)
	}
	return buf.String(), nil
}

// Text renders a localized message template that requires no template data.
func (l *Localizer) Text(key string) (string, error) {
	return l.Format(key, nil)
}
