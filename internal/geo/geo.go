// Package geo answers questions about the New Eden map that need the
// whole graph or every position at once: gate routes, jump distances,
// systems in light-year range, the celestial nearest to a point.
//
// Clients would otherwise hold the map in memory to answer them, and the
// celestials alone (planets, moons, belts) are 270 MB of JSON.
package geo

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"

	"github.com/dedo1911/eve-sde-server/internal/index"
	"github.com/dedo1911/eve-sde-server/internal/jsonx"
	"github.com/dedo1911/eve-sde-server/internal/pack"
)

// LightYear is the light year in meters, the unit of SDE positions.
const LightYear = 9460730472580800.0

// Map is the solar systems and the gates between them.
type Map struct {
	ids  []int64 // solarSystemID, sorted
	pos  [][3]float64
	sec  []float64
	adj  [][]int32 // gate neighbors, by position in ids, sorted
	ix   *index.Index
	pack *pack.Pack
}

// Build reads mapSolarSystems and mapStargates.
func Build(p *pack.Pack, ix *index.Index) (*Map, error) {
	systems, ok := p.Table("mapSolarSystems")
	if !ok {
		return nil, errors.New("pack has no mapSolarSystems table")
	}
	gates, ok := p.Table("mapStargates")
	if !ok {
		return nil, errors.New("pack has no mapStargates table")
	}
	m := &Map{
		ids:  make([]int64, systems.Count),
		pos:  make([][3]float64, systems.Count),
		sec:  make([]float64, systems.Count),
		adj:  make([][]int32, systems.Count),
		ix:   ix,
		pack: p,
	}
	for i := range systems.Count {
		rec := systems.Record(i)
		m.ids[i] = systems.IntKeyAt(i)
		var err error
		if m.pos[i], err = position(rec); err != nil {
			return nil, fmt.Errorf("system %d: %w", m.ids[i], err)
		}
		if v, ok, _ := jsonx.Member(rec, "securityStatus"); ok {
			m.sec[i], _ = strconv.ParseFloat(string(v), 64)
		}
	}
	for i := range gates.Count {
		rec := gates.Record(i)
		from, err1 := intMember(rec, "solarSystemID")
		dest, ok, err2 := jsonx.Member(rec, "destination")
		if err1 != nil || err2 != nil || !ok {
			return nil, fmt.Errorf("stargate %d: no solarSystemID or destination", gates.IntKeyAt(i))
		}
		to, err := intMember(dest, "solarSystemID")
		if err != nil {
			return nil, fmt.Errorf("stargate %d: %w", gates.IntKeyAt(i), err)
		}
		a, okA := m.find(from)
		b, okB := m.find(to)
		if !okA || !okB {
			continue
		}
		if !slices.Contains(m.adj[a], int32(b)) {
			m.adj[a] = append(m.adj[a], int32(b))
		}
		if !slices.Contains(m.adj[b], int32(a)) {
			m.adj[b] = append(m.adj[b], int32(a))
		}
	}
	for _, n := range m.adj {
		slices.Sort(n)
	}
	return m, nil
}

func intMember(obj []byte, name string) (int64, error) {
	v, ok, err := jsonx.Member(obj, name)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("no %s", name)
	}
	return strconv.ParseInt(string(v), 10, 64)
}

// position reads a record's position; ok is false when it has none.
func position(rec []byte) ([3]float64, error) {
	var p [3]float64
	v, ok, err := jsonx.Member(rec, "position")
	if err != nil || !ok {
		return p, err
	}
	for i, axis := range []string{"x", "y", "z"} {
		c, ok, err := jsonx.Member(v, axis)
		if err != nil {
			return p, err
		}
		if !ok {
			return p, fmt.Errorf("position has no %s", axis)
		}
		if p[i], err = strconv.ParseFloat(string(c), 64); err != nil {
			return p, err
		}
	}
	return p, nil
}

func (m *Map) find(id int64) (int, bool) { return slices.BinarySearch(m.ids, id) }

// Systems returns the number of systems.
func (m *Map) Systems() int { return len(m.ids) }

// IDs returns every solar system id, sorted. Do not modify it.
func (m *Map) IDs() []int64 { return m.ids }

// ErrNoSystem means a system id is not in the SDE.
type ErrNoSystem int64

func (e ErrNoSystem) Error() string { return fmt.Sprintf("no solar system %d", int64(e)) }

// Route returns the shortest gate route from one system to another, both
// included, avoiding the systems in avoid (the ends are never avoided).
// ok is false when no route exists.
func (m *Map) Route(from, to int64, avoid []int64) (route []int64, ok bool, err error) {
	a, okA := m.find(from)
	if !okA {
		return nil, false, ErrNoSystem(from)
	}
	b, okB := m.find(to)
	if !okB {
		return nil, false, ErrNoSystem(to)
	}
	blocked := make([]bool, len(m.ids))
	for _, id := range avoid {
		if i, ok := m.find(id); ok && i != a && i != b {
			blocked[i] = true
		}
	}
	prev := make([]int32, len(m.ids))
	for i := range prev {
		prev[i] = -1
	}
	prev[a] = int32(a)
	queue := []int32{int32(a)}
	for len(queue) > 0 && prev[b] < 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, n := range m.adj[cur] {
			if prev[n] >= 0 || blocked[n] {
				continue
			}
			prev[n] = cur
			queue = append(queue, n)
		}
	}
	if prev[b] < 0 {
		return nil, false, nil
	}
	for i := int32(b); ; i = prev[i] {
		route = append(route, m.ids[i])
		if int(i) == a {
			break
		}
	}
	slices.Reverse(route)
	return route, true, nil
}

