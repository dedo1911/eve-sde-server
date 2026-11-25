package pack

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
)

// Pack is an opened, read-only pack.
type Pack struct {
	Release
	data    []byte // the whole file
	mapped  bool   // data is an mmap, not a heap copy
	records []byte
	tables  []*Table
	byName  map[string]*Table
	size    int64
	unmap   func() error
}

// Table is one table of an opened pack. Lookups binary search the index
// inside the mapping, so a table costs no heap beyond this struct.
type Table struct {
	TableInfo
	records []byte // the table's lines, newline terminated
	index   []byte // entries, then string keys
	all     []byte // the whole records section, which entry offsets point into
}

// Open maps the pack at path into memory. On Linux and other unix systems
// it uses mmap, so the records live in the page cache and not in the Go
// heap, and opening costs the same whatever the pack's size.
func Open(path string) (*Pack, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	data, unmap, err := mapFile(f, st.Size())
	if err != nil {
		return nil, fmt.Errorf("pack: map %s: %w", path, err)
	}
	p, err := parse(data)
	if err != nil {
		unmap()
		return nil, fmt.Errorf("pack: %s: %w", path, err)
	}
	p.unmap = unmap
	p.mapped = true
	return p, nil
}

// OpenBytes reads a pack from memory.
func OpenBytes(data []byte) (*Pack, error) {
	p, err := parse(data)
	if err != nil {
		return nil, err
	}
	p.unmap = func() error { return nil }
	return p, nil
}

func parse(data []byte) (*Pack, error) {
	if len(data) < headerSize || string(data[0:8]) != magic {
		return nil, errCorrupt
	}
	if v := binary.LittleEndian.Uint32(data[8:]); v != version {
		return nil, fmt.Errorf("unsupported version %d", v)
	}
	var h header
	h.get(data)
	size := uint64(len(data))
	if h.recordsOff != headerSize || h.recordsOff+h.recordsLen != h.indexOff ||
		h.indexOff+h.indexLen != h.dirOff || h.dirOff+h.dirLen != size {
		return nil, errCorrupt
	}
	var dir directory
	if err := json.Unmarshal(data[h.dirOff:], &dir); err != nil {
		return nil, fmt.Errorf("directory: %w", err)
	}
	records := data[h.recordsOff:h.indexOff:h.indexOff]
	index := data[h.indexOff:h.dirOff:h.dirOff]
	p := &Pack{
		Release: dir.Release,
		data:    data,
		records: records,
		byName:  make(map[string]*Table, len(dir.Tables)),
		size:    int64(size),
	}
	for _, ti := range dir.Tables {
		if ti.RecordsOff+ti.RecordsLen > uint64(len(records)) || ti.IndexOff+ti.IndexLen > uint64(len(index)) ||
			uint64(ti.Count)*entrySize > ti.IndexLen {
			return nil, fmt.Errorf("table %q out of bounds", ti.Name)
		}
		if _, dup := p.byName[ti.Name]; dup {
			return nil, fmt.Errorf("duplicate table %q", ti.Name)
		}
		t := &Table{
			TableInfo: ti,
			records:   records[ti.RecordsOff : ti.RecordsOff+ti.RecordsLen],
			index:     index[ti.IndexOff : ti.IndexOff+ti.IndexLen],
			all:       records,
		}
		if err := t.check(); err != nil {
			return nil, fmt.Errorf("table %q: %w", ti.Name, err)
		}
		p.tables = append(p.tables, t)
		p.byName[ti.Name] = t
	}
	return p, nil
}

// check validates every entry against the table's bounds once, so that
// lookups can slice without checking.
func (t *Table) check() error {
	lo, hi := t.RecordsOff, t.RecordsOff+t.RecordsLen
	for i := range t.Count {
		off, n := t.loc(i)
		if uint64(off) < lo || uint64(off)+uint64(n) > hi || n == 0 {
			return fmt.Errorf("record %d out of bounds", i)
		}
		if t.Kind == KeyString {
			ko, kn := t.strKeyLoc(i)
			if uint64(ko)+uint64(kn) > uint64(len(t.index)) {
				return fmt.Errorf("key %d out of bounds", i)
			}
		}
		if i > 0 && t.compare(i-1, i) >= 0 {
			return fmt.Errorf("index not sorted at %d", i)
		}
	}
	return nil
}

