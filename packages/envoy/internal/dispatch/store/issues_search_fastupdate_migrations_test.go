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

// What the migration is for: with fastupdate on, which is what a GIN index is created with, a
// write of issues leaves entries in a pending list that every scan of issues_search then has to
// read before it reads anything else, and the planner prices that list above a sequential scan
// of issues. After the migration a write leaves nothing pending.
//
// The reading is gin_clean_pending_list's own answer, the pages it moved: non-zero where the
// index batches, 0 where it writes through. The control is the same writes against the same
// index with fastupdate turned back on, so a test that answered 0 because the writes were too
// small to fill a page would fail there too.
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

// The migration empties the list it inherits, rather than leaving it for the next autovacuum: a
// database that has been running carries entries written before the option was set, and setting
// the option stops new ones without moving those. This migrates a database that already batched
// a list and reads the index clean afterwards.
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
