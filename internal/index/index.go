// Package index builds the lookups the pack itself does not have: records
// by the value of a field, and by name.
//
// Indexes are built on first use and kept for the life of the process, so
// startup costs nothing and memory only grows with what clients ask for.
// The server warms the common ones in the background.
package index

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dedo1911/eve-sde-server/internal/jsonx"
	"github.com/dedo1911/eve-sde-server/internal/pack"
)

// MaxIndexes caps the field and name indexes one process builds, so a
// client looping over every real field of every table cannot grow memory
// without end. Fields no record has never get an index.
const MaxIndexes = 512

// ErrTooMany is returned once MaxIndexes indexes exist.
var ErrTooMany = errors.New("index: too many indexes")

// Index holds the lazily built indexes of a pack.
type Index struct {
	p     *pack.Pack
	mu    sync.Mutex
	built map[string]*entry
	paths map[string]*pathSet
	// Limit caps the indexes built; MaxIndexes unless changed before use.
	Limit int
	// OnBuild, when set, is called after each index is built.
	OnBuild func(kind, table, field string, took time.Duration)
}

// pathSet holds every path to a scalar found in a table's records.
type pathSet struct {
	once sync.Once
	set  map[string]struct{}
	err  error
}

// UnknownFieldError means no record of the table has a value at the path.
// It is returned before an index is made, so made-up fields, such as the
// cache busters of a crawler, cost no index slot.
type UnknownFieldError struct{ Table, Path string }

func (e *UnknownFieldError) Error() string {
	return fmt.Sprintf("no record of %s has a field %s", e.Table, e.Path)
}

// Paths returns every dotted path that leads to a scalar in some record of
// t, arrays walked as in Field. It is computed once per table.
func (ix *Index) Paths(t *pack.Table) (map[string]struct{}, error) {
	ix.mu.Lock()
	ps, ok := ix.paths[t.Name]
	if !ok {
		ps = &pathSet{}
		ix.paths[t.Name] = ps
	}
	ix.mu.Unlock()
	ps.once.Do(func() {
		ps.set = map[string]struct{}{}
		for i := range t.Count {
			if err := collectPaths(ps.set, t.Record(i), ""); err != nil {
				ps.err = fmt.Errorf("%s key %s: %w", t.Name, t.KeyAt(i), err)
				return
			}
		}
	})
	return ps.set, ps.err
}

func collectPaths(set map[string]struct{}, raw []byte, prefix string) error {
	if len(raw) == 0 {
		return nil
	}
	var err error
	switch raw[0] {
	case '{':
		serr := jsonx.Members(raw, func(k string, v []byte) bool {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			err = collectPaths(set, v, p)
			return err == nil
		})
		if serr != nil {
			return serr
		}
		return err
	case '[':
		serr := jsonx.Elements(raw, func(v []byte) bool {
			err = collectPaths(set, v, prefix)
			return err == nil
		})
		if serr != nil {
			return serr
		}
		return err
	case 'n':
		return nil
	}
	if prefix != "" {
		set[prefix] = struct{}{}
	}
	return nil
}

type entry struct {
	once               sync.Once
	field              *Field
	names              *Names
	err                error
	kind, table, param string
	took               time.Duration // valid once done
	done               atomic.Bool
	uses               atomic.Uint64
}

// Stat describes one index.
type Stat struct {
	// Kind is "field" or "names"; Param the field path or the language.
	Kind, Table, Param string
	// Took is the build time, zero while building or when it failed.
	Took time.Duration
	// Uses counts the requests that read the index; the warm-up and the
	// indexes built from it do not count.
	Uses uint64
	// Size is the number of distinct values of a field index, or of
	// distinct names.
	Size int
}

// Stats lists the indexes, built or building, in no particular order.
func (ix *Index) Stats() []Stat {
	ix.mu.Lock()
	entries := make([]*entry, 0, len(ix.built))
	for _, e := range ix.built {
		entries = append(entries, e)
	}
	ix.mu.Unlock()
	out := make([]Stat, 0, len(entries))
	for _, e := range entries {
		st := Stat{Kind: e.kind, Table: e.table, Param: e.param, Uses: e.uses.Load()}
		if e.done.Load() {
			st.Took = e.took
			switch {
			case e.field != nil:
				st.Size = e.field.Values()
			case e.names != nil:
				st.Size = len(e.names.exact)
			}
		}
		out = append(out, st)
	}
	return out
}

// Build prepares the indexes of p. Nothing is computed yet.
func Build(p *pack.Pack) (*Index, error) {
	if _, ok := p.Table("types"); !ok {
		return nil, errors.New("pack has no types table")
	}
	return &Index{p: p, built: map[string]*entry{}, paths: map[string]*pathSet{}, Limit: MaxIndexes}, nil
}

