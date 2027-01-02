package store

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestEachMigrationOfAutovacuumSettingsKeepsTheTablesOtherParameters: on a store migrated to the version before such a
// migration, pg_class.reloptions of its table holds the earlier parameters alone, so autovacuum judges the table by its
// defaults. Once Migrate has applied every migration, it holds these and the migration's settings, and no other.
func TestEachMigrationOfAutovacuumSettingsKeepsTheTablesOtherParameters(t *testing.T) {
	t.Parallel()
	migrations := shippedMigrations(t)
	for _, test := range []struct {
		table         string
		file          string
		before, after []string
	}{
		{"search_text_versions", "20270101164000_search_text_versions_autovacuum.up.sql", []string{"fillfactor=85"},
			[]string{"autovacuum_vacuum_insert_scale_factor=0.02", "autovacuum_vacuum_insert_threshold=30000", "autovacuum_vacuum_scale_factor=0.02", "fillfactor=85"}},
		{"search_items", "20270101235000_search_items_autovacuum.up.sql", []string{},
			[]string{"autovacuum_vacuum_insert_threshold=-1", "autovacuum_vacuum_scale_factor=0.02", "vacuum_index_cleanup=on"}},
	} {
		at := slices.IndexFunc(migrations, func(migration pgmigrate.Migration) bool { return migration.Name == test.file })
		if at < 0 {
			t.Fatalf("there is no migration %s", test.file)
		}
		t.Run(test.table, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openMigratedTestStore(t, migrations[at].Version-1)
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
