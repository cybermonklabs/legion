package indexupkeep

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/namedtables"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestAZeroUpkeepIsRefusedByName: an Upkeep that New did not build owns no maintenance connection,
// so its passes answer ErrNotBuilt at once, naming New, and open no connection, since it holds no
// store to open one from; a nil one too. New refuses a nil Store, a build memory above
// 44 GiB while builds have workers, one that is no PostgreSQL size, and a table match the setting
// itself refuses, each by name, and builds one from a store and a configuration it takes: 45 GB of
// build memory with no build workers among them, since a build with no workers takes no
// shared-memory segment. A zero disk factor is the default, 2.0.
func TestAZeroUpkeepIsRefusedByName(t *testing.T) {
	t.Parallel()
	for name, upkeep := range map[string]*Upkeep{"zero": {}, "nil": nil} {
		if err := upkeep.built(); !errors.Is(err, ErrNotBuilt) || !strings.Contains(err.Error(), "indexupkeep.New") {
			t.Errorf("a %s Upkeep answers %v, want ErrNotBuilt naming indexupkeep.New", name, err)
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
		{"a build memory above 44 GiB with 2 workers", Config{BuildWorkers: 2, BuildMemory: "45GB"}, "44 GiB"},
		{"build memory bytes above 44 GiB with 4 workers", Config{BuildWorkers: 4, BuildMemoryBytes: 44<<30 + 1}, "44 GiB"},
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
	upkeep, err := New(Options{Store: db, Config: Config{Tables: tables, BuildWorkers: 2, BuildMemory: "44GB"}})
	if err != nil || upkeep == nil {
		t.Fatalf("New with a store and a configuration it takes = %v, %v, want an Upkeep", upkeep, err)
	}
	if upkeep.config.DiskFactor != DefaultDiskFactor || DefaultDiskFactor != 2.0 {
		t.Errorf("New with no disk factor set it to %v, want the default %v, 2.0", upkeep.config.DiskFactor, DefaultDiskFactor)
	}
	if serial, err := New(Options{Store: db, Config: Config{BuildMemory: "45GB"}}); err != nil || serial == nil {
		t.Errorf("New with 45GB of build memory and no build workers = %v, %v, want an Upkeep", serial, err)
	}
}
