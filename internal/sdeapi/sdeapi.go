// Package sdeapi reads CCP's static data export through the SDE API at
// sde.evetech.net.
//
// A release index lists the release, its build number and, per table, a
// JSON Lines file and a JSON Schema. The schema's x-sde-key names the
// field that holds each record's id (typeID, solarSystemID, language...).
// Only the current and the previous release are kept online, so release
// URLs are read fresh from the index on every run and never stored.
package sdeapi

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/dedo1911/eve-sde-server/internal/pack"
)

// DefaultBaseURL lists the Tranquility releases.
const DefaultBaseURL = "https://sde.evetech.net/tranquility/"

// Client reads the SDE API.
type Client struct {
	HTTP      *http.Client
	UserAgent string
	// BaseURL lists the releases of a tenant; DefaultBaseURL when empty.
	BaseURL string
}

// Info identifies a release. Build numbers are not unique: several
// releases can share one, so Release is the identity.
type Info struct {
	Release     string `json:"release"`
	BuildNumber int64  `json:"buildNumber"`
	ReleaseDate string `json:"releaseDate"`
}

// Release is the index of one release.
type Release struct {
	Info
	Tables map[string]TableRef `json:"tables"`
}

// TableRef is one table of a release index.
type TableRef struct {
	Version string `json:"version"`
	JSONL   struct {
		URL             string `json:"url"`
		RecordSchemaURL string `json:"recordSchemaUrl"`
	} `json:"jsonl"`
}

// Release reads the index of a release, such as "20261124T110633Z", or of
// the latest one when name is empty.
func (c *Client) Release(ctx context.Context, name string) (*Release, error) {
	if name == "" {
		name = "latest"
	}
	base := c.BaseURL
	if base == "" {
		base = DefaultBaseURL
	}
	url := strings.TrimSuffix(base, "/") + "/" + name + "/"
	var r Release
	if err := c.getJSON(ctx, url, &r); err != nil {
		return nil, err
	}
	if r.Release == "" || r.BuildNumber == 0 || len(r.Tables) == 0 {
		return nil, fmt.Errorf("sdeapi: %s: not a release index", url)
	}
	return &r, nil
}

// Table downloads a whole table: its key field, the key's type and every
// record, each checked to be one JSON object carrying its key.
func (c *Client) Table(ctx context.Context, r *Release, name string) (pack.TableInput, error) {
	ref, ok := r.Tables[name]
	if !ok || ref.JSONL.URL == "" || ref.JSONL.RecordSchemaURL == "" {
		return pack.TableInput{}, fmt.Errorf("sdeapi: release %s has no JSONL table %q", r.Release, name)
	}
	var schema struct {
		Key        string `json:"x-sde-key"`
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err := c.getJSON(ctx, ref.JSONL.RecordSchemaURL, &schema); err != nil {
		return pack.TableInput{}, err
	}
	if schema.Key == "" {
		return pack.TableInput{}, fmt.Errorf("sdeapi: %s: schema names no x-sde-key", name)
	}
	t := pack.TableInput{Name: name, Key: schema.Key, Version: ref.Version}
	switch typ := schema.Properties[schema.Key].Type; typ {
	case "integer":
		t.Kind = pack.KeyInt
	case "string":
		t.Kind = pack.KeyString
	default:
		return pack.TableInput{}, fmt.Errorf("sdeapi: %s: key %s has type %q", name, schema.Key, typ)
	}
	body, err := c.get(ctx, ref.JSONL.URL)
	if err != nil {
		return pack.TableInput{}, err
	}
	defer body.Close()
	t.Records, err = ReadRecords(body, t.Key, t.Kind)
	if err != nil {
		return pack.TableInput{}, fmt.Errorf("sdeapi: %s: %w", name, err)
	}
	if len(t.Records) == 0 {
		return pack.TableInput{}, fmt.Errorf("sdeapi: %s: no records", name)
	}
	return t, nil
}

// ReadRecords reads JSON Lines records and their key field. Each record is
// compacted, so a pretty-printed file would still give one line apiece.
func ReadRecords(r io.Reader, key string, kind pack.KeyKind) ([]pack.Record, error) {
	var recs []pack.Record
	br := bufio.NewReaderSize(r, 1<<20)
	for n := 1; ; n++ {
		line, err := br.ReadBytes('\n')
		if line = bytes.TrimSpace(line); len(line) > 0 {
			rec, perr := parseRecord(line, key, kind)
			if perr != nil {
				return nil, fmt.Errorf("line %d: %w", n, perr)
			}
			recs = append(recs, rec)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	return recs, nil
}

func parseRecord(line []byte, key string, kind pack.KeyKind) (pack.Record, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return pack.Record{}, err
	}
	raw, ok := fields[key]
	if !ok {
		return pack.Record{}, fmt.Errorf("no %s", key)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, line); err != nil {
		return pack.Record{}, err
	}
	rec := pack.Record{Data: buf.Bytes()}
	if kind == pack.KeyInt {
		n, err := strconv.ParseInt(string(raw), 10, 64)
		if err != nil {
			return pack.Record{}, fmt.Errorf("%s is not an integer: %s", key, raw)
		}
		rec.Int = n
	} else {
		if err := json.Unmarshal(raw, &rec.Str); err != nil {
			return pack.Record{}, fmt.Errorf("%s is not a string: %s", key, raw)
		}
		if rec.Str == "" {
			return pack.Record{}, fmt.Errorf("%s is empty", key)
		}
	}
	return rec, nil
}

func (c *Client) getJSON(ctx context.Context, url string, v any) error {
	body, err := c.get(ctx, url)
	if err != nil {
		return err
	}
	defer body.Close()
	if err := json.NewDecoder(body).Decode(v); err != nil {
		return fmt.Errorf("sdeapi: %s: %w", url, err)
	}
	return nil
}

// get follows redirects (latest/ and the table URLs redirect) and undoes
// the gzip the API applies to every file. Go's transport does that on its
// own only when it asked for gzip itself.
func (c *Client) get(ctx context.Context, url string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if c.UserAgent != "" {
		req.Header.Set("User-Agent", c.UserAgent)
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("sdeapi: GET %s: %s", url, resp.Status)
	}
	if !resp.Uncompressed && strings.EqualFold(resp.Header.Get("Content-Encoding"), "gzip") {
		zr, err := gzip.NewReader(resp.Body)
		if err != nil {
			resp.Body.Close()
			return nil, fmt.Errorf("sdeapi: GET %s: %w", url, err)
		}
		return readCloser{zr, resp.Body}, nil
	}
	return resp.Body, nil
}

type readCloser struct {
	io.Reader
	body io.Closer
}

func (r readCloser) Close() error { return r.body.Close() }
