package server

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/dedo1911/eve-sde-server/internal/geo"
	"github.com/dedo1911/eve-sde-server/internal/index"
	"github.com/dedo1911/eve-sde-server/internal/packtest"
)

func newServer(t *testing.T) (*Server, *prometheus.Registry) {
	t.Helper()
	p := packtest.Pack(t)
	ix, err := index.Build(p)
	if err != nil {
		t.Fatal(err)
	}
	m, err := geo.Build(p, ix)
	if err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	s, err := New(Options{
		Pack: p, Index: ix, Map: m, Registry: reg, Version: "test", MaxBatch: 5,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return s, reg
}

type resp struct {
	code int
	body string
	h    http.Header
}

func do(t *testing.T, s *Server, method, target, body string, hdr ...string) resp {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, r)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	return resp{w.Code, w.Body.String(), w.Header()}
}

func TestEndpoints(t *testing.T) {
	s, _ := newServer(t)
	cases := []struct {
		method, target, body string
		code                 int
		want                 string
	}{
		{"GET", "/v1/tables/types/587", "", 200,
			`{"typeID":587,"groupID":25,"marketGroupID":64,"name":{"de":"Rifter","en":"Rifter","zh":"裂谷级"},"published":true,"mass":1067000}`},
		{"GET", "/v1/tables/types/587?lang=zh&fields=typeID,name", "", 200, `{"typeID":587,"name":"裂谷级"}`},
		{"GET", "/v1/tables/types/587?lang=fr&fields=name", "", 200, `{"name":"Rifter"}`},
		{"GET", "/v1/tables/types/0587", "", 404, `{"error":"no typeID \"0587\" in types"}` + "\n"},
		{"GET", "/v1/tables/types/9", "", 404, `{"error":"no typeID \"9\" in types"}` + "\n"},
		{"GET", "/v1/tables/types/587?lang=it", "", 400, ""},
		{"GET", "/v1/tables/types/587?fields=", "", 400, ""},
		{"GET", "/v1/tables/nope/1", "", 404, `{"error":"no table \"nope\""}` + "\n"},
		{"GET", "/v1/tables/translationLanguages/de", "", 200, `{"language":"de","name":"German"}`},
		{"GET", "/v1/tables/categories", "", 200,
			`{"categoryID":4,"name":{"de":"Material","en":"Material"},"published":true}` + "\n" +
				`{"categoryID":6,"name":{"de":"Schiff","en":"Ship","fr":"Vaisseau"},"published":true}` + "\n" +
				`{"categoryID":16,"name":{"en":"Skill"},"published":true}` + "\n"},
		{"GET", "/v1/tables/categories?lang=fr&fields=categoryID,name", "", 200,
			`{"categoryID":4,"name":"Material"}` + "\n" + `{"categoryID":6,"name":"Vaisseau"}` + "\n" + `{"categoryID":16,"name":"Skill"}` + "\n"},
		// Filters.
		{"GET", "/v1/tables/types?categoryID=6&published=true&fields=typeID", "", 200,
			`{"typeID":587}` + "\n" + `{"typeID":591}` + "\n" + `{"typeID":44992}` + "\n"},
		{"GET", "/v1/tables/types?groupID=18,255&fields=typeID", "", 200,
			`{"typeID":34}` + "\n" + `{"typeID":35}` + "\n" + `{"typeID":3300}` + "\n"},
		{"GET", "/v1/tables/types?groupID=18&groupID=255&published=false&fields=typeID", "", 200, ""},
		{"GET", "/v1/tables/blueprints?activities.manufacturing.products.typeID=587&fields=blueprintTypeID", "", 200,
			`{"blueprintTypeID":691}` + "\n"},
		{"GET", "/v1/tables/types?nope=1", "", 400, `{"error":"no record of types has a field nope"}` + "\n"},
		// Batches.
		{"GET", "/v1/tables/types/batch?keys=35,34,35,9&fields=typeID", "", 200, `{"35":{"typeID":35},"34":{"typeID":34}}`},
		{"GET", "/v1/tables/types/batch", "", 200, `{}`},
		{"POST", "/v1/tables/types/batch?fields=typeID", `{"keys":[587,"34"]}`, 200, `{"587":{"typeID":587},"34":{"typeID":34}}`},
		{"POST", "/v1/tables/translationLanguages/batch?fields=name", `{"keys":["en","xx"]}`, 200, `{"en":{"name":"English"}}`},
		{"POST", "/v1/tables/types/batch", `{"keys":[1,2,3,4,5,6]}`, 413, ""},
		{"POST", "/v1/tables/types/batch", `nope`, 400, ""},
		// Names.
		{"GET", "/v1/tables/types/lookup?name=rifter&fields=typeID", "", 200, `{"typeID":587}`},
		{"GET", "/v1/tables/types/lookup?name=rifter&published=false&fields=typeID", "", 200, `{"typeID":100}`},
		{"GET", "/v1/tables/types/lookup?name=%E8%A3%82%E8%B0%B7%E7%BA%A7&lang=zh&fields=typeID,name", "", 200, `{"typeID":587,"name":"裂谷级"}`},
		{"GET", "/v1/tables/types/lookup?name=nope", "", 404, `{"error":"no types named \"nope\""}` + "\n"},
		{"GET", "/v1/tables/types/lookup", "", 400, ""},
		{"POST", "/v1/tables/types/lookup?fields=typeID", `{"names":["Tritanium","nope","RIFTER"]}`, 200,
			`{"Tritanium":{"typeID":34},"RIFTER":{"typeID":587}}`},
		{"GET", "/v1/tables/types/search?q=rift&fields=typeID&limit=2", "", 200, `[{"typeID":587},{"typeID":100}]`},
		{"GET", "/v1/tables/types/search?q=rift&published=true&fields=typeID", "", 200, `[{"typeID":587},{"typeID":44992}]`},
		{"GET", "/v1/tables/types/search?q=r", "", 400, ""},
		{"GET", "/v1/tables/types/search?q=rift&limit=0", "", 400, ""},
		{"GET", "/v1/tables/blueprints/search?q=rift", "", 404, `{"error":"blueprints has no name field"}` + "\n"},
		{"GET", "/v1/tables/mapSolarSystems/lookup?name=JITA&fields=solarSystemID,regionID", "", 200, `{"solarSystemID":30000142,"regionID":10000002}`},
		// Map.
		{"GET", "/v1/map/route?from=30000142&to=30002187", "", 200, `{"jumps":2,"route":[30000142,30000144,30002187]}`},
		{"GET", "/v1/map/route?from=30000142&to=30000142", "", 200, `{"jumps":0,"route":[30000142]}`},
		{"GET", "/v1/map/route?from=30000142&to=30002187&avoid=30000144", "", 404, ""},
		{"GET", "/v1/map/route?from=30000142&to=31000005", "", 404, `{"error":"no gate route from 30000142 to 31000005"}` + "\n"},
		{"GET", "/v1/map/route?from=30000142&to=1", "", 404, `{"error":"no solar system 1"}` + "\n"},
		{"GET", "/v1/map/route?from=30000142", "", 400, ""},
		{"GET", "/v1/map/route?from=30000142&to=2&avoid=x", "", 400, ""},
		{"GET", "/v1/map/jumps?from=30000142&max=1", "", 200, `{"30000142":0,"30000144":1}`},
		{"GET", "/v1/map/jumps?from=30000142", "", 200, `{"30000142":0,"30000144":1,"30002187":2}`},
		{"GET", "/v1/map/jumps?from=30000142&max=51", "", 400, ""},
		{"GET", "/v1/map/range?from=30000142&ly=2", "", 200,
			`[{"solarSystemID":30000144,"ly":1,"securityStatus":0.95},{"solarSystemID":31000005,"ly":2,"securityStatus":-1}]`},
		{"GET", "/v1/map/range?from=30002187&ly=1", "", 200, `[]`},
		{"GET", "/v1/map/range?from=30000142&ly=21", "", 400, ""},
		{"GET", "/v1/map/adjacency", "", 200, `{"30000142":[30000144],"30000144":[30000142,30002187],"30002187":[30000144],"31000005":[]}`},
		{"GET", "/v1/map/nearest?system=30000142&x=100300000000&y=0&z=0&fields=moonID", "", 200,
			`{"table":"mapMoons","key":"40009078","distance":100000000,"record":{"moonID":40009078}}`},
		{"GET", "/v1/map/nearest?system=30000142&x=-4e11&y=0&z=0&fields=stargateID", "", 200,
			`{"table":"mapStargates","key":"50001248","distance":100000000000,"record":{"stargateID":50001248}}`},
		{"GET", "/v1/map/nearest?system=30000142&x=1e9&y=0&z=0&fields=starID", "", 200,
			`{"table":"mapStars","key":"40009076","distance":1000000000,"record":{"starID":40009076}}`},
		{"GET", "/v1/map/nearest?system=30000142&x=1e9&y=0&z=0&tables=mapPlanets&fields=planetID", "", 200,
			`{"table":"mapPlanets","key":"40009077","distance":99000000000,"record":{"planetID":40009077}}`},
		{"GET", "/v1/map/nearest?system=30000142&x=1&y=0&z=0&tables=types", "", 400, ""},
		{"GET", "/v1/map/nearest?system=30000142&x=1&y=0", "", 400, ""},
		{"GET", "/nope", "", 404, ""},
		{"DELETE", "/v1/tables/types/587", "", 405, `{"error":"method not allowed"}` + "\n"},
		{"POST", "/v1/tables/types/587", "", 405, ""},
		{"PUT", "/v1/tables/types/batch", "", 405, ""},
	}
	for _, c := range cases {
		r := do(t, s, c.method, c.target, c.body)
		if r.code != c.code {
			t.Errorf("%s %s: code %d, want %d (%s)", c.method, c.target, r.code, c.code, r.body)
			continue
		}
		if c.want != "" && r.body != c.want {
			t.Errorf("%s %s:\n got %s\nwant %s", c.method, c.target, r.body, c.want)
		}
		if c.code == 200 && !strings.HasPrefix(r.h.Get("Content-Type"), "application/") {
			t.Errorf("%s %s: content type %q", c.method, c.target, r.h.Get("Content-Type"))
		}
		if c.code == 200 && c.want != "" && !strings.HasSuffix(c.want, "\n") {
			if !json.Valid([]byte(r.body)) {
				t.Errorf("%s %s: invalid JSON", c.method, c.target)
			}
		}
	}
}

func TestMeta(t *testing.T) {
	s, _ := newServer(t)
	r := do(t, s, "GET", "/v1/meta", "")
	var m struct {
		Release     string `json:"release"`
		BuildNumber int64  `json:"buildNumber"`
		Records     int    `json:"records"`
		Tables      []struct {
			Name, Key, Kind string
			Records         int
		} `json:"tables"`
	}
	if err := json.Unmarshal([]byte(r.body), &m); err != nil {
		t.Fatal(err)
	}
	if m.Release != packtest.Release.Release || m.BuildNumber != 3739102 || len(m.Tables) != 11 || m.Records != 30 {
		t.Fatalf("meta = %+v", m)
	}
	if lt := m.Tables[9]; lt.Name != "translationLanguages" || lt.Kind != "string" || lt.Key != "language" {
		t.Fatalf("table = %+v", lt)
	}
}

func TestIndex(t *testing.T) {
	s, _ := newServer(t)
	r := do(t, s, "GET", "/", "")
	if r.code != 200 || !strings.HasPrefix(r.h.Get("Content-Type"), "text/plain") ||
		!strings.Contains(r.body, "SDE release 20261124T110633Z (build 3739102") ||
		!strings.Contains(r.body, "/v1/tables/{table}/batch?keys=") || r.h.Get("ETag") == "" {
		t.Fatalf("index: %d %v\n%s", r.code, r.h, r.body)
	}
	if r := do(t, s, "HEAD", "/", ""); r.code != 200 || r.h.Get("Content-Length") == "" {
		t.Fatalf("HEAD: %d %v", r.code, r.h)
	}
	if r := do(t, s, "POST", "/", ""); r.code != 405 || r.h.Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST: %d %v", r.code, r.h)
	}
	if r := do(t, s, "GET", "/nope", ""); r.code != 404 {
		t.Fatalf("/nope: %d", r.code)
	}
	if n := testutil.ToFloat64(s.m.requests.WithLabelValues("index", "200")); n != 2 {
		t.Fatalf("index requests = %v", n)
	}
}

