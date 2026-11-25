// Package pack implements the single-file SDE archive the server maps into
// memory.
//
// Layout, little endian:
//
//	header   64 bytes: magic "EVESDEP1", version, section offsets
//	records  every table's records, compact JSON, one per line; a table
//	         is one contiguous run sorted by key, so its JSON Lines dump
//	         is a single slice of the file
//	index    per table, 16 bytes per record, sorted by key: the key
//	         (int64, or offset and length of the key bytes for string
//	         keys), then offset and length of the record; string keys
//	         follow the entries of their table
//	dir      JSON: the release and, per table, its key field, key kind,
//	         CCP's version hash and where its records and index are
//
// The writer sorts tables and records and writes no timestamps, so the
// same release always produces the same bytes.
package pack

import (
	"encoding/binary"
	"errors"
)

const (
	magic      = "EVESDEP1"
	version    = 1
	headerSize = 64
	entrySize  = 16
)

// KeyKind is the type of a table's key field.
type KeyKind string

const (
	KeyInt    KeyKind = "int"
	KeyString KeyKind = "string"
)

// Release identifies the SDE release a pack was built from.
type Release struct {
	Release     string `json:"release"`
	BuildNumber int64  `json:"buildNumber"`
	ReleaseDate string `json:"releaseDate"`
}

// TableInfo describes one table of the pack.
type TableInfo struct {
	Name string `json:"name"`
	// Key is the record field holding the id, CCP's x-sde-key.
	Key     string  `json:"key"`
	Kind    KeyKind `json:"kind"`
	Version string  `json:"version"`
	Count   int     `json:"count"`
	// RecordsOff and RecordsLen locate the table's lines inside the
	// records section, IndexOff and IndexLen its index (entries, then
	// string keys) inside the index section.
	RecordsOff uint64 `json:"recordsOff"`
	RecordsLen uint64 `json:"recordsLen"`
	IndexOff   uint64 `json:"indexOff"`
	IndexLen   uint64 `json:"indexLen"`
}

type directory struct {
	Release
	Tables []TableInfo `json:"tables"`
}

var errCorrupt = errors.New("pack: corrupt file")

type header struct {
	recordsOff, recordsLen uint64
	indexOff, indexLen     uint64
	dirOff, dirLen         uint64
}

func (h *header) put(b []byte) {
	copy(b[0:8], magic)
	binary.LittleEndian.PutUint32(b[8:], version)
	binary.LittleEndian.PutUint32(b[12:], 0)
	binary.LittleEndian.PutUint64(b[16:], h.recordsOff)
	binary.LittleEndian.PutUint64(b[24:], h.recordsLen)
	binary.LittleEndian.PutUint64(b[32:], h.indexOff)
	binary.LittleEndian.PutUint64(b[40:], h.indexLen)
	binary.LittleEndian.PutUint64(b[48:], h.dirOff)
	binary.LittleEndian.PutUint64(b[56:], h.dirLen)
}

func (h *header) get(b []byte) {
	h.recordsOff = binary.LittleEndian.Uint64(b[16:])
	h.recordsLen = binary.LittleEndian.Uint64(b[24:])
	h.indexOff = binary.LittleEndian.Uint64(b[32:])
	h.indexLen = binary.LittleEndian.Uint64(b[40:])
	h.dirOff = binary.LittleEndian.Uint64(b[48:])
	h.dirLen = binary.LittleEndian.Uint64(b[56:])
}
