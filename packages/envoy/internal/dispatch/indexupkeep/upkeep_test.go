package indexupkeep

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAZeroUpkeepIsRefusedByName: an Upkeep that New did not build owns no maintenance connection,
// so its CleanupVacuum answers ErrNotBuilt at once, naming New, and opens no connection, since it
// holds no store to open one from; a nil one too. New refuses a nil Store, a build memory above
// 44 GiB, one that is no PostgreSQL size, and a table match the setting itself refuses, each by
// name, and builds one from a store and a configuration it takes.
func TestAZeroUpkeepIsRefusedByName(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	for name, upkeep := range map[string]*Upkeep{"zero": {}, "nil": nil} {
		result, err := upkeep.CleanupVacuum(ctx, "public.t")
		if !errors.Is(err, ErrNotBuilt) || !strings.Contains(err.Error(), "indexupkeep.New") {
			t.Errorf("a %s Upkeep's CleanupVacuum = %+v, %v, want ErrNotBuilt naming indexupkeep.New", name, result, err)
		}
	}
	if _, err := New(Options{}); err == nil || !strings.Contains(err.Error(), "Store") {
		t.Errorf("New with no Store = %v, want a refusal naming the Store", err)
	}
	db := storetest.Open(t)
	for _, row := range []struct {
		name   string
		config Config
		names  string
	}{
		{"a build memory above 44 GiB", Config{BuildMemory: "45GB"}, "44 GiB"},
		{"build memory bytes above 44 GiB", Config{BuildMemoryBytes: 44<<30 + 1}, "44 GiB"},
		{"a build memory that is no size", Config{BuildMemory: "lots"}, `"lots"`},
		{"a table match with no schema", Config{Tables: []namedtables.Match{{Name: "embeddings"}}}, "embeddings"},
		{"a prefix match with no prefix", Config{Tables: []namedtables.Match{{Schema: "public", Prefix: true}}}, "public"},
	} {
		if _, err := New(Options{Store: db, Config: row.config}); err == nil || !strings.Contains(err.Error(), row.names) {
			t.Errorf("New with %s = %v, want a refusal naming %s", row.name, err, row.names)
		}
	}
	tables, err := namedtables.Parse("public.meaning_vectors_p_*")
	if err != nil {
		t.Fatal(err)
	}
	upkeep, err := New(Options{Store: db, Config: Config{Tables: tables, BuildMemory: "44GB"}})
	if err != nil || upkeep == nil {
		t.Fatalf("New with a store and a configuration it takes = %v, %v, want an Upkeep", upkeep, err)
	}
}
