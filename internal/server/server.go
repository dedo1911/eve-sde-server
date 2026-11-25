// Package server answers SDE queries from a pack: whole tables, single
// records, batches, and the lookups built on the indexes.
package server

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/dedo1911/eve-sde-server/internal/geo"
	"github.com/dedo1911/eve-sde-server/internal/index"
	"github.com/dedo1911/eve-sde-server/internal/jsonx"
	"github.com/dedo1911/eve-sde-server/internal/pack"
)

// DefaultMaxBatch caps the keys of one batch request.
const DefaultMaxBatch = 10000

// maxBody caps a POST body: 10,000 keys of 20 characters fit with room.
const maxBody = 1 << 20

// Options configures a Server.
type Options struct {
	Pack     *pack.Pack
	Index    *index.Index
	Map      *geo.Map
	Logger   *slog.Logger
	Registry prometheus.Registerer
	// Version is the server's build, part of the ETag: a new server can
	// answer the same URL differently on the same release.
	Version string
	// MaxBatch caps the keys of one batch; DefaultMaxBatch when zero.
	MaxBatch int
}

// Server is the HTTP handler.
type Server struct {
	p        *pack.Pack
	ix       *index.Index
	geo      *geo.Map
	adjOnce  sync.Once
	adjJSON  []byte
	help     []byte
	log      *slog.Logger
	m        *metrics
	mux      *http.ServeMux
	etag     string
	maxBatch int
}

// New builds a Server.
func New(o Options) (*Server, error) {
	if o.Pack == nil || o.Index == nil || o.Map == nil {
		return nil, errors.New("server: pack, index and map are required")
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	if o.Registry == nil {
		o.Registry = prometheus.NewRegistry()
	}
	if o.MaxBatch <= 0 {
		o.MaxBatch = DefaultMaxBatch
	}
	s := &Server{
		p:        o.Pack,
		ix:       o.Index,
		geo:      o.Map,
		log:      o.Logger,
		mux:      http.NewServeMux(),
		etag:     strconv.Quote(o.Pack.Release.Release + "-" + o.Version),
		maxBatch: o.MaxBatch,
	}
	s.m = newMetrics(o.Registry, o.Pack, o.Index)
	s.help = s.helpText()
	s.routes()
	return s, nil
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /{$}", s.index)
	s.mux.HandleFunc("GET /v1/meta", s.meta)
	s.mux.HandleFunc("GET /v1/tables/{table}", s.table)
	s.mux.HandleFunc("GET /v1/tables/{table}/{key}", s.record)
	s.mux.HandleFunc("GET /v1/tables/{table}/batch", s.batchGet)
	s.mux.HandleFunc("POST /v1/tables/{table}/batch", s.batchPost)
	s.mux.HandleFunc("GET /v1/tables/{table}/search", s.search)
	s.mux.HandleFunc("GET /v1/tables/{table}/lookup", s.lookupGet)
	s.mux.HandleFunc("POST /v1/tables/{table}/lookup", s.lookupPost)
	s.geoRoutes()
	s.mux.HandleFunc("GET /healthz", s.healthz)
	s.mux.HandleFunc("/", s.notFound)
}

// healthz answers ok while the server runs, for checks from outside the
// pod; the kubelet asks ADMIN_ADDR.
func (s *Server) healthz(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte("ok\n"))
}

