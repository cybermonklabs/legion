package storesites

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/storeaudit"
	register "github.com/sjawhar/envoy/internal/storesites"
)

func TestSemanticIndexKeepsIndependentObjectCalls(t *testing.T) {
	root := "github.com/sjawhar/envoy/cmd/objectrepeated"
	legacy := "(github.com/nats-io/nats.go.ObjectStore).GetBytes"
	modern := "(github.com/nats-io/nats.go/jetstream.ObjectStore).GetBytes"
	list := register.List{Sites: []register.Site{
		site(root, "known", "(github.com/nats-io/nats.go.ObjectStoreManager).ObjectStore", "OBJ_source", 0, register.VerbInfo),
		site(root, "aliases", streamInfo, "S", 0, register.VerbInfo),
	}}
	for _, row := range []struct{ function, call string }{{"legacy", legacy}, {"modern", modern}, {"ambiguous", "(github.com/nats-io/nats.go.ObjectStore).GetFile"}} {
		for _, ordinal := range []int{0, 2} {
			list.Sites = append(list.Sites,
				site(root, row.function, row.call, "OBJ_A", ordinal, register.VerbMsgGet),
				site(root, row.function, row.call, "OBJ_B", ordinal+1, register.VerbInfo, register.VerbMsgGet))
		}
	}
	for _, ordinal := range []int{0, 1} {
		list.Sites = append(list.Sites,
			site(root, "known", legacy, "OBJ_source", ordinal, register.VerbMsgGet),
			site(root, "known", legacy, "OBJ_target", ordinal, register.VerbInfo, register.VerbMsgGet))
	}
	results := analysistest.Run(t, filepath.Join(analysistest.TestData(), "unlisted"), IndexAnalyzer(list, []string{root}), root)
	if len(results) != 1 || results[0].Result == nil {
		t.Fatalf("index analysis results: %v", results)
	}
	index := results[0].Result.(*register.Index)
	source := filepath.Join(analysistest.TestData(), "unlisted", "src", filepath.FromSlash(root))
	index.Selection = register.AuditSelection()
	if err := index.Bind(source, list, []string{"main.go"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "index.json")
	if err := register.WriteIndex(path, index); err != nil {
		t.Fatal(err)
	}
	consumer, err := storeaudit.LoadAttributor(path, source, list, register.AuditSelection())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("absent index", func(t *testing.T) {
		if _, err := storeaudit.LoadAttributor("", source, list, register.AuditSelection()); err == nil {
			t.Fatal("attribution accepted an absent index")
		}
	})
	t.Run("mismatched source", func(t *testing.T) {
		other := t.TempDir()
		if err := os.WriteFile(filepath.Join(other, "main.go"), []byte("package changed\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := storeaudit.LoadAttributor(path, other, list, register.AuditSelection()); err == nil {
			t.Fatal("attribution accepted a mismatched source index")
		}
	})
	for _, row := range []struct {
		function, call string
		lines          []int
		stores         []string
		ordinals       []int
	}{
		{"legacy", legacy, []int{14, 15}, []string{"OBJ_A", "OBJ_B"}, []int{0, 1, 2, 3}},
		{"modern", modern, []int{20, 21}, []string{"OBJ_A", "OBJ_B"}, []int{0, 1, 2, 3}},
		{"known", legacy, []int{26, 27}, []string{"OBJ_source", "OBJ_target"}, []int{0, 0, 1, 1}},
	} {
		t.Run(row.function, func(t *testing.T) {
			var records []storeaudit.Record
			for _, line := range row.lines {
				for i, store := range row.stores {
					nativePackage, recursive := "github.com/nats-io/nats%2ego", "Get"
					if row.function == "modern" {
						nativePackage, recursive = "github.com/nats-io/nats.go/jetstream", "get"
					}
					frames := []storeaudit.Frame{{Function: nativePackage + ".(*obs)." + recursive, File: "object.go", Line: 1}}
					if i == 1 {
						frames = append(frames, frames[0])
					}
					frames = append(frames,
						storeaudit.Frame{Function: nativePackage + ".(*obs).GetBytes", File: "object.go", Line: 2},
						storeaudit.Frame{Function: root + "." + row.function, File: "main.go", Line: line},
					)
					records = append(records, storeaudit.Record{Store: store, Verb: register.VerbMsgGet, Frames: frames})
				}
			}
			for _, test := range []struct {
				name    string
				records []storeaudit.Record
				want    []int
			}{
				{"complete", records, []int{0, 1, 2, 3}},
				{"second call withheld", records[:2], []int{0, 1}},
				{"second link withheld", records[:3], []int{0, 1, 2}},
				{"first link withheld", []storeaudit.Record{records[0], records[2], records[3]}, []int{0, 2, 3}},
			} {
				t.Run(test.name, func(t *testing.T) {
					reached, unlisted, err := consumer.Attribute(root, test.records)
					if err != nil || len(unlisted) != 0 || len(reached) != len(test.want) {
						t.Fatalf("reached %v, unlisted %v, error %v", reached, unlisted, err)
					}
					for i := range 4 {
						key := register.SiteKey{Package: root, Function: row.function, Call: row.call, Store: row.stores[i%2], Ordinal: row.ordinals[i]}
						if reached[key] != slices.Contains(test.want, i) {
							t.Errorf("reached[%s] = %v", key, reached[key])
						}
					}
				})
			}
		})
	}
	for _, line := range []int{32, 33} {
		reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{{Store: "S", Verb: register.VerbInfo, Frames: []storeaudit.Frame{
			{Function: "github.com/nats-io/nats%2ego.(*js).StreamInfo", File: "jsm.go", Line: 1},
			{Function: root + ".aliases", File: "main.go", Line: line},
		}}})
		key := register.SiteKey{Package: root, Function: "aliases", Call: streamInfo, Store: "S"}
		if err != nil || len(unlisted) != 0 || !reached[key] || len(reached) != 1 {
			t.Fatalf("alias line %d reached %v, unlisted %v, error %v", line, reached, unlisted, err)
		}
	}
	for _, frames := range [][]storeaudit.Frame{
		{
			{Function: "github.com/nats-io/nats%2ego.(*obs).Get", File: "object.go", Line: 1},
			{Function: "github.com/nats-io/nats%2ego.(*obs).GetFile", File: "object.go", Line: 2},
			{Function: root + ".ambiguous", File: "main.go", Line: 38},
		},
		{
			{Function: "github.com/nats-io/nats%2ego.(*obs).Get", File: "object.go", Line: 1},
			{Function: root + ".ambiguous", File: "main.go", Line: 38},
		},
	} {
		reached, _, err := consumer.Attribute(root, []storeaudit.Record{{Store: "OBJ_A", Verb: register.VerbMsgGet, Frames: frames}})
		if err == nil || len(reached) != 0 {
			t.Fatalf("ambiguous line with %v reached %v, error %v", frames, reached, err)
		}
	}
	reached, unlisted, err := consumer.Attribute(root, []storeaudit.Record{{Store: "OBJ_A", Verb: register.VerbMsgGet, Frames: []storeaudit.Frame{
		{Function: "github.com/nats-io/nats%2ego.(*obs).Get", File: "object.go", Line: 1},
		{Function: "github.com/nats-io/nats%2ego.(*obs).GetBytes", File: "object.go", Line: 2},
		{Function: root + ".legacy", File: "tag_only.go", Line: 14},
	}}})
	if err != nil || len(reached) != 0 || len(unlisted) != 1 {
		t.Fatalf("tag-only frame reached %v, unlisted %v, error %v", reached, unlisted, err)
	}
}
