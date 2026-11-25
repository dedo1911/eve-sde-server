// Package packtest builds small packs for tests, shaped like the real SDE.
package packtest

import (
	"bytes"
	"testing"

	"github.com/dedo1911/eve-sde-server/internal/pack"
)

type memFile struct{ bytes.Buffer }

func (m *memFile) WriteAt(p []byte, off int64) (int, error) {
	copy(m.Bytes()[off:], p)
	return len(p), nil
}

// Release is the release of the test pack.
var Release = pack.Release{Release: "20261124T110633Z", BuildNumber: 3739102, ReleaseDate: "2026-11-24T11:06:33Z"}

func ints(recs map[int64]string) []pack.Record {
	out := make([]pack.Record, 0, len(recs))
	for k, v := range recs {
		out = append(out, pack.Record{Int: k, Data: []byte(v)})
	}
	return out
}

// Pack returns a pack with a few types, groups, categories, blueprints,
// a corner of the map and a string-keyed table.
func Pack(t testing.TB) *pack.Pack {
	t.Helper()
	var f memFile
	w := pack.NewWriter(&f, Release)
	tables := []pack.TableInput{
		{Name: "blueprints", Key: "blueprintTypeID", Kind: pack.KeyInt, Version: "b", Records: ints(map[int64]string{
			691: `{"blueprintTypeID":691,"activities":{"manufacturing":{"materials":[{"quantity":32000,"typeID":34}],"products":[{"quantity":1,"typeID":587}],"time":6000}},"maxProductionLimit":30}`,
			999: `{"blueprintTypeID":999,"activities":{"reaction":{"products":[{"quantity":2,"typeID":35},{"quantity":1,"typeID":34}]}}}`,
		})},
		{Name: "categories", Key: "categoryID", Kind: pack.KeyInt, Version: "c", Records: ints(map[int64]string{
			4:  `{"categoryID":4,"name":{"de":"Material","en":"Material"},"published":true}`,
			6:  `{"categoryID":6,"name":{"de":"Schiff","en":"Ship","fr":"Vaisseau"},"published":true}`,
			16: `{"categoryID":16,"name":{"en":"Skill"},"published":true}`,
		})},
		{Name: "dogmaUnits", Key: "unitID", Kind: pack.KeyInt, Records: ints(map[int64]string{
			1: `{"unitID":1,"name":"Length","displayName":{"en":"m"}}`,
		})},
		{Name: "groups", Key: "groupID", Kind: pack.KeyInt, Version: "g", Records: ints(map[int64]string{
			18:  `{"groupID":18,"categoryID":4,"name":{"en":"Mineral"},"published":true}`,
			25:  `{"groupID":25,"categoryID":6,"name":{"en":"Frigate"},"published":true}`,
			255: `{"groupID":255,"categoryID":16,"name":{"en":"Gunnery"},"published":true}`,
		})},
		// One light year is 9460730472580800 m: Perimeter is 1 LY from
		// Jita, Amarr 10 LY, and a wormhole 2 LY away has no gates.
		{Name: "mapMoons", Key: "moonID", Kind: pack.KeyInt, Records: ints(map[int64]string{
			40009078: `{"moonID":40009078,"orbitID":40009077,"orbitIndex":1,"position":{"x":100400000000,"y":0,"z":0},"solarSystemID":30000142,"typeID":14}`,
		})},
		{Name: "mapPlanets", Key: "planetID", Kind: pack.KeyInt, Records: ints(map[int64]string{
			40009077: `{"planetID":40009077,"celestialIndex":1,"position":{"x":100000000000,"y":0,"z":0},"solarSystemID":30000142,"typeID":11}`,
		})},
		{Name: "mapSolarSystems", Key: "solarSystemID", Kind: pack.KeyInt, Records: ints(map[int64]string{
			30000142: `{"solarSystemID":30000142,"name":{"en":"Jita","zh":"吉他"},"position":{"x":0,"y":0,"z":0},"regionID":10000002,"constellationID":20000020,"securityStatus":0.945913,"stargateIDs":[50001248]}`,
			30000144: `{"solarSystemID":30000144,"name":{"en":"Perimeter"},"position":{"x":9460730472580800,"y":0,"z":0},"regionID":10000002,"securityStatus":0.95,"stargateIDs":[50001250,50001251]}`,
			30002187: `{"solarSystemID":30002187,"name":{"en":"Amarr"},"position":{"x":9.4607304725808e+16,"y":0,"z":0},"regionID":10000043,"securityStatus":1.0,"stargateIDs":[50001252]}`,
			31000005: `{"solarSystemID":31000005,"name":{"en":"J123456"},"position":{"x":0,"y":18921460945161600,"z":0},"regionID":11000001,"securityStatus":-1.0}`,
		})},
		{Name: "mapStargates", Key: "stargateID", Kind: pack.KeyInt, Records: ints(map[int64]string{
			50001248: `{"stargateID":50001248,"destination":{"solarSystemID":30000144,"stargateID":50001250},"position":{"x":-500000000000,"y":0,"z":0},"solarSystemID":30000142,"typeID":29624}`,
			50001250: `{"stargateID":50001250,"destination":{"solarSystemID":30000142,"stargateID":50001248},"position":{"x":1,"y":2,"z":3},"solarSystemID":30000144,"typeID":29624}`,
			50001251: `{"stargateID":50001251,"destination":{"solarSystemID":30002187,"stargateID":50001252},"position":{"x":4,"y":5,"z":6},"solarSystemID":30000144,"typeID":29624}`,
			50001252: `{"stargateID":50001252,"destination":{"solarSystemID":30000144,"stargateID":50001251},"position":{"x":7,"y":8,"z":9},"solarSystemID":30002187,"typeID":29624}`,
		})},
		{Name: "mapStars", Key: "starID", Kind: pack.KeyInt, Records: ints(map[int64]string{
			40009076: `{"starID":40009076,"radius":1000000000,"solarSystemID":30000142,"typeID":3802}`,
		})},
		{Name: "translationLanguages", Key: "language", Kind: pack.KeyString, Records: []pack.Record{
			{Str: "en", Data: []byte(`{"language":"en","name":"English"}`)},
			{Str: "de", Data: []byte(`{"language":"de","name":"German"}`)},
		}},
		{Name: "types", Key: "typeID", Kind: pack.KeyInt, Version: "t", Records: ints(map[int64]string{
			34:    `{"typeID":34,"groupID":18,"name":{"de":"Tritanium","en":"Tritanium"},"portionSize":1,"published":true,"volume":0.01}`,
			35:    `{"typeID":35,"groupID":18,"name":{"en":"Pyerite"},"portionSize":1,"published":true}`,
			587:   `{"typeID":587,"groupID":25,"marketGroupID":64,"name":{"de":"Rifter","en":"Rifter","zh":"裂谷级"},"published":true,"mass":1067000}`,
			591:   `{"typeID":591,"groupID":25,"name":{"en":"Tormentor"},"published":true}`,
			3300:  `{"typeID":3300,"groupID":255,"name":{"en":"Gunnery"},"published":true}`,
			29000: `{"typeID":29000,"groupID":25,"name":{"en":"Rifter"},"published":false}`,
			100:   `{"typeID":100,"groupID":25,"name":{"en":"Rifter"},"published":false}`,
			44992: `{"typeID":44992,"groupID":25,"name":{"en":"Bifter Rifter Edition"},"published":true}`,
		})},
	}
	for _, tb := range tables {
		if err := w.Add(tb); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := pack.OpenBytes(f.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return p
}
