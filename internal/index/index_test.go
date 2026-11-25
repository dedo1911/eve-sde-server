package index

import (
	"errors"
	"slices"
	"testing"

	"github.com/dedo1911/eve-sde-server/internal/pack"
	"github.com/dedo1911/eve-sde-server/internal/packtest"
)

func keys(t *pack.Table, pos []int32) []string {
	out := make([]string, len(pos))
	for i, p := range pos {
		out[i] = t.KeyAt(int(p))
	}
	return out
}

func TestField(t *testing.T) {
	p := packtest.Pack(t)
	ix, err := Build(p)
	if err != nil {
		t.Fatal(err)
	}
	types, _ := p.Table("types")
	bps, _ := p.Table("blueprints")
	systems, _ := p.Table("mapSolarSystems")
	cases := []struct {
		table *pack.Table
		path  string
		value string
		want  []string
	}{
		{types, "groupID", "25", []string{"100", "587", "591", "29000", "44992"}},
		{types, "groupID", "25.0", []string{"100", "587", "591", "29000", "44992"}},
		{types, "published", "false", []string{"100", "29000"}},
		{types, "categoryID", "16", []string{"3300"}},
		{types, "categoryID", "4", []string{"34", "35"}},
		{types, "marketGroupID", "64", []string{"587"}},
		{types, "name.en", "Rifter", []string{"100", "587", "29000"}},
		{bps, "activities.manufacturing.products.typeID", "587", []string{"691"}},
		{bps, "activities.reaction.products.typeID", "34", []string{"999"}},
		{bps, "activities.manufacturing.materials.typeID", "34", []string{"691"}},
		{systems, "regionID", "10000002", []string{"30000142", "30000144"}},
		{systems, "stargateIDs", "50001250", []string{"30000144"}},
		{systems, "securityStatus", "1", []string{"30002187"}},
		{types, "groupID", "999", []string{}},
	}
	for _, c := range cases {
		f, err := ix.Field(c.table, c.path)
		if err != nil {
			t.Fatalf("%s %s: %v", c.table.Name, c.path, err)
		}
		if got := keys(c.table, f.Lookup(c.value)); !slices.Equal(got, c.want) {
			t.Errorf("%s %s=%s: got %v, want %v", c.table.Name, c.path, c.value, got, c.want)
		}
	}
	for _, bad := range []string{"nope", "groupID.x", "name", "name.it"} {
		var ufe *UnknownFieldError
		if _, err := ix.Field(types, bad); !errors.As(err, &ufe) {
			t.Errorf("Field(%q) = %v, want UnknownFieldError", bad, err)
		}
	}
	before := ix.Built()
	ix.Field(types, "made-up")
	if ix.Built() != before {
		t.Error("an unknown field took an index slot")
	}
	for _, bad := range []string{"", "a..b", ".a", "a."} {
		if _, err := ix.Field(types, bad); err == nil {
			t.Errorf("path %q accepted", bad)
		}
	}
}

