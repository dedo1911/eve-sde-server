package pack

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"slices"
)

// Record is one record to write. Data is the record's compact JSON object,
// without a trailing newline. Int or Str holds the key, depending on the
// table's KeyKind.
type Record struct {
	Int  int64
	Str  string
	Data []byte
}

// TableInput is a table to write.
type TableInput struct {
	Name    string
	Key     string
	Kind    KeyKind
	Version string
	Records []Record
}

// Writer writes a pack one table at a time, so the caller holds a single
// table in memory. Tables must come in increasing name order.
type Writer struct {
	dst     io.WriterAt
	bw      *bufio.Writer
	off     uint64 // file offset of the next byte bw writes
	index   bytes.Buffer
	tables  []TableInfo
	release Release
	err     error
}

// NewWriter starts a pack on dst. Nothing is valid until Close returns nil.
func NewWriter(dst interface {
	io.Writer
	io.WriterAt
}, rel Release) *Writer {
	w := &Writer{dst: dst, bw: bufio.NewWriterSize(dst, 1<<20), release: rel}
	// The header goes last, once the offsets are known.
	w.write(make([]byte, headerSize))
	return w
}

func (w *Writer) write(b []byte) {
	if w.err != nil {
		return
	}
	n, err := w.bw.Write(b)
	w.off += uint64(n)
	w.err = err
}

// Add writes a table. Its records are sorted by key; duplicate keys and
// records that are not one JSON object are an error.
func (w *Writer) Add(t TableInput) error {
	if w.err != nil {
		return w.err
	}
	if t.Name == "" || t.Key == "" {
		return fmt.Errorf("pack: table without name or key")
	}
	if n := len(w.tables); n > 0 && w.tables[n-1].Name >= t.Name {
		return fmt.Errorf("pack: table %q after %q: tables must be added in name order", t.Name, w.tables[n-1].Name)
	}
	if t.Kind != KeyInt && t.Kind != KeyString {
		return fmt.Errorf("pack: table %q: bad key kind %q", t.Name, t.Kind)
	}
	recs := slices.Clone(t.Records)
	if t.Kind == KeyInt {
		slices.SortFunc(recs, func(a, b Record) int { return cmp.Compare(a.Int, b.Int) })
	} else {
		slices.SortFunc(recs, func(a, b Record) int { return cmp.Compare(a.Str, b.Str) })
	}
	info := TableInfo{
		Name:       t.Name,
		Key:        t.Key,
		Kind:       t.Kind,
		Version:    t.Version,
		Count:      len(recs),
		RecordsOff: w.off - headerSize,
		IndexOff:   uint64(w.index.Len()),
	}
	entries := make([]byte, entrySize*len(recs))
	var keys bytes.Buffer
	for i, r := range recs {
		if i > 0 && sameKey(t.Kind, recs[i-1], r) {
			return fmt.Errorf("pack: table %q: duplicate key %s", t.Name, keyString(t.Kind, r))
		}
		data := bytes.TrimSpace(r.Data)
		if len(data) < 2 || data[0] != '{' || bytes.IndexByte(data, '\n') >= 0 || !json.Valid(data) {
			return fmt.Errorf("pack: table %q key %s: record is not a single-line JSON object", t.Name, keyString(t.Kind, r))
		}
		recOff := w.off - headerSize
		if recOff+uint64(len(data)) > 1<<32-1 {
			return fmt.Errorf("pack: records section over 4 GiB")
		}
		e := entries[i*entrySize : (i+1)*entrySize]
		if t.Kind == KeyInt {
			binary.LittleEndian.PutUint64(e[0:], uint64(r.Int))
		} else {
			// Offset relative to the table's index, past its entries.
			binary.LittleEndian.PutUint32(e[0:], uint32(len(entries)+keys.Len()))
			binary.LittleEndian.PutUint32(e[4:], uint32(len(r.Str)))
			keys.WriteString(r.Str)
		}
		binary.LittleEndian.PutUint32(e[8:], uint32(recOff))
		binary.LittleEndian.PutUint32(e[12:], uint32(len(data)))
		w.write(data)
		w.write([]byte{'\n'})
	}
	info.RecordsLen = w.off - headerSize - info.RecordsOff
	w.index.Write(entries)
	w.index.Write(keys.Bytes())
	info.IndexLen = uint64(w.index.Len()) - info.IndexOff
	w.tables = append(w.tables, info)
	return w.err
}

// Close writes the index, the directory and the header.
func (w *Writer) Close() error {
	if w.err != nil {
		return w.err
	}
	if len(w.tables) == 0 {
		return fmt.Errorf("pack: no tables")
	}
	dir, err := json.Marshal(directory{Release: w.release, Tables: w.tables})
	if err != nil {
		return err
	}
	h := header{recordsOff: headerSize, recordsLen: w.off - headerSize}
	h.indexOff = w.off
	h.indexLen = uint64(w.index.Len())
	w.write(w.index.Bytes())
	h.dirOff = w.off
	h.dirLen = uint64(len(dir))
	w.write(dir)
	if w.err != nil {
		return w.err
	}
	if err := w.bw.Flush(); err != nil {
		return err
	}
	hb := make([]byte, headerSize)
	h.put(hb)
	_, err = w.dst.WriteAt(hb, 0)
	return err
}

func sameKey(k KeyKind, a, b Record) bool {
	if k == KeyInt {
		return a.Int == b.Int
	}
	return a.Str == b.Str
}

func keyString(k KeyKind, r Record) string {
	if k == KeyInt {
		return fmt.Sprint(r.Int)
	}
	return fmt.Sprintf("%q", r.Str)
}
