package sdeapi

import (
	"bytes"
	"compress/gzip"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/dedo1911/eve-sde-server/internal/pack"
)

// fakeAPI serves a release index like sde.evetech.net: latest/ redirects
// to the release, tables redirect to blobs, and every blob is gzipped
// whatever the client asked for.
func fakeAPI(t *testing.T, blobs map[string]string) *httptest.Server {
	t.Helper()
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tranquility/latest/", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/tranquility/20261124T110633Z/", http.StatusFound)
	})
	mux.HandleFunc("GET /tranquility/20261124T110633Z/", func(w http.ResponseWriter, r *http.Request) {
		var tables []string
		for _, name := range []string{"types", "translationLanguages", "broken", "floaty", "empty"} {
			u := srv.URL + "/tranquility/20261124T110633Z/" + name
			tables = append(tables, fmt.Sprintf(`%q: {"version": "v-%s", "jsonl": {"url": %q, "recordSchemaUrl": %q}}`,
				name, name, u+".jsonl", u+".schema.json"))
		}
		fmt.Fprintf(w, `{"release": "20261124T110633Z", "buildNumber": 3739102, "releaseDate": "2026-11-24T11:06:33Z", "tables": {%s}}`,
			strings.Join(tables, ","))
	})
	mux.HandleFunc("GET /tranquility/20261124T110633Z/{file}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/blobs/"+r.PathValue("file"), http.StatusFound)
	})
	mux.HandleFunc("GET /blobs/{file}", func(w http.ResponseWriter, r *http.Request) {
		body, ok := blobs[r.PathValue("file")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		var buf bytes.Buffer
		zw := gzip.NewWriter(&buf)
		zw.Write([]byte(body))
		zw.Close()
		w.Header().Set("Content-Encoding", "gzip")
		w.Write(buf.Bytes())
	})
	srv = httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestClient(t *testing.T) {
	srv := fakeAPI(t, map[string]string{
		"types.schema.json": `{"type": "object", "x-sde-key": "typeID", "properties": {"typeID": {"type": "integer"}}}`,
		"types.jsonl": `{"typeID": 34, "name": {"en": "Tritanium"}}` + "\n" +
			"\n" + `{ "typeID" : 22456 , "published": true }` + "\n",
		"translationLanguages.schema.json": `{"x-sde-key": "language", "properties": {"language": {"type": "string"}}}`,
		"translationLanguages.jsonl":       `{"language": "en", "name": "English"}`,
		"broken.schema.json":               `{"x-sde-key": "brokenID", "properties": {"brokenID": {"type": "integer"}}}`,
		"broken.jsonl":                     `{"brokenID": 1}` + "\n" + `{"_key": 2}` + "\n",
		"floaty.schema.json":               `{"x-sde-key": "id", "properties": {"id": {"type": "integer"}}}`,
		"floaty.jsonl":                     `{"id": 1.5}`,
		"empty.schema.json":                `{"x-sde-key": "id", "properties": {"id": {"type": "integer"}}}`,
		"empty.jsonl":                      "\n",
	})
	// Ask for identity like a client that sets its own Accept-Encoding:
	// the blobs still come gzipped.
	hc := &http.Client{Transport: &http.Transport{DisableCompression: true}}
	for _, c := range []*Client{
		{BaseURL: srv.URL + "/tranquility/"},
		{BaseURL: srv.URL + "/tranquility", HTTP: hc},
	} {
		ctx := context.Background()
		r, err := c.Release(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		want := Info{Release: "20261124T110633Z", BuildNumber: 3739102, ReleaseDate: "2026-11-24T11:06:33Z"}
		if r.Info != want {
			t.Fatalf("info = %+v, want %+v", r.Info, want)
		}
		if r2, err := c.Release(ctx, "20261124T110633Z"); err != nil || r2.Info != want {
			t.Fatalf("release by name = %+v, %v", r2, err)
		}

		types, err := c.Table(ctx, r, "types")
		if err != nil {
			t.Fatal(err)
		}
		if types.Key != "typeID" || types.Kind != pack.KeyInt || types.Version != "v-types" || len(types.Records) != 2 {
			t.Fatalf("types = %+v", types)
		}
		if rec := types.Records[1]; rec.Int != 22456 || string(rec.Data) != `{"typeID":22456,"published":true}` {
			t.Fatalf("record = %d %s", rec.Int, rec.Data)
		}
		langs, err := c.Table(ctx, r, "translationLanguages")
		if err != nil || langs.Kind != pack.KeyString || langs.Records[0].Str != "en" {
			t.Fatalf("translationLanguages = %+v, %v", langs, err)
		}
		for name, msg := range map[string]string{
			"broken":  "line 2: no brokenID",
			"floaty":  "not an integer",
			"empty":   "no records",
			"missing": "no JSONL table",
		} {
			if _, err := c.Table(ctx, r, name); err == nil || !strings.Contains(err.Error(), msg) {
				t.Errorf("%s: err = %v, want %q", name, err, msg)
			}
		}
	}
	if _, err := (&Client{BaseURL: srv.URL + "/nope/"}).Release(context.Background(), ""); err == nil {
		t.Fatal("missing release accepted")
	}
}
