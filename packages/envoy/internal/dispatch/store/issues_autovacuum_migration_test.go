package store

import (
	"context"
	"slices"
	"testing"
)

const issuesAutovacuumVersion = 20261221144802

var issuesMigratedStorageParameters = []string{"autovacuum_vacuum_scale_factor=0", "autovacuum_vacuum_threshold=100", "fillfactor=80"}

var issuesStorageParametersBefore = []string{"fillfactor=80"}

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
// migration, issues carries the earlier fillfactor and no autovacuum setting, so autovacuum judges
// it by the default trigger alone, a state the comparison below refuses; once Migrate has applied
// every migration, pg_class.reloptions of issues holds exactly autovacuum_vacuum_scale_factor=0,
// autovacuum_vacuum_threshold=100 and that fillfactor, and no other parameter.
func TestIssuesCarriesItsAutovacuumSettingsOnceMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesAutovacuumVersion-1)

	if before := issuesStorageParameters(t, ctx, store); !slices.Equal(before, issuesStorageParametersBefore) {
		t.Fatalf("issues carries %v before the migration, want exactly %v: the schema the migration meets has the default autovacuum settings", before, issuesStorageParametersBefore)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if _, err := store.Pool.Exec(ctx, `alter table issues reset (autovacuum_vacuum_scale_factor, autovacuum_vacuum_threshold)`); err != nil {
		t.Fatalf("reset the migrated issues autovacuum settings: %v", err)
	}
	if after := issuesStorageParameters(t, ctx, store); !slices.Equal(after, issuesMigratedStorageParameters) {
		t.Fatalf("issues carries %v once migrated, want exactly %v", after, issuesMigratedStorageParameters)
	}
}
