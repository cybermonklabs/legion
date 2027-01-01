package store

import (
	"context"
	"slices"
	"testing"
)

// TestEachMigrationOfAutovacuumSettingsKeepsTheTablesOtherParameters: on a store migrated to the version before such a
// migration, pg_class.reloptions of its table holds the earlier parameters alone, so autovacuum judges the table by its
// defaults. Once Migrate has applied every migration, it holds these and the migration's settings, and no other.
func TestEachMigrationOfAutovacuumSettingsKeepsTheTablesOtherParameters(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		table         string
		version       int
		before, after []string
	}{
		// The newest baseline already holds the settings of issues, so they stand before and after.
		{"issues", 20270101164000, []string{"autovacuum_vacuum_scale_factor=0", "autovacuum_vacuum_threshold=100", "fillfactor=80"},
			[]string{"autovacuum_vacuum_scale_factor=0", "autovacuum_vacuum_threshold=100", "fillfactor=80"}},
		{"search_text_versions", 20270101164000, []string{"fillfactor=85"},
			[]string{"autovacuum_vacuum_insert_scale_factor=0.02", "autovacuum_vacuum_insert_threshold=30000", "autovacuum_vacuum_scale_factor=0.02", "fillfactor=85"}},
	} {
		t.Run(test.table, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, test.version-1)
			parameters := func() []string {
				t.Helper()
				var options []string
				if err := store.Pool.QueryRow(ctx, `
					select coalesce(array(select option from unnest(c.reloptions) option order by option), '{}')
					from pg_class c
					where c.oid = ('public.' || $1::text)::regclass
				`, test.table).Scan(&options); err != nil {
					t.Fatalf("read the storage parameters: %v", err)
				}
				return options
			}
			if before := parameters(); !slices.Equal(before, test.before) {
				t.Fatalf("the table carries %v before the migration, want exactly %v", before, test.before)
			}
			if err := store.Migrate(ctx); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if after := parameters(); !slices.Equal(after, test.after) {
				t.Fatalf("the table carries %v once migrated, want exactly %v", after, test.after)
			}
		})
	}
}