// notFound answers what no route takes: 405 when the path exists for
// other methods, 404 otherwise, both in JSON.
func (s *Server) notFound(w http.ResponseWriter, r *http.Request) {
	var allow []string
	for _, m := range []string{http.MethodGet, http.MethodPost} {
		if m == r.Method {
			continue
		}
		r2 := r.Clone(r.Context())
		r2.Method = m
		if _, p := s.mux.Handler(r2); p != "/" {
			allow = append(allow, m)
			if m == http.MethodGet {
				allow = append(allow, http.MethodHead)
			}
		}
	}
	if len(allow) > 0 {
		w.Header().Set("Allow", strings.Join(allow, ", "))
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	writeError(w, http.StatusNotFound, "not found")
}

// ServeHTTP counts and times every request.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	s.m.inFlight.Inc()
	defer s.m.inFlight.Dec()
	// The data is public, so any page may read it.
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "ETag, X-SDE-Release")
	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, POST")
		h.Set("Access-Control-Allow-Headers", "Content-Type")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		s.m.observe("preflight", "", r.UserAgent(), http.StatusNoContent, 0, time.Since(start))
		return
	}
	rw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
	s.mux.ServeHTTP(rw, r)
	d := time.Since(start)
	// The mux records the matched pattern and path values on r.
	route := r.Pattern
	if _, p, ok := strings.Cut(route, " "); ok {
		route = p
	}
	switch route {
	case "/", "":
		route = "other"
	case "/{$}":
		route = "index"
	}
	var table string
	if strings.HasPrefix(route, "/v1/tables/{table}") {
		table = "unknown"
		if _, ok := s.p.Table(r.PathValue("table")); ok {
			table = r.PathValue("table")
		}
	}
	s.m.observe(route, table, r.UserAgent(), rw.code, rw.bytes, d)
	if s.log.Enabled(r.Context(), slog.LevelDebug) {
		s.log.Debug("request", "method", r.Method, "path", r.URL.Path, "query", r.URL.RawQuery,
			"code", rw.code, "bytes", rw.bytes, "us", d.Microseconds(), "client", r.UserAgent())
	}
}

// ObserveWarmup records how long the startup warm-up of the indexes took.
func (s *Server) ObserveWarmup(d time.Duration) { s.m.warmup.Set(d.Seconds()) }