func TestHealthz(t *testing.T) {
	s, _ := newServer(t)
	r := do(t, s, "GET", "/healthz", "")
	if r.code != 200 || r.body != "ok\n" || r.h.Get("Cache-Control") != "no-store" {
		t.Fatalf("healthz: %d %v %q", r.code, r.h, r.body)
	}
	if n := testutil.ToFloat64(s.m.requests.WithLabelValues("/healthz", "200")); n != 1 {
		t.Fatalf("healthz requests = %v", n)
	}
}

func TestCORS(t *testing.T) {
	s, _ := newServer(t)
	r := do(t, s, "GET", "/v1/tables/types/587", "", "Origin", "https://example.org")
	if r.h.Get("Access-Control-Allow-Origin") != "*" || !strings.Contains(r.h.Get("Access-Control-Expose-Headers"), "X-SDE-Release") {
		t.Fatalf("GET headers %v", r.h)
	}
	if r := do(t, s, "GET", "/v1/tables/types/9", ""); r.h.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("no CORS on errors")
	}
	r = do(t, s, "OPTIONS", "/v1/tables/types/batch", "", "Origin", "https://example.org", "Access-Control-Request-Method", "POST")
	if r.code != 204 || !strings.Contains(r.h.Get("Access-Control-Allow-Methods"), "POST") || r.h.Get("Access-Control-Allow-Headers") != "Content-Type" {
		t.Fatalf("preflight %d %v", r.code, r.h)
	}
}

