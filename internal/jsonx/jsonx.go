// Package jsonx rewrites SDE records for clients that want less than the
// whole record: one language instead of eight, a few fields instead of
// all of them.
package jsonx

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Languages are the keys of a localized SDE string.
var Languages = []string{"de", "en", "es", "fr", "ja", "ko", "ru", "zh"}

// IsLanguage reports whether s is one of Languages.
func IsLanguage(s string) bool { return slices.Contains(Languages, s) }

// Options says how to rewrite a record. The zero value keeps it as is.
type Options struct {
	// Lang replaces every localized string, an object whose keys are all
	// languages, with its text in Lang, or in English when Lang is
	// missing. Empty keeps every language.
	Lang string
	// Fields keeps only these top-level fields, in the record's order.
	// Nil keeps every field.
	Fields []string
}

// Identity reports whether o leaves records unchanged.
func (o Options) Identity() bool { return o.Lang == "" && o.Fields == nil }

// ParseFields splits a comma-separated field list. Empty items are
// dropped; an empty list is an error, since it would select nothing.
func ParseFields(s string) ([]string, error) {
	var out []string
	for f := range strings.SplitSeq(s, ",") {
		if f = strings.TrimSpace(f); f != "" {
			out = append(out, f)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no fields")
	}
	return out, nil
}

// Rewrite appends the record rewritten according to o to dst. Field
// order and number formatting are kept: values are copied as raw JSON
// and only localized objects are rebuilt.
func Rewrite(dst, rec []byte, o Options) ([]byte, error) {
	if o.Identity() {
		return append(dst, rec...), nil
	}
	if o.Fields == nil {
		return collapse(dst, rec, o.Lang)
	}
	dst = append(dst, '{')
	first := true
	var err error
	serr := Members(rec, func(k string, v []byte) bool {
		if !slices.Contains(o.Fields, k) {
			return true
		}
		if !first {
			dst = append(dst, ',')
		}
		first = false
		dst = appendString(dst, k)
		dst = append(dst, ':')
		if o.Lang == "" {
			dst = append(dst, v...)
		} else {
			dst, err = collapse(dst, v, o.Lang)
		}
		return err == nil
	})
	if serr != nil {
		return nil, serr
	}
	if err != nil {
		return nil, err
	}
	return append(dst, '}'), nil
}

// collapse copies a JSON value, replacing localized strings, objects
// whose keys are all languages and whose values are all strings, with
// their text in lang, or else English, or else the first one.
func collapse(dst, raw []byte, lang string) ([]byte, error) {
	i := skipSpace(raw, 0)
	if i >= len(raw) {
		return dst, errSyntax
	}
	switch raw[i] {
	case '[':
		dst = append(dst, '[')
		n := 0
		var err error
		serr := Elements(raw, func(v []byte) bool {
			if n > 0 {
				dst = append(dst, ',')
			}
			n++
			dst, err = collapse(dst, v, lang)
			return err == nil
		})
		if serr != nil {
			return nil, serr
		}
		if err != nil {
			return nil, err
		}
		return append(dst, ']'), nil
	case '{':
	default:
		return append(dst, raw...), nil
	}
	var picked, en, first []byte
	localized, n := true, 0
	if err := Members(raw, func(k string, v []byte) bool {
		n++
		if !IsLanguage(k) || len(v) == 0 || v[0] != '"' {
			localized = false
			return false
		}
		if first == nil {
			first = v
		}
		switch k {
		case lang:
			picked = v
		case "en":
			en = v
		}
		return true
	}); err != nil {
		return nil, err
	}
	if localized && n > 0 {
		switch {
		case picked != nil:
			return append(dst, picked...), nil
		case en != nil:
			return append(dst, en...), nil
		}
		return append(dst, first...), nil
	}
	dst = append(dst, '{')
	m := 0
	var err error
	serr := Members(raw, func(k string, v []byte) bool {
		if m > 0 {
			dst = append(dst, ',')
		}
		m++
		dst = appendString(dst, k)
		dst = append(dst, ':')
		dst, err = collapse(dst, v, lang)
		return err == nil
	})
	if serr != nil {
		return nil, serr
	}
	if err != nil {
		return nil, err
	}
	return append(dst, '}'), nil
}

func appendString(dst []byte, s string) []byte {
	b, _ := json.Marshal(s)
	return append(dst, b...)
}
