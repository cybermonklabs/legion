package storetest

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A template made from a base (OpenFromBase) holds the base's rows and its own, and the base is
// OpenFrom's template of its key, made once: its migrate runs once whether OpenFrom or
// OpenFromBase asks first, and a clone of the base holds none of the derived template's rows.
// The rows are a table of each template's own, written as a migrate writes a template.
func TestATemplateMadeFromABaseHoldsTheBasesRowsAndItsOwn(t *testing.T) {
	t.Parallel()
	ready(t)
	// Keys of this run's own, so a later run of the row in the binary (-count) makes both again.
	baseKey, key := randomName(t, "base_template_test_"), randomName(t, "derived_template_test_")
	var baseMigrates, derivedFills atomic.Int64
	baseMigrate := func(databaseURL string) error {
		baseMigrates.Add(1)
		if err := migrateWithThisTree(databaseURL); err != nil {
			return err
		}
		return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
			_, err := database.Pool.Exec(ctx, `create table base_rows (n integer); insert into base_rows values (1), (2)`)
			return err
		})
	}
	fill := func(databaseURL string) error {
		derivedFills.Add(1)
		return throughStore(databaseURL, func(ctx context.Context, database *store.Store) error {
			_, err := database.Pool.Exec(ctx, `create table derived_rows (n integer); insert into derived_rows values (3)`)
			return err
		})
	}
	count := func(t *testing.T, database *store.Store, table string) int {
		t.Helper()
		var exists bool
		if err := database.Pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatalf("read whether %s exists: %v", table, err)
		}
		if !exists {
			return -1
		}
		var n int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from `+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}

	derived := OpenFromBase(t, key, baseKey, baseMigrate, fill)
	if got := count(t, derived, "base_rows"); got != 2 {
		t.Errorf("the derived template's clone holds %d base rows (-1: no table), want the base's 2", got)
	}
	if got := count(t, derived, "derived_rows"); got != 1 {
		t.Errorf("the derived template's clone holds %d rows of its own (-1: no table), want 1", got)
	}
	if got := count(t, derived, "issues"); got < 0 {
		t.Error("the derived template's clone holds no issues table: it does not carry the base's migrations")
	}

	base := OpenFrom(t, baseKey, func(string) error {
		t.Error("OpenFrom made the base's template again, after OpenFromBase made it")
		return nil
	})
	if got := count(t, base, "base_rows"); got != 2 {
		t.Errorf("the base's clone holds %d base rows (-1: no table), want 2", got)
	}
	if got := count(t, base, "derived_rows"); got != -1 {
		t.Errorf("the base's clone holds the derived template's table (%d rows): the derived template wrote into the base", got)
	}
	OpenFromBase(t, key, baseKey, baseMigrate, fill)
	if baseMigrates.Load() != 1 || derivedFills.Load() != 1 {
		t.Errorf("the base's migrate ran %d times and the derived template's fill %d times, want each once", baseMigrates.Load(), derivedFills.Load())
	}
}
