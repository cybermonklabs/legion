package store

import (
	"context"
	"slices"
	"testing"
)

var issuesMigratedStorageParameters = []string{"autovacuum_vacuum_scale_factor=0", "autovacuum_vacuum_threshold=100", "fillfactor=80"}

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

// TestIssuesCarriesItsAutovacuumSettingsOnceMigrated: once Migrate has applied every migration, pg_class.reloptions of issues holds exactly autovacuum_vacuum_scale_factor=0,
// autovacuum_vacuum_threshold=100 and that fillfactor, and no other parameter.
func TestIssuesCarriesItsAutovacuumSettingsOnceMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if after := issuesStorageParameters(t, ctx, store); !slices.Equal(after, issuesMigratedStorageParameters) {
		t.Fatalf("issues carries %v once migrated, want exactly %v", after, issuesMigratedStorageParameters)
	}
}