func TestUnknownFieldsTakeNoIndex(t *testing.T) {
	s, _ := newServer(t)
	before := s.ix.Built()
	for _, q := range []string{"_=123", "utm_source=x", "groupID.x=1"} {
		if r := do(t, s, "GET", "/v1/tables/types?"+q, ""); r.code != 400 {
			t.Errorf("%s: %d", q, r.code)
		}
	}
	if s.ix.Built() != before {
		t.Fatalf("indexes %d -> %d", before, s.ix.Built())
	}
}

func TestConditional(t *testing.T) {
	s, _ := newServer(t)
	r := do(t, s, "GET", "/v1/tables/types/587", "")
	etag := r.h.Get("ETag")
	if etag != `"20261124T110633Z-test"` || r.h.Get("X-SDE-Release") != "20261124T110633Z" {
		t.Fatalf("headers %v", r.h)
	}
	if r := do(t, s, "GET", "/v1/tables/types/587", "", "If-None-Match", etag); r.code != 304 || r.body != "" {
		t.Fatalf("revalidation: %d %q", r.code, r.body)
	}
	if r := do(t, s, "GET", "/v1/tables/types/587", "", "If-None-Match", `"old"`); r.code != 200 {
		t.Fatalf("stale etag: %d", r.code)
	}
	if r := do(t, s, "GET", "/v1/tables/types/9", "", "If-None-Match", etag); r.code != 404 || r.h.Get("ETag") != "" {
		t.Fatalf("404 revalidated: %d %v", r.code, r.h)
	}
}

