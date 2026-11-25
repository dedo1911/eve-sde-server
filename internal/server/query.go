package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dedo1911/eve-sde-server/internal/index"
	"github.com/dedo1911/eve-sde-server/internal/jsonx"
	"github.com/dedo1911/eve-sde-server/internal/pack"
)

// Query parameters with a meaning of their own. Every other parameter is
// a filter on the field it names.
var reserved = []string{"lang", "fields", "keys", "q", "name", "limit"}

const (
	defaultSearchLimit = 20
	maxSearchLimit     = 1000
)

type filterError struct {
	code int
	msg  string
}

func (e *filterError) Error() string { return e.msg }

func writeFilterError(w http.ResponseWriter, err error) {
	var fe *filterError
	if errors.As(err, &fe) {
		writeError(w, fe.code, fe.msg)
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

// filter returns the positions of the records matching every filter of
// the query, in key order, or nil when the query has no filter. A field
// repeated with several values matches any of them.
func (s *Server) filter(r *http.Request, t *pack.Table) ([]int32, error) {
	q := r.URL.Query()
	fields := make([]string, 0, len(q))
	for f := range q {
		if !slices.Contains(reserved, f) {
			fields = append(fields, f)
		}
	}
	if len(fields) == 0 {
		return nil, nil
	}
	slices.Sort(fields)
	var sel []int32
	for n, f := range fields {
		fi, err := s.ix.Field(t, f)
		if errors.Is(err, index.ErrTooMany) {
			return nil, &filterError{http.StatusServiceUnavailable, err.Error()}
		}
		if err != nil {
			return nil, &filterError{http.StatusBadRequest, err.Error()}
		}
		if fi.Values() == 0 { // only nulls
			return nil, &filterError{http.StatusBadRequest, fmt.Sprintf("no record of %s has a field %s", t.Name, f)}
		}
		var match []int32
		for _, v := range q[f] {
			for alt := range strings.SplitSeq(v, ",") {
				match = append(match, fi.Lookup(strings.TrimSpace(alt))...)
			}
		}
		slices.Sort(match)
		match = slices.Compact(match)
		if n == 0 {
			sel = match
		} else {
			sel = intersect(sel, match)
		}
		if len(sel) == 0 {
			return []int32{}, nil
		}
	}
	return sel, nil
}

// intersect returns the positions in both sorted lists.
func intersect(a, b []int32) []int32 {
	out := make([]int32, 0, min(len(a), len(b)))
	for i, j := 0, 0; i < len(a) && j < len(b); {
		switch {
		case a[i] < b[j]:
			i++
		case a[i] > b[j]:
			j++
		default:
			out = append(out, a[i])
			i++
			j++
		}
	}
	return out
}

// writeLines streams the selected records as JSON Lines.
func (s *Server) writeLines(w http.ResponseWriter, t *pack.Table, sel []int32, o jsonx.Options) {
	bw := bufio.NewWriterSize(w, 64<<10)
	var buf []byte
	var err error
	for _, i := range sel {
		if buf, err = jsonx.Rewrite(buf[:0], t.Record(int(i)), o); err != nil {
			s.log.Error("rewrite", "table", t.Name, "key", t.KeyAt(int(i)), "err", err)
			return
		}
		bw.Write(buf)
		bw.WriteByte('\n')
	}
	bw.Flush()
	s.m.records.WithLabelValues(t.Name).Add(float64(len(sel)))
}

// batchGet reads ?keys=1,2,3.
func (s *Server) batchGet(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupTable(w, r)
	if !ok {
		return
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var keys []string
	for _, v := range r.URL.Query()["keys"] {
		for k := range strings.SplitSeq(v, ",") {
			if k = strings.TrimSpace(k); k != "" {
				keys = append(keys, k)
			}
		}
	}
	s.batch(w, r, t, keys, o)
}

// names returns the name index for a request: names in ?lang=, English
// when it is not set.
func (s *Server) names(w http.ResponseWriter, t *pack.Table, o jsonx.Options) (*index.Names, bool) {
	lang := o.Lang
	if lang == "" {
		lang = "en"
	}
	n, err := s.ix.Names(t, lang)
	switch {
	case errors.Is(err, index.ErrNoNames):
		writeError(w, http.StatusNotFound, t.Name+" has no name field")
		return nil, false
	case errors.Is(err, index.ErrTooMany):
		writeError(w, http.StatusServiceUnavailable, err.Error())
		return nil, false
	case err != nil:
		writeError(w, http.StatusInternalServerError, err.Error())
		return nil, false
	}
	return n, true
}

// allowFunc turns a filter result into a membership test.
func allowFunc(sel []int32) func(int32) bool {
	if sel == nil {
		return nil
	}
	set := make(map[int32]struct{}, len(sel))
	for _, i := range sel {
		set[i] = struct{}{}
	}
	return func(i int32) bool { _, ok := set[i]; return ok }
}

// search answers ?q= with a JSON array of records, best match first.
func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupTable(w, r)
	if !ok {
		return
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	if len([]rune(q)) < 2 {
		writeError(w, http.StatusBadRequest, "q needs at least 2 characters")
		return
	}
	limit := defaultSearchLimit
	if l := r.URL.Query().Get("limit"); l != "" {
		if limit, err = strconv.Atoi(l); err != nil || limit < 1 || limit > maxSearchLimit {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("bad limit: 1 to %d", maxSearchLimit))
			return
		}
	}
	sel, err := s.filter(r, t)
	if err != nil {
		writeFilterError(w, err)
		return
	}
	n, ok := s.names(w, t, o)
	if !ok {
		return
	}
	if s.notModified(w, r) {
		return
	}
	matches := n.Search(q, limit, allowFunc(sel))
	var buf bytes.Buffer
	buf.WriteByte('[')
	var rec []byte
	for i, m := range matches {
		if i > 0 {
			buf.WriteByte(',')
		}
		if rec, err = jsonx.Rewrite(rec[:0], t.Record(int(m.Pos)), o); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		buf.Write(rec)
	}
	buf.WriteByte(']')
	s.m.records.WithLabelValues(t.Name).Add(float64(len(matches)))
	writeBody(w, buf.Bytes())
}

// best returns the record a name stands for: published before
// unpublished, then the lowest key, among those passing allow.
func best(n *index.Names, name string, allow func(int32) bool) (int32, bool) {
	for _, p := range n.Exact(name) {
		if allow == nil || allow(p) {
			return p, true
		}
	}
	return 0, false
}

// lookupGet answers ?name= with the record of that exact name.
func (s *Server) lookupGet(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupTable(w, r)
	if !ok {
		return
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	name := r.URL.Query().Get("name")
	if strings.TrimSpace(name) == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	sel, err := s.filter(r, t)
	if err != nil {
		writeFilterError(w, err)
		return
	}
	n, ok := s.names(w, t, o)
	if !ok {
		return
	}
	p, ok := best(n, name, allowFunc(sel))
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no %s named %q", t.Name, name))
		return
	}
	if s.notModified(w, r) {
		return
	}
	body, err := jsonx.Rewrite(nil, t.Record(int(p)), o)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.m.records.WithLabelValues(t.Name).Inc()
	writeBody(w, body)
}

// lookupPost reads {"names": [...]} and answers a JSON object from each
// name found, as sent, to its record.
func (s *Server) lookupPost(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupTable(w, r)
	if !ok {
		return
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var req struct {
		Names []string `json:"names"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody)).Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "body over 1 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "bad body: want {\"names\": [...]}: "+err.Error())
		return
	}
	if len(req.Names) > s.maxBatch {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("%d names, at most %d per lookup", len(req.Names), s.maxBatch))
		return
	}
	sel, err := s.filter(r, t)
	if err != nil {
		writeFilterError(w, err)
		return
	}
	n, ok := s.names(w, t, o)
	if !ok {
		return
	}
	s.setRelease(w)
	s.m.batchKeys.WithLabelValues("/v1/tables/{table}/lookup").Observe(float64(len(req.Names)))
	allow := allowFunc(sel)
	seen := make(map[string]bool, len(req.Names))
	var buf bytes.Buffer
	buf.WriteByte('{')
	found := 0
	var rec []byte
	for _, name := range req.Names {
		if seen[name] {
			continue
		}
		seen[name] = true
		p, ok := best(n, name, allow)
		if !ok {
			continue
		}
		if found > 0 {
			buf.WriteByte(',')
		}
		found++
		kb, _ := json.Marshal(name)
		buf.Write(kb)
		buf.WriteByte(':')
		if rec, err = jsonx.Rewrite(rec[:0], t.Record(int(p)), o); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		buf.Write(rec)
	}
	buf.WriteByte('}')
	s.m.records.WithLabelValues(t.Name).Add(float64(found))
	writeBody(w, buf.Bytes())
}
