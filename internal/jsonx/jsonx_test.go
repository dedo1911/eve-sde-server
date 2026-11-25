package jsonx

import (
	"slices"
	"testing"
)

func TestRewrite(t *testing.T) {
	rec := `{"typeID":587,"name":{"de":"Rifter","en":"Rifter","zh":"裂谷级"},"radius":5000000000000,` +
		`"mass":1.067e6,"traits":{"roleBonuses":[{"bonusText":{"en":"bonus","fr":"bonus fr"},"importance":1}]},` +
		`"tags":["a",{"ja":"x"}],"onlyDe":{"de":"nur"},"notLocalized":{"en":"x","other":1},"numbers":{"en":1}}`
	cases := []struct {
		name string
		o    Options
		want string
	}{
		{"identity", Options{}, rec},
		{"lang zh", Options{Lang: "zh"},
			`{"typeID":587,"name":"裂谷级","radius":5000000000000,"mass":1.067e6,"traits":{"roleBonuses":[{"bonusText":"bonus","importance":1}]},` +
				`"tags":["a","x"],"onlyDe":"nur","notLocalized":{"en":"x","other":1},"numbers":{"en":1}}`},
		{"lang fr", Options{Lang: "fr"},
			`{"typeID":587,"name":"Rifter","radius":5000000000000,"mass":1.067e6,"traits":{"roleBonuses":[{"bonusText":"bonus fr","importance":1}]},` +
				`"tags":["a","x"],"onlyDe":"nur","notLocalized":{"en":"x","other":1},"numbers":{"en":1}}`},
		{"fields", Options{Fields: []string{"radius", "typeID", "missing"}}, `{"typeID":587,"radius":5000000000000}`},
		{"fields and lang", Options{Lang: "en", Fields: []string{"name", "traits"}},
			`{"name":"Rifter","traits":{"roleBonuses":[{"bonusText":"bonus","importance":1}]}}`},
		{"no field matches", Options{Fields: []string{"nope"}}, `{}`},
	}
	for _, c := range cases {
		got, err := Rewrite(nil, []byte(rec), c.o)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if string(got) != c.want {
			t.Errorf("%s:\n got %s\nwant %s", c.name, got, c.want)
		}
	}
	if _, err := Rewrite(nil, []byte(`[1]`), Options{Fields: []string{"a"}}); err == nil {
		t.Error("array accepted as a record")
	}
	got, _ := Rewrite([]byte("x"), []byte(`{"a":1}`), Options{Lang: "en"})
	if string(got) != `x{"a":1}` {
		t.Errorf("append: %s", got)
	}
}

func TestParseFields(t *testing.T) {
	f, err := ParseFields(" name, ,groupID,")
	if err != nil || !slices.Equal(f, []string{"name", "groupID"}) {
		t.Fatalf("%v %v", f, err)
	}
	if _, err := ParseFields(" , "); err == nil {
		t.Fatal("empty list accepted")
	}
}
