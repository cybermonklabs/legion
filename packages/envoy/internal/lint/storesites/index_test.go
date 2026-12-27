package storesites

import (
	"path/filepath"
	"slices"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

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
	matched := map[register.SiteKey]int{}
	for _, indexed := range index.Sites {
		if indexed.Package != root || indexed.Origin.Path != "cmd/objectrepeated/main.go" || indexed.Origin.Line < 1 || indexed.Origin.Column < 1 {
			t.Fatalf("original site source = %+v", indexed)
		}
		for _, key := range indexed.Keys {
			matched[key]++
			listed := slices.IndexFunc(list.Sites, func(entry register.Site) bool { return entry.SiteKey == key })
			if listed < 0 || !slices.Equal(indexed.Verbs, list.Sites[listed].Verbs) {
				t.Errorf("index allocated %s with verbs %v outside its independent register row", key, indexed.Verbs)
			}
		}
	}
	if len(matched) != len(list.Sites) {
		t.Fatalf("index allocated %d keys, want %d independent keys: %v", len(matched), len(list.Sites), matched)
	}
	for _, entry := range list.Sites {
		if matched[entry.SiteKey] != 1 {
			t.Errorf("register key %s has %d owners, want one", entry.SiteKey, matched[entry.SiteKey])
		}
	}
}