func TestNormalize(t *testing.T) {
	for in, want := range map[string]string{
		"25": "25", "25.0": "25", "2.5e1": "25", "-3": "-3", "0.945913": "0.945913",
		"1e300": "1e+300", "abc": "abc", "": "", "true": "true",
	} {
		if got := Normalize(in); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNames(t *testing.T) {
	p := packtest.Pack(t)
	ix, _ := Build(p)
	types, _ := p.Table("types")
	n, err := ix.Names(types, "en")
	if err != nil {
		t.Fatal(err)
	}
	// Published first, then key order.
	if got := keys(types, n.Exact("  rIFTER ")); !slices.Equal(got, []string{"587", "100", "29000"}) {
		t.Fatalf("Exact = %v", got)
	}
	got := n.Search("rift", 10, nil)
	var gotKeys []string
	for _, m := range got {
		gotKeys = append(gotKeys, types.KeyAt(int(m.Pos)))
	}
	// Exact "rifter" is not "rift": all three Rifters are prefixes, the
	// published one first; then the word match.
	if want := []string{"587", "100", "29000", "44992"}; !slices.Equal(gotKeys, want) {
		t.Fatalf("Search = %v, want %v", gotKeys, want)
	}
	if got := n.Search("rifter", 1, nil); len(got) != 1 || got[0].Rank != 0 || types.KeyAt(int(got[0].Pos)) != "587" {
		t.Fatalf("Search exact = %+v", got)
	}
	allow := func(p int32) bool { return types.KeyAt(int(p)) == "44992" }
	if got := n.Search("rift", 10, allow); len(got) != 1 || got[0].Rank != 2 {
		t.Fatalf("Search allow = %+v", got)
	}

	zh, _ := ix.Names(types, "zh")
	if got := keys(types, zh.Exact("裂谷级")); !slices.Equal(got, []string{"587"}) {
		t.Fatalf("zh = %v", got)
	}
	// Without a Chinese name, English stands in.
	if got := keys(types, zh.Exact("tritanium")); !slices.Equal(got, []string{"34"}) {
		t.Fatalf("zh fallback = %v", got)
	}
	units, _ := p.Table("dogmaUnits")
	if un, err := ix.Names(units, "en"); err != nil || len(un.Exact("length")) != 1 {
		t.Fatalf("plain string names: %v", err)
	}
	langs, _ := p.Table("blueprints")
	if _, err := ix.Names(langs, "en"); err != ErrNoNames {
		t.Fatalf("blueprints names: %v", err)
	}
	if _, err := ix.Names(types, "it"); err == nil {
		t.Fatal("lang it accepted")
	}
}

func TestWarmAndLimit(t *testing.T) {
	p := packtest.Pack(t)
	ix, _ := Build(p)
	if err := ix.Warm(DefaultWarm); err != nil {
		t.Fatal(err)
	}
	if ix.Built() == 0 {
		t.Fatal("nothing built")
	}
	types, _ := p.Table("types")
	ix2, _ := Build(p)
	ix2.Limit = 2
	for _, f := range []string{"groupID", "published"} {
		if _, err := ix2.Field(types, f); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ix2.Field(types, "typeID"); err != ErrTooMany {
		t.Fatalf("err = %v, want ErrTooMany", err)
	}
	if _, err := ix2.Field(types, "groupID"); err != nil {
		t.Fatalf("an existing index past the limit: %v", err)
	}
}

func TestStats(t *testing.T) {
	p := packtest.Pack(t)
	ix, _ := Build(p)
	types, _ := p.Table("types")
	for range 3 {
		if _, err := ix.Field(types, "groupID"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ix.Names(types, "en"); err != nil {
		t.Fatal(err)
	}
	got := map[string]Stat{}
	for _, st := range ix.Stats() {
		got[st.Kind+" "+st.Table+" "+st.Param] = st
	}
	if st := got["field types groupID"]; st.Uses != 3 || st.Size != 3 || st.Took <= 0 {
		t.Errorf("groupID: %+v", st)
	}
	if st := got["names types en"]; st.Uses != 1 || st.Size != 6 {
		t.Errorf("names: %+v", st)
	}
	// categoryID is built from groups.categoryID and types.groupID.
	if _, err := ix.Field(types, "categoryID"); err != nil {
		t.Fatal(err)
	}
	for _, st := range ix.Stats() {
		if st.Table == "groups" && st.Uses != 0 {
			t.Errorf("groups.categoryID counted as used: %+v", st)
		}
	}
	if n := len(ix.Stats()); n != 4 {
		t.Errorf("%d indexes, want 4", n)
	}
	ix2, _ := Build(p)
	ix2.Warm(DefaultWarm)
	for _, st := range ix2.Stats() {
		if st.Uses != 0 {
			t.Errorf("warm-up counted as a use: %+v", st)
		}
	}
}

func TestPaths(t *testing.T) {
	p := packtest.Pack(t)
	ix, _ := Build(p)
	bps, _ := p.Table("blueprints")
	paths, err := ix.Paths(bps)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"blueprintTypeID", "maxProductionLimit", "activities.manufacturing.products.typeID",
		"activities.manufacturing.materials.quantity", "activities.reaction.products.typeID", "activities.manufacturing.time"} {
		if _, ok := paths[want]; !ok {
			t.Errorf("missing path %s", want)
		}
	}
	for _, not := range []string{"activities", "activities.manufacturing", "activities.manufacturing.products"} {
		if _, ok := paths[not]; ok {
			t.Errorf("path %s is not a scalar", not)
		}
	}
}