func (t *Table) entry(i int) []byte { return t.index[i*entrySize : (i+1)*entrySize] }

func (t *Table) loc(i int) (off, n uint32) {
	e := t.entry(i)
	return binary.LittleEndian.Uint32(e[8:]), binary.LittleEndian.Uint32(e[12:])
}

func (t *Table) intKey(i int) int64 { return int64(binary.LittleEndian.Uint64(t.entry(i))) }

func (t *Table) strKeyLoc(i int) (off, n uint32) {
	e := t.entry(i)
	return binary.LittleEndian.Uint32(e[0:]), binary.LittleEndian.Uint32(e[4:])
}

func (t *Table) strKey(i int) []byte {
	o, n := t.strKeyLoc(i)
	return t.index[o : o+n]
}

func (t *Table) compare(i, j int) int {
	if t.Kind == KeyInt {
		a, b := t.intKey(i), t.intKey(j)
		switch {
		case a < b:
			return -1
		case a > b:
			return 1
		}
		return 0
	}
	return bytes.Compare(t.strKey(i), t.strKey(j))
}

// Record returns the JSON of record i, in key order. The slice aliases the
// mapping: do not modify it and do not use it after Close.
func (t *Table) Record(i int) []byte {
	off, n := t.loc(i)
	return t.all[off : off+n : off+n]
}

// KeyAt returns the key of record i as it appears in a URL: the decimal
// integer, or the string itself.
func (t *Table) KeyAt(i int) string {
	if t.Kind == KeyInt {
		return strconv.FormatInt(t.intKey(i), 10)
	}
	return string(t.strKey(i))
}

// IntKeyAt returns the key of record i of an integer-keyed table.
func (t *Table) IntKeyAt(i int) int64 { return t.intKey(i) }

// FindInt returns the position of an integer key.
func (t *Table) FindInt(k int64) (int, bool) {
	if t.Kind != KeyInt {
		return 0, false
	}
	i := sort.Search(t.Count, func(i int) bool { return t.intKey(i) >= k })
	return i, i < t.Count && t.intKey(i) == k
}

// FindString returns the position of a string key.
func (t *Table) FindString(k string) (int, bool) {
	if t.Kind != KeyString {
		return 0, false
	}
	kb := []byte(k)
	i := sort.Search(t.Count, func(i int) bool { return bytes.Compare(t.strKey(i), kb) >= 0 })
	return i, i < t.Count && bytes.Equal(t.strKey(i), kb)
}

// Find parses k the way the table's keys are typed and returns its
// position. An integer table rejects anything that is not a plain decimal
// integer, so "0587" and "+587" are not 587.
func (t *Table) Find(k string) (int, bool) {
	if t.Kind == KeyString {
		return t.FindString(k)
	}
	n, err := strconv.ParseInt(k, 10, 64)
	if err != nil || strconv.FormatInt(n, 10) != k {
		return 0, false
	}
	return t.FindInt(n)
}

// Get returns the record for an integer key.
func (t *Table) Get(k int64) ([]byte, bool) {
	i, ok := t.FindInt(k)
	if !ok {
		return nil, false
	}
	return t.Record(i), true
}

// Lines returns every record of the table as JSON Lines, in key order.
func (t *Table) Lines() []byte { return t.records }

// Table returns a table by name.
func (p *Pack) Table(name string) (*Table, bool) {
	t, ok := p.byName[name]
	return t, ok
}

// Tables returns the tables in name order.
func (p *Pack) Tables() []*Table { return p.tables }

// Records returns the number of records in all tables.
func (p *Pack) Records() int {
	n := 0
	for _, t := range p.tables {
		n += t.Count
	}
	return n
}

// FileSize returns the size of the pack file in bytes.
func (p *Pack) FileSize() int64 { return p.size }

// Close releases the mapping.
func (p *Pack) Close() error {
	if p.unmap == nil {
		return nil
	}
	err := p.unmap()
	p.unmap = nil
	return err
}