func (ix *Index) entry(kind, table, param string, use bool) (*entry, error) {
	key := kind + "\x00" + table + "\x00" + param
	ix.mu.Lock()
	defer ix.mu.Unlock()
	e, ok := ix.built[key]
	if !ok {
		if len(ix.built) >= ix.Limit {
			return nil, ErrTooMany
		}
		e = &entry{kind: kind, table: table, param: param}
		ix.built[key] = e
	}
	if use {
		e.uses.Add(1)
	}
	return e, nil
}

// Warm is an index to build ahead of the first request asking for it.
type Warm struct {
	Table string
	// Field is a path for a field index, Lang a language for a name
	// index; one of the two is set.
	Field, Lang string
}

// DefaultWarm lists the indexes the cluster's clients use most: types by
// group, category, market group and name, the map by name and by parent.
var DefaultWarm = []Warm{
	{Table: "types", Field: "groupID"},
	{Table: "types", Field: "categoryID"},
	{Table: "types", Field: "published"},
	{Table: "types", Field: "marketGroupID"},
	{Table: "types", Lang: "en"},
	{Table: "groups", Field: "categoryID"},
	{Table: "groups", Lang: "en"},
	{Table: "mapSolarSystems", Lang: "en"},
	{Table: "mapSolarSystems", Field: "regionID"},
	{Table: "mapSolarSystems", Field: "constellationID"},
	{Table: "mapRegions", Lang: "en"},
	{Table: "mapConstellations", Lang: "en"},
	{Table: "mapStargates", Field: "solarSystemID"},
	// The celestials of a system, for /v1/map/nearest.
	{Table: "mapStars", Field: "solarSystemID"},
	{Table: "mapPlanets", Field: "solarSystemID"},
	{Table: "mapMoons", Field: "solarSystemID"},
	{Table: "mapAsteroidBelts", Field: "solarSystemID"},
	{Table: "npcStations", Field: "solarSystemID"},
	{Table: "mapSecondarySuns", Field: "solarSystemID"},
	{Table: "blueprints", Field: "activities.manufacturing.products.typeID"},
	{Table: "blueprints", Field: "activities.reaction.products.typeID"},
}

// Warm builds the listed indexes. Tables missing from the pack are
// skipped.
func (ix *Index) Warm(list []Warm) error {
	var errs []error
	for _, w := range list {
		t, ok := ix.p.Table(w.Table)
		if !ok {
			continue
		}
		var err error
		if w.Field != "" {
			_, err = ix.field(t, w.Field, false)
		} else {
			_, err = ix.names(t, w.Lang, false)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s %s%s: %w", w.Table, w.Field, w.Lang, err))
		}
	}
	return errors.Join(errs...)
}

func (ix *Index) finish(e *entry, start time.Time) {
	if e.err != nil {
		return
	}
	e.took = time.Since(start)
	e.done.Store(true)
	if ix.OnBuild != nil {
		ix.OnBuild(e.kind, e.table, e.param, e.took)
	}
}

// Built returns how many indexes exist.
func (ix *Index) Built() int {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return len(ix.built)
}

// Field indexes the records of a table by the values found at a path.
type Field struct {
	Table *pack.Table
	Path  string
	// postings maps a value to the positions of the records holding it,
	// in key order.
	postings map[string][]int32
}

// Lookup returns the positions of the records whose path holds value.
func (f *Field) Lookup(value string) []int32 { return f.postings[Normalize(value)] }

// Values returns the number of distinct values.
func (f *Field) Values() int { return len(f.postings) }

// Field returns the index of table on path, building it on first use.
//
// A path is a dotted list of object fields, such as "groupID" or
// "destination.solarSystemID". Arrays along the way are walked, so a
// record holds every value found in them:
// "activities.manufacturing.products.typeID" finds the blueprints making
// a type, "dogmaAttributes.attributeID" the types carrying an attribute.
// Only scalar leaves count: numbers, strings and booleans.
//
// types has one field CCP does not publish: categoryID, its group's
// category.
func (ix *Index) Field(t *pack.Table, path string) (*Field, error) { return ix.field(t, path, true) }

