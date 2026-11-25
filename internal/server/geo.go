package server

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/dedo1911/eve-sde-server/internal/geo"
	"github.com/dedo1911/eve-sde-server/internal/jsonx"
)

const (
	defaultJumps = 5
	maxJumps     = 50
	maxRangeLY   = 20
)

func (s *Server) geoRoutes() {
	s.mux.HandleFunc("GET /v1/map/adjacency", s.adjacency)
	s.mux.HandleFunc("GET /v1/map/route", s.route)
	s.mux.HandleFunc("GET /v1/map/jumps", s.jumps)
	s.mux.HandleFunc("GET /v1/map/range", s.inRange)
	s.mux.HandleFunc("GET /v1/map/nearest", s.nearest)
}

func queryInt(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, fmt.Errorf("%s is required", name)
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("bad %s %q", name, v)
	}
	return n, nil
}

func queryFloat(r *http.Request, name string) (float64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, fmt.Errorf("%s is required", name)
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("bad %s %q", name, v)
	}
	return f, nil
}

func (s *Server) geoError(w http.ResponseWriter, err error) {
	var ns geo.ErrNoSystem
	if errors.As(err, &ns) {
		writeError(w, http.StatusNotFound, err.Error())
		return
	}
	writeError(w, http.StatusInternalServerError, err.Error())
}

// adjacency sends the whole gate graph: each system to the systems one
// gate away. Systems without gates (wormholes, Pochven exits aside) map
// to an empty list.
func (s *Server) adjacency(w http.ResponseWriter, r *http.Request) {
	if s.notModified(w, r) {
		return
	}
	s.adjOnce.Do(func() {
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i, id := range s.geo.IDs() {
			if i > 0 {
				buf.WriteByte(',')
			}
			n, _ := s.geo.Neighbors(id)
			fmt.Fprintf(&buf, "%q:", strconv.FormatInt(id, 10))
			b, _ := json.Marshal(n)
			if n == nil {
				b = []byte("[]")
			}
			buf.Write(b)
		}
		buf.WriteByte('}')
		s.adjJSON = buf.Bytes()
	})
	writeBody(w, s.adjJSON)
}

// route answers ?from=&to=[&avoid=a,b] with the shortest gate route.
func (s *Server) route(w http.ResponseWriter, r *http.Request) {
	from, err := queryInt(r, "from")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	to, err := queryInt(r, "to")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var avoid []int64
	for _, v := range r.URL.Query()["avoid"] {
		for a := range strings.SplitSeq(v, ",") {
			if a = strings.TrimSpace(a); a == "" {
				continue
			}
			n, err := strconv.ParseInt(a, 10, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("bad avoid %q", a))
				return
			}
			avoid = append(avoid, n)
		}
	}
	route, ok, err := s.geo.Route(from, to, avoid)
	if err != nil {
		s.geoError(w, err)
		return
	}
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Sprintf("no gate route from %d to %d", from, to))
		return
	}
	s.writeJSON(w, r, struct {
		Jumps int     `json:"jumps"`
		Route []int64 `json:"route"`
	}{len(route) - 1, route})
}

// jumps answers ?from=&max= with every system within max gate jumps.
func (s *Server) jumps(w http.ResponseWriter, r *http.Request) {
	from, err := queryInt(r, "from")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	max := int64(defaultJumps)
	if r.URL.Query().Has("max") {
		if max, err = queryInt(r, "max"); err != nil || max < 0 || max > maxJumps {
			writeError(w, http.StatusBadRequest, fmt.Sprintf("bad max: 0 to %d", maxJumps))
			return
		}
	}
	out, err := s.geo.Jumps(from, int(max))
	if err != nil {
		s.geoError(w, err)
		return
	}
	s.writeJSON(w, r, out)
}

// inRange answers ?from=&ly= with the systems in jump range.
func (s *Server) inRange(w http.ResponseWriter, r *http.Request) {
	from, err := queryInt(r, "from")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	ly, err := queryFloat(r, "ly")
	if err != nil || ly <= 0 || ly > maxRangeLY {
		writeError(w, http.StatusBadRequest, fmt.Sprintf("bad ly: above 0, at most %d", maxRangeLY))
		return
	}
	out, err := s.geo.Range(from, ly)
	if err != nil {
		s.geoError(w, err)
		return
	}
	if out == nil {
		out = []geo.InRange{}
	}
	s.writeJSON(w, r, out)
}

// nearest answers ?system=&x=&y=&z=[&tables=] with the nearest celestial
// and its record, rewritten by lang and fields.
func (s *Server) nearest(w http.ResponseWriter, r *http.Request) {
	system, err := queryInt(r, "system")
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	var pos [3]float64
	for i, axis := range []string{"x", "y", "z"} {
		if pos[i], err = queryFloat(r, axis); err != nil {
			writeError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	var only []string
	if v := r.URL.Query().Get("tables"); v != "" {
		for t := range strings.SplitSeq(v, ",") {
			if t = strings.TrimSpace(t); !slices.Contains(geo.CelestialTables(), t) {
				writeError(w, http.StatusBadRequest, fmt.Sprintf("bad table %q: one of %s", t, strings.Join(geo.CelestialTables(), ", ")))
				return
			}
			only = append(only, t)
		}
	}
	o, err := options(r)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	c, err := s.geo.Nearest(system, pos, only)
	if err != nil {
		s.geoError(w, err)
		return
	}
	rec, err := jsonx.Rewrite(nil, c.Record, o)
	if err != nil {
		writeError(w, http.StatusInternalServerError, err.Error())
		return
	}
	s.writeJSON(w, r, struct {
		Table    string          `json:"table"`
		Key      string          `json:"key"`
		Distance float64         `json:"distance"`
		Record   json.RawMessage `json:"record"`
	}{c.Table, c.Key, c.Distance, rec})
}