// Every answer that sends records names its release, the batches and
// POSTs too: clients key their caches on it.
func TestReleaseOnEveryAnswer(t *testing.T) {
	s, _ := newServer(t)
	for _, c := range []struct{ method, target, body string }{
		{"GET", "/v1/tables/types/587", ""},
		{"GET", "/v1/tables/types?groupID=25", ""},
		{"GET", "/v1/tables/types/batch?keys=34,35", ""},
		{"POST", "/v1/tables/types/batch", `{"keys": [34, 35]}`},
		{"GET", "/v1/tables/types/lookup?name=Rifter", ""},
		{"POST", "/v1/tables/types/lookup", `{"names": ["Rifter"]}`},
		{"GET", "/v1/tables/types/search?q=rif", ""},
		{"GET", "/v1/meta", ""},
	} {
		r := do(t, s, c.method, c.target, c.body)
		if r.code != 200 || r.h.Get("X-SDE-Release") != "20261124T110633Z" {
			t.Errorf("%s %s: %d, X-SDE-Release %q", c.method, c.target, r.code, r.h.Get("X-SDE-Release"))
		}
	}
	// A GET batch revalidates like any other GET; a POST is not cached.
	r := do(t, s, "GET", "/v1/tables/types/batch?keys=34", "")
	if etag := r.h.Get("ETag"); etag == "" {
		t.Fatal("GET batch has no ETag")
	} else if r := do(t, s, "GET", "/v1/tables/types/batch?keys=34", "", "If-None-Match", etag); r.code != 304 {
		t.Fatalf("GET batch revalidation: %d", r.code)
	}
	if r := do(t, s, "POST", "/v1/tables/types/batch", `{"keys": [34]}`); r.h.Get("ETag") != "" || r.h.Get("Cache-Control") != "" {
		t.Fatalf("POST batch carries validators %v", r.h)
	}
}