// field is Field; use says whether the call counts as a client's use.
func (ix *Index) field(t *pack.Table, path string, use bool) (*Field, error) {
	if err := checkPath(path); err != nil {
		return nil, err
	}
	if t.Name != "types" || path != "categoryID" {
		paths, err := ix.Paths(t)
		if err != nil {
			return nil, err
		}
		if _, ok := paths[path]; !ok {
			return nil, &UnknownFieldError{t.Name, path}
		}
	}
	e, err := ix.entry("field", t.Name, path, use)
	if err != nil {
		return nil, err
	}
	e.once.Do(func() {
		start := time.Now()
		if t.Name == "types" && path == "categoryID" {
			e.field, e.err = ix.typeCategories(t)
		} else {
			e.field, e.err = buildField(t, path)
		}
		ix.finish(e, start)
	})
	return e.field, e.err
}

func checkPath(path string) error {
	if path == "" || len(path) > 200 {
		return fmt.Errorf("bad field %q", path)
	}
	for seg := range strings.SplitSeq(path, ".") {
		if seg == "" {
			return fmt.Errorf("bad field %q", path)
		}
	}
	return nil
}

func buildField(t *pack.Table, path string) (*Field, error) {
	segs := strings.Split(path, ".")
	f := &Field{Table: t, Path: path, postings: map[string][]int32{}}
	var vals []string
	for i := range t.Count {
		var err error
		vals, err = extract(vals[:0], t.Record(i), segs)
		if err != nil {
			return nil, fmt.Errorf("%s key %s: %w", t.Name, t.KeyAt(i), err)
		}
		for j, v := range vals {
			if slices.Contains(vals[:j], v) {
				continue
			}
			f.postings[v] = append(f.postings[v], int32(i))
		}
	}
	return f, nil
}

// extract appends the scalar values found at segs in a JSON value.
func extract(dst []string, raw []byte, segs []string) ([]string, error) {
	if len(raw) == 0 {
		return dst, nil
	}
	switch raw[0] {
	case '[':
		var err error
		serr := jsonx.Elements(raw, func(v []byte) bool {
			dst, err = extract(dst, v, segs)
			return err == nil
		})
		if serr != nil {
			return nil, serr
		}
		return dst, err
	case '{':
		if len(segs) == 0 {
			return dst, nil
		}
		v, ok, err := jsonx.Member(raw, segs[0])
		if err != nil || !ok {
			return dst, err
		}
		return extract(dst, v, segs[1:])
	}
	if len(segs) > 0 {
		return dst, nil
	}
	if v, ok := scalar(raw); ok {
		dst = append(dst, v)
	}
	return dst, nil
}

// scalar turns a JSON scalar into the form values are indexed under.
func scalar(raw []byte) (string, bool) {
	switch raw[0] {
	case '"':
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return "", false
		}
		return s, true
	case 't', 'f':
		return string(raw), true
	case 'n':
		return "", false
	}
	return Normalize(string(raw)), true
}

