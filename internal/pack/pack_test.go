package pack

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

type memFile struct{ bytes.Buffer }

// WriteAt is enough for the header rewrite at offset 0.
func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	b := m.Bytes()
	copy(b[off:], p)
	return len(p), nil
}

func build(t *testing.T) []byte {
	t.Helper()
	var f memFile
	w := NewWriter(&f, Release{Release: "20261124T110633Z", BuildNumber: 3739102, ReleaseDate: "2026-11-24T11:06:33Z"})
	err := w.Add(TableInput{Name: "categories", Key: "categoryID", Kind: KeyInt, Version: "v1", Records: []Record{
		{Int: 6, Data: []byte(`{"categoryID":6,"name":{"en":"Ship"}}`)},
		{Int: 4, Data: []byte(`{"categoryID":4,"name":{"en":"Material"}}`)},
		{Int: -1, Data: []byte(` {"categoryID":-1} `)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	err = w.Add(TableInput{Name: "translationLanguages", Key: "language", Kind: KeyString, Records: []Record{
		{Str: "en", Data: []byte(`{"language":"en","name":"English"}`)},
		{Str: "de", Data: []byte(`{"language":"de","name":"German"}`)},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return f.Bytes()
}

func TestRoundTrip(t *testing.T) {
	p, err := OpenBytes(build(t))
	if err != nil {
		t.Fatal(err)
	}
	if p.Release.BuildNumber != 3739102 || p.Records() != 5 || len(p.Tables()) != 2 {
		t.Fatalf("release %+v, records %d", p.Release, p.Records())
	}
	cat, ok := p.Table("categories")
	if !ok || cat.Key != "categoryID" || cat.Version != "v1" {
		t.Fatalf("categories: %+v %v", cat, ok)
	}
	if b, ok := cat.Get(6); !ok || string(b) != `{"categoryID":6,"name":{"en":"Ship"}}` {
		t.Fatalf("Get(6) = %s %v", b, ok)
	}
	if b, ok := cat.Get(-1); !ok || string(b) != `{"categoryID":-1}` {
		t.Fatalf("Get(-1) = %q %v", b, ok)
	}
	if _, ok := cat.Get(5); ok {
		t.Fatal("Get(5) found")
	}
	for _, k := range []string{"06", "+6", "6.0", " 6", "x"} {
		if _, ok := cat.Find(k); ok {
			t.Errorf("Find(%q) found", k)
		}
	}
	if i, ok := cat.Find("4"); !ok || cat.KeyAt(i) != "4" || cat.IntKeyAt(i) != 4 {
		t.Fatalf("Find(4) = %d %v", i, ok)
	}
	want := "{\"categoryID\":-1}\n{\"categoryID\":4,\"name\":{\"en\":\"Material\"}}\n{\"categoryID\":6,\"name\":{\"en\":\"Ship\"}}\n"
	if got := string(cat.Lines()); got != want {
		t.Fatalf("Lines = %q", got)
	}
	lang, _ := p.Table("translationLanguages")
	if i, ok := lang.Find("en"); !ok || string(lang.Record(i)) != `{"language":"en","name":"English"}` || lang.KeyAt(i) != "en" {
		t.Fatalf("Find(en) = %d %v", i, ok)
	}
	if lang.KeyAt(0) != "de" {
		t.Fatalf("first key %q", lang.KeyAt(0))
	}
	if _, ok := lang.Find("fr"); ok {
		t.Fatal("Find(fr) found")
	}
	if _, ok := lang.FindInt(1); ok {
		t.Fatal("FindInt on a string table")
	}
}

func TestDeterministic(t *testing.T) {
	if !bytes.Equal(build(t), build(t)) {
		t.Fatal("two builds differ")
	}
}

func TestWriterErrors(t *testing.T) {
	cases := map[string][]TableInput{
		"duplicate key": {{Name: "a", Key: "id", Kind: KeyInt, Records: []Record{{Int: 1, Data: []byte(`{}`)}, {Int: 1, Data: []byte(`{}`)}}}},
		"not object":    {{Name: "a", Key: "id", Kind: KeyInt, Records: []Record{{Int: 1, Data: []byte(`[1]`)}}}},
		"two lines":     {{Name: "a", Key: "id", Kind: KeyInt, Records: []Record{{Int: 1, Data: []byte("{\"a\":\n1}")}}}},
		"invalid":       {{Name: "a", Key: "id", Kind: KeyInt, Records: []Record{{Int: 1, Data: []byte(`{"a":}`)}}}},
		"order":         {{Name: "b", Key: "id", Kind: KeyInt}, {Name: "a", Key: "id", Kind: KeyInt}},
		"kind":          {{Name: "a", Key: "id", Kind: "float"}},
	}
	for name, tables := range cases {
		var f memFile
		w := NewWriter(&f, Release{})
		var err error
		for _, tb := range tables {
			if err = w.Add(tb); err != nil {
				break
			}
		}
		if err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestOpenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sde.pack")
	if err := os.WriteFile(path, build(t), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if p.FileSize() == 0 || p.Records() != 5 {
		t.Fatalf("size %d records %d", p.FileSize(), p.Records())
	}
}

func TestCorrupt(t *testing.T) {
	good := build(t)
	for name, mut := range map[string]func([]byte) []byte{
		"short":     func(b []byte) []byte { return b[:10] },
		"magic":     func(b []byte) []byte { b[0] = 'X'; return b },
		"truncated": func(b []byte) []byte { return b[:len(b)-1] },
		"unsorted": func(b []byte) []byte {
			// Swap the first two index entries of categories.
			p, _ := OpenBytes(good)
			cat, _ := p.Table("categories")
			var h header
			h.get(b)
			at := h.indexOff + cat.IndexOff
			e0 := bytes.Clone(b[at : at+entrySize])
			copy(b[at:], b[at+entrySize:at+2*entrySize])
			copy(b[at+entrySize:], e0)
			return b
		},
	} {
		if _, err := OpenBytes(mut(bytes.Clone(good))); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestResident(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sde.pack")
	if err := os.WriteFile(path, build(t), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	cat, _ := p.Table("categories")
	_ = cat.Lines()[0] // touch the first page
	n, err := p.Resident()
	if errors.Is(err, errors.ErrUnsupported) {
		t.Skip("no mincore here")
	}
	if err != nil || n <= 0 || n > p.FileSize() {
		t.Fatalf("Resident = %d, %v", n, err)
	}
	mem, _ := OpenBytes(build(t))
	if _, err := mem.Resident(); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("Resident on a heap pack: %v", err)
	}
}
