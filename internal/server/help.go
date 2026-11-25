package server

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/dedo1911/eve-sde-server/internal/jsonx"
)

// helpText is the page at /: what the service is, which release it
// serves, and the endpoints, like eve-image-server's index.
func (s *Server) helpText() []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "eve-sde-server: EVE Online's static data export (SDE) over HTTP\n")
	fmt.Fprintf(&b, "SDE release %s (build %d, %s), %d tables, %d records, from https://sde.evetech.net\n\n",
		s.p.Release.Release, s.p.BuildNumber, s.p.ReleaseDate, len(s.p.Tables()), s.p.Records())
	b.WriteString(`Records are CCP's JSON. Every endpoint that returns records also takes
lang={` + strings.Join(jsonx.Languages, "|") + `} to keep one language and fields=a,b,c to keep
only those top-level fields.

GET  /v1/meta                                release and tables (types, groups, mapSolarSystems, ...)
GET  /v1/tables/{table}                      the whole table, JSON Lines
GET  /v1/tables/{table}?groupID=25           records matching filters on any field, dotted paths too
GET  /v1/tables/{table}/{key}                one record
GET  /v1/tables/{table}/batch?keys=34,35     records by key, as one object; POST {"keys": [...]} for many
GET  /v1/tables/{table}/lookup?name=Rifter   the record with this name; POST {"names": [...]} for many
GET  /v1/tables/{table}/search?q=rift        records whose name contains q, best match first
GET  /v1/map/route?from=30000142&to=30002187 shortest gate route
GET  /v1/map/jumps?from=30000142&max=5       systems within max gate jumps
GET  /v1/map/range?from=30004759&ly=7        systems within ly light years
GET  /v1/map/adjacency                       the whole gate graph
GET  /v1/map/nearest?system=30000142&x=0&y=0&z=0
                                             the celestial nearest to a point, in meters
GET  /healthz                                ok while the server runs

Example: /v1/tables/types/587?lang=en&fields=typeID,name,groupID
`)
	return []byte(b.String())
}

func (s *Server) index(w http.ResponseWriter, r *http.Request) {
	if s.notModified(w, r) {
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(len(s.help)))
	w.Write(s.help)
}
