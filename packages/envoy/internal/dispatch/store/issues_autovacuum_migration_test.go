package store

import (
	"context"
	"slices"
	"testing"
)

// issuesAutovacuumVersion is the migration that gives issues its own autovacuum settings, so that
// autovacuum runs on it under the append's heap-only updates and keeps its pages all-visible for
// the index-only scans of the list-order indexes (the migration's header says why).
const issuesAutovacuumVersion = 20261204155007

// issuesMigratedStorageParameters are the storage parameters of issues once every migration has
// applied, as pg_class.reloptions holds them, sorted: the two autovacuum settings this migration
// sets, beside the fillfactor of 20261205093459_issues_fillfactor.
var issuesMigratedStorageParameters = []string{"autovacuum_vacuum_scale_factor=0", "autovacuum_vacuum_threshold=100", "fillfactor=80"}

// issuesStorageParameters reads the storage parameters of issues from pg_class.reloptions, sorted,
// and none where the table has none.
func issuesStorageParameters(t *testing.T, ctx context.Context, store *Store) []string {
	t.Helper()
	var options []string
	if err := store.Pool.QueryRow(ctx, `
		select coalesce(array(select option from unnest(c.reloptions) option order by option), '{}')
		from pg_class c
		where c.oid = 'public.issues'::regclass
	`).Scan(&options); err != nil {
		t.Fatalf("read the storage parameters of issues: %v", err)
	}
	return options
}

// TestIssuesCarriesItsAutovacuumSettingsOnceMigrated: on a store migrated to the version before the
// migration, issues carries no storage parameter, so autovacuum judges it by the default trigger
// alone, a state the comparison below refuses; once Migrate has applied every migration,
// pg_class.reloptions of issues holds exactly autovacuum_vacuum_scale_factor=0,
// autovacuum_vacuum_threshold=100 and the later fillfactor, and no other parameter.
func TestIssuesCarriesItsAutovacuumSettingsOnceMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesAutovacuumVersion-1)

	if before := issuesStorageParameters(t, ctx, store); len(before) != 0 {
		t.Fatalf("issues carries %v before the migration, want none: the schema the migration meets has the defaults", before)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if after := issuesStorageParameters(t, ctx, store); !slices.Equal(after, issuesMigratedStorageParameters) {
		t.Fatalf("issues carries %v once migrated, want exactly %v", after, issuesMigratedStorageParameters)
	}
}
