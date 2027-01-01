package store

import (
	"slices"
	"testing"
)

func TestSearchItemsIsVacuumedOnceTwoOfAHundredRowsAreDead(t *testing.T) {
	t.Parallel()
	const version, down = 20270101041500, "20270101041500_search_items_autovacuum.down.sql"
	ctx := t.Context()
	database := openMigratedTestStore(t, version-1)
	options := func() (set []string) {
		t.Helper()
		if err := database.Pool.QueryRow(ctx, `select coalesce(reloptions, '{}') from pg_class where oid = 'public.search_items'::regclass`).Scan(&set); err != nil {
			t.Fatalf("read the settings of search_items: %v", err)
		}
		return set
	}
	before := options()
	want := append(slices.Clone(before), "autovacuum_vacuum_scale_factor=0.02")
	for _, when := range []string{"migrated", "migrated again after the rollback"} {
		if err := database.Migrate(ctx); err != nil {
			t.Fatalf("migrate: %v", err)
		}
		if got := options(); !slices.Equal(got, want) {
			t.Fatalf("search_items has the settings %v once %s, want %v", got, when, want)
		}
		if err := runDownFile(ctx, connectForTest(t, ctx, database), down, readMigrationText(t, down)); err != nil {
			t.Fatalf("run %s: %v", down, err)
		}
		if got := options(); !slices.Equal(got, before) {
			t.Fatalf("search_items has the settings %v after the rollback, want %v as before the migration", got, before)
		}
	}
}