// Jumps returns every system within max gate jumps of from, with its
// distance in jumps.
func (m *Map) Jumps(from int64, max int) (map[int64]int, error) {
	a, ok := m.find(from)
	if !ok {
		return nil, ErrNoSystem(from)
	}
	dist := make([]int, len(m.ids))
	for i := range dist {
		dist[i] = -1
	}
	dist[a] = 0
	out := map[int64]int{from: 0}
	queue := []int32{int32(a)}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		if dist[cur] == max {
			continue
		}
		for _, n := range m.adj[cur] {
			if dist[n] >= 0 {
				continue
			}
			dist[n] = dist[cur] + 1
			out[m.ids[n]] = dist[n]
			queue = append(queue, n)
		}
	}
	return out, nil
}

// Neighbors returns the systems one gate away.
func (m *Map) Neighbors(id int64) ([]int64, error) {
	a, ok := m.find(id)
	if !ok {
		return nil, ErrNoSystem(id)
	}
	out := make([]int64, len(m.adj[a]))
	for i, n := range m.adj[a] {
		out[i] = m.ids[n]
	}
	return out, nil
}

// InRange is a system within a light-year range.
type InRange struct {
	SolarSystemID  int64   `json:"solarSystemID"`
	LY             float64 `json:"ly"`
	SecurityStatus float64 `json:"securityStatus"`
}

// Range returns the systems within ly light years of from, itself
// excluded, nearest first. Wormhole and abyssal systems have positions in
// a space of their own; filtering what a jump drive can reach is the
// caller's business.
func (m *Map) Range(from int64, ly float64) ([]InRange, error) {
	a, ok := m.find(from)
	if !ok {
		return nil, ErrNoSystem(from)
	}
	max := ly * LightYear
	var out []InRange
	for i, p := range m.pos {
		if i == a {
			continue
		}
		if d := dist(m.pos[a], p); d <= max {
			out = append(out, InRange{m.ids[i], d / LightYear, m.sec[i]})
		}
	}
	slices.SortFunc(out, func(x, y InRange) int {
		if x.LY != y.LY {
			if x.LY < y.LY {
				return -1
			}
			return 1
		}
		return int(x.SolarSystemID - y.SolarSystemID)
	})
	return out, nil
}

func dist(a, b [3]float64) float64 {
	dx, dy, dz := a[0]-b[0], a[1]-b[1], a[2]-b[2]
	return math.Sqrt(dx*dx + dy*dy + dz*dz)
}

// Celestial is the thing nearest to a point inside a system.
type Celestial struct {
	Table    string  `json:"table"`
	Key      string  `json:"key"`
	Distance float64 `json:"distance"`
	// Record is the celestial's record, nil for the star when the pack
	// has no mapStars.
	Record []byte `json:"-"`
}

// celestialTables hold what a killmail can be near. Stars sit at the
// origin of their system and have no position of their own.
var celestialTables = []string{"mapPlanets", "mapMoons", "mapAsteroidBelts", "npcStations", "mapStargates", "mapSecondarySuns"}

// Nearest returns the celestial of a system nearest to pos, in meters
// from the system's origin, among the tables named in only (every
// celestial table when empty).
func (m *Map) Nearest(system int64, pos [3]float64, only []string) (Celestial, error) {
	if _, ok := m.find(system); !ok {
		return Celestial{}, ErrNoSystem(system)
	}
	key := strconv.FormatInt(system, 10)
	best := Celestial{Distance: math.Inf(1)}
	want := func(t string) bool { return len(only) == 0 || slices.Contains(only, t) }
	if stars, ok := m.pack.Table("mapStars"); ok && want("mapStars") {
		f, err := m.ix.Field(stars, "solarSystemID")
		if err != nil {
			return best, err
		}
		for _, i := range f.Lookup(key) {
			if d := dist(pos, [3]float64{}); d < best.Distance {
				best = Celestial{"mapStars", stars.KeyAt(int(i)), d, stars.Record(int(i))}
			}
		}
	}
	for _, name := range celestialTables {
		t, ok := m.pack.Table(name)
		if !ok || !want(name) {
			continue
		}
		f, err := m.ix.Field(t, "solarSystemID")
		if err != nil {
			return best, err
		}
		for _, i := range f.Lookup(key) {
			rec := t.Record(int(i))
			p, err := position(rec)
			if err != nil {
				return best, fmt.Errorf("%s %s: %w", name, t.KeyAt(int(i)), err)
			}
			if d := dist(pos, p); d < best.Distance {
				best = Celestial{name, t.KeyAt(int(i)), d, rec}
			}
		}
	}
	if math.IsInf(best.Distance, 1) {
		return best, fmt.Errorf("no celestial in system %d", system)
	}
	return best, nil
}

// CelestialTables lists the tables Nearest searches.
func CelestialTables() []string { return append([]string{"mapStars"}, celestialTables...) }