// Normalize writes a number the way the index stores it, so 25, 25.0 and
// 2.5e1 all find the same records. Anything else is returned unchanged.
func Normalize(v string) string {
	if v == "" || (v[0] != '-' && (v[0] < '0' || v[0] > '9')) {
		return v
	}
	if n, err := strconv.ParseInt(v, 10, 64); err == nil {
		return strconv.FormatInt(n, 10)
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return v
	}
	if f == math.Trunc(f) && math.Abs(f) < 1<<53 {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// typeCategories indexes types by their group's category.
func (ix *Index) typeCategories(types *pack.Table) (*Field, error) {
	groups, ok := ix.p.Table("groups")
	if !ok {
		return nil, errors.New("pack has no groups table")
	}
	gf, err := ix.field(groups, "categoryID", false)
	if err != nil {
		return nil, err
	}
	catOfGroup := map[string]string{}
	for cat, gs := range gf.postings {
		for _, g := range gs {
			catOfGroup[groups.KeyAt(int(g))] = cat
		}
	}
	byGroup, err := ix.field(types, "groupID", false)
	if err != nil {
		return nil, err
	}
	f := &Field{Table: types, Path: "categoryID", postings: map[string][]int32{}}
	for g, ts := range byGroup.postings {
		if cat, ok := catOfGroup[g]; ok {
			f.postings[cat] = append(f.postings[cat], ts...)
		}
	}
	for _, ts := range f.postings {
		slices.Sort(ts)
	}
	return f, nil
}

// Names indexes a table by the name field of its records, in one
// language.
type Names struct {
	Table *pack.Table
	Lang  string
	// lower holds the lowercased name of every record, "" when it has
	// none; published says whether the record is published, true for
	// tables without the field.
	lower     []string
	published []bool
	exact     map[string][]int32
}

// Names returns the name index of a table in lang, building it on first
// use. The name is the record's top-level "name": a localized string, in
// lang or else English, or a plain string. Matching ignores case.
func (ix *Index) Names(t *pack.Table, lang string) (*Names, error) { return ix.names(t, lang, true) }

func (ix *Index) names(t *pack.Table, lang string, use bool) (*Names, error) {
	if !jsonx.IsLanguage(lang) {
		return nil, fmt.Errorf("bad lang %q", lang)
	}
	e, err := ix.entry("names", t.Name, lang, use)
	if err != nil {
		return nil, err
	}
	e.once.Do(func() {
		start := time.Now()
		e.names, e.err = buildNames(t, lang)
		ix.finish(e, start)
	})
	return e.names, e.err
}

// ErrNoNames means the table has no name field.
var ErrNoNames = errors.New("index: table has no names")

func buildNames(t *pack.Table, lang string) (*Names, error) {
	n := &Names{
		Table:     t,
		Lang:      lang,
		lower:     make([]string, t.Count),
		published: make([]bool, t.Count),
		exact:     map[string][]int32{},
	}
	found := false
	for i := range t.Count {
		var rawName []byte
		n.published[i] = true
		err := jsonx.Members(t.Record(i), func(k string, v []byte) bool {
			switch k {
			case "name":
				rawName = v
			case "published":
				n.published[i] = string(v) != "false"
			}
			return true
		})
		if err != nil {
			return nil, fmt.Errorf("%s key %s: %w", t.Name, t.KeyAt(i), err)
		}
		name := nameIn(rawName, lang)
		if name == "" {
			continue
		}
		found = true
		low := strings.ToLower(name)
		n.lower[i] = low
		n.exact[low] = append(n.exact[low], int32(i))
	}
	if !found {
		return nil, ErrNoNames
	}
	for _, ps := range n.exact {
		slices.SortStableFunc(ps, func(a, b int32) int { return n.better(a, b) })
	}
	return n, nil
}

// better orders two records with the same name: published first, then
// key order, so the answer never depends on map iteration.
func (n *Names) better(a, b int32) int {
	if n.published[a] != n.published[b] {
		if n.published[a] {
			return -1
		}
		return 1
	}
	return int(a - b)
}

func nameIn(raw json.RawMessage, lang string) string {
	if len(raw) == 0 {
		return ""
	}
	if raw[0] == '"' {
		var s string
		json.Unmarshal(raw, &s)
		return s
	}
	var loc map[string]string
	if json.Unmarshal(raw, &loc) != nil {
		return ""
	}
	if s := loc[lang]; s != "" {
		return s
	}
	return loc["en"]
}

// Exact returns the records named name, ignoring case, published first.
func (n *Names) Exact(name string) []int32 {
	return n.exact[strings.ToLower(strings.TrimSpace(name))]
}

// Published reports whether record i is published.
func (n *Names) Published(i int32) bool { return n.published[i] }

// Match is a search result.
type Match struct {
	Pos  int32
	Rank int // 0 exact, 1 prefix, 2 word prefix, 3 substring
}

// Search returns the records whose name contains q, ignoring case: exact
// matches first, then prefixes, then a word starting with q, then the
// rest; within a rank published records first, then shorter names, then
// key order. allow, when not nil, filters the candidates.
func (n *Names) Search(q string, limit int, allow func(int32) bool) []Match {
	q = strings.ToLower(strings.TrimSpace(q))
	if q == "" || limit <= 0 {
		return nil
	}
	var out []Match
	for i, low := range n.lower {
		if low == "" {
			continue
		}
		at := strings.Index(low, q)
		if at < 0 {
			continue
		}
		pos := int32(i)
		if allow != nil && !allow(pos) {
			continue
		}
		rank := 3
		switch {
		case len(low) == len(q):
			rank = 0
		case at == 0:
			rank = 1
		case wordPrefix(low, q):
			rank = 2
		}
		out = append(out, Match{pos, rank})
	}
	slices.SortFunc(out, func(a, b Match) int {
		if a.Rank != b.Rank {
			return a.Rank - b.Rank
		}
		if n.published[a.Pos] != n.published[b.Pos] {
			if n.published[a.Pos] {
				return -1
			}
			return 1
		}
		if la, lb := len(n.lower[a.Pos]), len(n.lower[b.Pos]); la != lb {
			return la - lb
		}
		return int(a.Pos - b.Pos)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// wordPrefix reports whether q starts a word of s past its first one.
func wordPrefix(s, q string) bool {
	for i := 1; i < len(s); i++ {
		c := s[i-1]
		if (c == ' ' || c == '-' || c == '\'' || c == '(' || c == '/') && strings.HasPrefix(s[i:], q) {
			return true
		}
	}
	return false
}
