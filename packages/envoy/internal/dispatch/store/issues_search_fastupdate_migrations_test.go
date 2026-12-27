package store

import (
	"context"
	"slices"
	"testing"
)

const issuesSearchFastupdate = 20261108015800

func issuesSearchPending(t *testing.T, ctx context.Context, store *Store) int {
	t.Helper()
	var pages int
	if err := store.Pool.QueryRow(ctx, `select gin_clean_pending_list('issues_search')`).Scan(&pages); err != nil {
		t.Fatalf("empty the pending list: %v", err)
	}
	return pages
}

func writeIssuesForTheIndex(t *testing.T, ctx context.Context, store *Store, from, count int) {
	t.Helper()
	for number := from; number < from+count; number++ {
		seedIssueWithSpec(t, ctx, store, number,
			"Harbour survey", "The astrolabe measures altitude over the meridian at the quadrant's own scale.")
	}
}

func holdAutovacuumOffIssues(t *testing.T, ctx context.Context, store *Store) {
	t.Helper()
	if _, err := store.Pool.Exec(ctx, `alter table issues set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("turn autovacuum off on issues: %v", err)
	}
}

func TestIssuesSearchFastupdateMigrationStopsTheIndexBatchingItsWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesSearchFastupdate)
	holdAutovacuumOffIssues(t, ctx, store)

	var options []string
	if err := store.Pool.QueryRow(ctx,
		`select coalesce(reloptions, '{}') from pg_class where relname = 'issues_search'`).Scan(&options); err != nil {
		t.Fatalf("read the index's options: %v", err)
	}
	if !slices.Contains(options, "fastupdate=off") {
		t.Fatalf("issues_search's options are %v, want fastupdate=off", options)
	}

	writeIssuesForTheIndex(t, ctx, store, 1, 200)
	if pages := issuesSearchPending(t, ctx, store); pages != 0 {
		t.Errorf("issues_search held %d pages of pending entries after the migration, want none", pages)
	}

	if _, err := store.Pool.Exec(ctx, `alter index issues_search set (fastupdate = on)`); err != nil {
		t.Fatalf("turn fastupdate back on: %v", err)
	}
	writeIssuesForTheIndex(t, ctx, store, 1001, 200)
	if pages := issuesSearchPending(t, ctx, store); pages == 0 {
		t.Fatalf("issues_search held nothing pending with fastupdate on, so the reading above decided nothing")
	}
}

func TestIssuesSearchFastupdateMigrationEmptiesTheListItInherits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, issuesSearchFastupdate-1)
	holdAutovacuumOffIssues(t, ctx, store)

	writeIssuesForTheIndex(t, ctx, store, 1, 200)
	var pending bool
	if err := store.Pool.QueryRow(ctx,
		`select gin_clean_pending_list('issues_search') > 0`).Scan(&pending); err != nil {
		t.Fatalf("read the inherited pending list: %v", err)
	}
	writeIssuesForTheIndex(t, ctx, store, 1001, 200)
	if !pending {
		t.Fatalf("the schema before the migration batched nothing, so this test decides nothing")
	}

	migrateAbove(t, store, issuesSearchFastupdate-1, issuesSearchFastupdate)
	if pages := issuesSearchPending(t, ctx, store); pages != 0 {
		t.Errorf("issues_search still held %d pages of pending entries after the migration, want none", pages)
	}
}