func TestMetrics(t *testing.T) {
	s, reg := newServer(t)
	do(t, s, "GET", "/v1/tables/types/587", "")
	do(t, s, "GET", "/v1/tables/types/9", "")
	do(t, s, "GET", "/v1/tables/types/batch?keys=34,35", "")
	do(t, s, "GET", "/nope", "")
	if n := testutil.ToFloat64(s.m.requests.WithLabelValues("/v1/tables/{table}/{key}", "200")); n != 1 {
		t.Errorf("record 200 = %v", n)
	}
	if n := testutil.ToFloat64(s.m.requests.WithLabelValues("/v1/tables/{table}/{key}", "404")); n != 1 {
		t.Errorf("record 404 = %v", n)
	}
	if n := testutil.ToFloat64(s.m.requests.WithLabelValues("other", "404")); n != 1 {
		t.Errorf("other = %v", n)
	}
	if n := testutil.ToFloat64(s.m.records.WithLabelValues("types")); n != 3 {
		t.Errorf("records = %v", n)
	}
	if n, err := testutil.GatherAndCount(reg, "evesde_pack_info"); err != nil || n != 1 {
		t.Errorf("pack_info: %d %v", n, err)
	}
	if n := testutil.ToFloat64(s.m.tables.WithLabelValues("types", "/v1/tables/{table}/{key}")); n != 2 {
		t.Errorf("table requests = %v", n)
	}
	do(t, s, "GET", "/v1/tables/nope/1", "")
	if n := testutil.ToFloat64(s.m.tables.WithLabelValues("unknown", "/v1/tables/{table}/{key}")); n != 1 {
		t.Errorf("unknown table = %v", n)
	}
	do(t, s, "GET", "/v1/tables/types/587", "", "User-Agent", "vip-portal-be/1.2 (+https://example)")
	do(t, s, "GET", "/v1/tables/types/587", "", "User-Agent", "Go-http-client/1.1")
	do(t, s, "GET", "/v1/tables/types/587", "", "User-Agent", "bad\x01agent")
	for client, want := range map[string]float64{"vip-portal-be": 1, "Go-http-client": 1, "other": 1} {
		if n := testutil.ToFloat64(s.m.clients.WithLabelValues(client)); n != want {
			t.Errorf("client %s = %v, want %v", client, n, want)
		}
	}
	if n := testutil.ToFloat64(s.m.bytes.WithLabelValues("/v1/tables/{table}/batch")); n != float64(len(`{"34":{"typeID":34,"groupID":18,"name":{"de":"Tritanium","en":"Tritanium"},"portionSize":1,"published":true,"volume":0.01},"35":{"typeID":35,"groupID":18,"name":{"en":"Pyerite"},"portionSize":1,"published":true}}`)) {
		t.Errorf("batch bytes = %v", n)
	}
	do(t, s, "GET", "/v1/tables/types?groupID=25&fields=typeID", "")
	do(t, s, "GET", "/v1/tables/types/lookup?name=rifter", "")
	if n, err := testutil.GatherAndCount(reg, "evesde_index_uses_total"); err != nil || n != 2 {
		t.Errorf("index uses series: %d %v", n, err)
	}
	if n, err := testutil.GatherAndCount(reg, "evesde_index_build_seconds"); err != nil || n != 2 {
		t.Errorf("index build series: %d %v", n, err)
	}
	if n, err := testutil.GatherAndCount(reg, "evesde_pack_resident_bytes"); err != nil || n != 0 {
		t.Errorf("resident on a heap pack: %d %v", n, err)
	}
}

func TestClientNames(t *testing.T) {
	c := clientNames{seen: map[string]bool{}}
	for ua, want := range map[string]string{
		"":                                "none",
		"capsuleers-site/2.0":             "capsuleers-site",
		"curl/8.17.0":                     "curl",
		"node":                            "node",
		"Mozilla/5.0 (X11; Linux x86_64)": "Mozilla",
		"weird name/1":                    "weird",
		"é/1":                             "other",
	} {
		if got := c.of(ua); got != want {
			t.Errorf("of(%q) = %q, want %q", ua, got, want)
		}
	}
	for i := range maxClients + 5 {
		c.of("client" + string(rune('a'+i%26)) + string(rune('a'+i/26)))
	}
	if got := c.of("late-client/1"); got != "other" {
		t.Errorf("past the cap: %q", got)
	}
	if got := c.of("curl/1"); got != "curl" {
		t.Errorf("seen before the cap: %q", got)
	}
}
