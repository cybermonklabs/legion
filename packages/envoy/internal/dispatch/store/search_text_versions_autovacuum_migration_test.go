package store

import (
	"context"
	"slices"
	"testing"
)

const textVersionsAutovacuumVersion = 20270101164000

// TestThePastTextsCarryTheirAutovacuumSharesOnceMigrated: search_text_versions has no storage parameter on a store migrated
// to the version before the migration, and exactly the two shares once Migrate has applied every migration.
func TestThePastTextsCarryTheirAutovacuumSharesOnceMigrated(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, textVersionsAutovacuumVersion-1)

	if before := storageParameters(t, ctx, store, "public.search_text_versions"); len(before) != 0 {
		t.Fatalf("search_text_versions carries %v before the migration, want no storage parameter", before)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	want := []string{"autovacuum_vacuum_insert_scale_factor=0.02", "autovacuum_vacuum_scale_factor=0.02"}
	if after := storageParameters(t, ctx, store, "public.search_text_versions"); !slices.Equal(after, want) {
		t.Fatalf("search_text_versions carries %v once migrated, want exactly %v", after, want)
	}
}
