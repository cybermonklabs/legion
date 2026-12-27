package contractsource

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestManifestFileHoldsEachTextOnce(t *testing.T) {
	text := func(column string) Composition { return Composition{{{{Text: "select " + column + " from entries"}}}} }
	shared := text("id")
	manifest := Manifest{Packages: []string{"p"}, Sites: []Site{
		{Location: Location{File: "a.go"}, Composed: []Composed{{"a.go:1", shared}, {"a.go:2", text("label")}}},
		{Location: Location{File: "b.go"}, Statements: []string{"select 1"}},
		{Location: Location{File: "c.go"}, Composed: []Composed{{"a.go:1", shared}, {"a.go:1", text("id")}, {"c.go:3", shared}}},
	}}
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), "select id from entries"); count != 2 {
		t.Errorf("the file holds one text of two places %d times; want 2: %s", count, data)
	}
	var read Manifest
	if err := json.Unmarshal(data, &read); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read, manifest) {
		t.Errorf("read %+v; want %+v", read, manifest)
	}
	if &read.Sites[0].Composed[0].Text[0] != &read.Sites[2].Composed[1].Text[0] {
		t.Error("two sites that run one text hold two copies of it")
	}
	if err := json.Unmarshal([]byte(strings.Replace(string(data), `"composed":[0,1]`, `"composed":[0,9]`, 1)), &read); err == nil {
		t.Error("a site that names a missing text was read")
	}
}