type statusWriter struct {
	http.ResponseWriter
	code  int
	bytes int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// meta describes the release and the tables.
func (s *Server) meta(w http.ResponseWriter, r *http.Request) {
	type table struct {
		Name    string       `json:"name"`
		Key     string       `json:"key"`
		Kind    pack.KeyKind `json:"kind"`
		Version string       `json:"version"`
		Records int          `json:"records"`
	}
	out := struct {
		pack.Release
		Records int     `json:"records"`
		Tables  []table `json:"tables"`
	}{Release: s.p.Release, Records: s.p.Records()}
	for _, t := range s.p.Tables() {
		out.Tables = append(out.Tables, table{t.Name, t.Key, t.Kind, t.Version, t.Count})
	}
	s.writeJSON(w, r, out)
}

// options reads lang and fields from the query.
func options(r *http.Request) (jsonx.Options, error) {
	var o jsonx.Options
	q := r.URL.Query()
	if l := q.Get("lang"); l != "" {
		if !jsonx.IsLanguage(l) {
			return o, fmt.Errorf("bad lang %q: one of %s", l, strings.Join(jsonx.Languages, ", "))
		}
		o.Lang = l
	}
	if q.Has("fields") {
		f, err := jsonx.ParseFields(q.Get("fields"))
		if err != nil {
			return o, fmt.Errorf("bad fields: %w", err)
		}
		o.Fields = f
	}
	return o, nil
}

func (s *Server) lookupTable(w http.ResponseWriter, r *http.Request) (*pack.Table, bool) {
	name := r.PathValue("table")
	t, ok := s.p.Table(name)
	if !ok {
		writeError(w, http.StatusNotFound, "no table "+strconv.Quote(name))
	}
	return t, ok
}

// table sends a whole table as JSON Lines, or the records matching the
// filters in the query.
func (s *Server) table(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupTable(w, r)
	if !ok {
		return
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	sel, err := s.filter(r, t)
	if err != nil {
		writeFilterError(w, err)
		return
	}
	if s.notModified(w, r) {
		return
	}
	w.Header().Set("Content-Type", "application/x-ndjson")
	if sel != nil {
		s.writeLines(w, t, sel, o)
		return
	}
	if o.Identity() {
		w.Header().Set("Content-Length", strconv.Itoa(len(t.Lines())))
		w.Write(t.Lines())
		s.m.records.WithLabelValues(t.Name).Add(float64(t.Count))
		return
	}
	bw := bufio.NewWriterSize(w, 64<<10)
	var buf []byte
	for i := range t.Count {
		if buf, err = jsonx.Rewrite(buf[:0], t.Record(i), o); err != nil {
			s.log.Error("rewrite", "table", t.Name, "key", t.KeyAt(i), "err", err)
			return
		}
		bw.Write(buf)
		bw.WriteByte('\n')
	}
	bw.Flush()
	s.m.records.WithLabelValues(t.Name).Add(float64(t.Count))
}

// record sends one record.
func (s *Server) record(w http.ResponseWriter, r *http.Request) {
	t, ok := s.lookupTable(w, r)
	if !ok {
		return
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	key := r.PathValue("key")
	i, ok := t.Find(key)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no %s %s in %s", t.Key, strconv.Quote(key), t.Name))
		return
	}
	if s.notModified(w, r) {
		return
	}
	body, err := jsonx.Rewrite(nil, t.Record(i), o)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.m.records.WithLabelValues(t.Name).Inc()
	writeBody(w, body)
}

// batchPost reads {"keys": [...]}; keys may be numbers or strings.
func (s *Server) batchPost(w http.ResponseWriter, r *http.Request) {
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
		Keys []json.RawMessage `json:"keys"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&req); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeError(w, http.StatusRequestEntityTooLarge, "body over 1 MiB")
			return
		}
		writeError(w, http.StatusBadRequest, "bad body: want {\"keys\": [...]}: "+err.Error())
		return
	}
	keys := make([]string, 0, len(req.Keys))
	for _, raw := range req.Keys {
		var k string
		if len(raw) > 0 && raw[0] == '"' {
			if err := json.Unmarshal(raw, &k); err != nil {
				writeError(w, http.StatusBadRequest, "bad key "+string(raw))
				return
			}
		} else {
			k = string(raw)
		}
		keys = append(keys, k)
	}
	s.batch(w, r, t, keys, o)
}

// batch sends a JSON object of the records found, keyed by key, in the
// order asked. Keys that do not exist are left out.
func (s *Server) batch(w http.ResponseWriter, r *http.Request, t *pack.Table, keys []string, o jsonx.Options) {
	if len(keys) > s.maxBatch {
		writeError(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("%d keys, at most %d per batch", len(keys), s.maxBatch))
		return
	}
	if r.Method == http.MethodPost {
		s.setRelease(w)
	} else if s.notModified(w, r) {
		return
	}
	s.m.batchKeys.WithLabelValues("/v1/tables/{table}/batch").Observe(float64(len(keys)))
	seen := make(map[int]bool, len(keys))
	var buf bytes.Buffer
	buf.WriteByte('{')
	n := 0
	var err error
	var rec []byte
	for _, k := range keys {
		i, ok := t.Find(k)
		if !ok || seen[i] {
			continue
		}
		seen[i] = true
		if n > 0 {
			buf.WriteByte(',')
		}
		n++
		kb, _ := json.Marshal(t.KeyAt(i))
		buf.Write(kb)
		buf.WriteByte(':')
		if rec, err = jsonx.Rewrite(rec[:0], t.Record(i), o); err != nil {
			writeError(w, http.StatusInternalServerError, err.Error())
			return
		}
		buf.Write(rec)
	}
	buf.WriteByte('}')
	s.m.records.WithLabelValues(t.Name).Add(float64(n))
	writeBody(w, buf.Bytes())
}

// setRelease names the release an answer comes from. Every answer that
// sends records carries it, POSTs included: clients key their caches on
// it, and during a rollout two releases answer side by side.
func (s *Server) setRelease(w http.ResponseWriter) {
	w.Header().Set("X-SDE-Release", s.p.Release.Release)
}

// notModified sets the validators of a GET answer and reports whether
// the client's copy is current. The data never changes for a release, so
// one ETag covers every URL.
func (s *Server) notModified(w http.ResponseWriter, r *http.Request) bool {
	h := w.Header()
	h.Set("ETag", s.etag)
	h.Set("Cache-Control", "public, max-age=3600")
	s.setRelease(w)
	if inm := r.Header.Get("If-None-Match"); inm != "" {
		for t := range strings.SplitSeq(inm, ",") {
			if t = strings.TrimSpace(t); t == s.etag || t == "*" {
				w.WriteHeader(http.StatusNotModified)
				return true
			}
		}
	}
	return false
}

func (s *Server) writeJSON(w http.ResponseWriter, r *http.Request, v any) {
	if r.Method == http.MethodGet && s.notModified(w, r) {
		return
	}
	b, err := json.Marshal(v)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeBody(w, b)
}

func writeBody(w http.ResponseWriter, b []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

func writeError(w http.ResponseWriter, code int, msg string) {
	h := w.Header()
	h.Del("ETag")
	h.Del("Cache-Control")
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	b, _ := json.Marshal(map[string]string{"error": msg})
	w.WriteHeader(code)
	w.Write(append(b, '\n'))
}
