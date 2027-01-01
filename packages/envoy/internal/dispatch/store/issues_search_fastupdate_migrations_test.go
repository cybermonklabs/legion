package store

import (
	"context"
	"slices"
	"testing"
)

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

func TestTheIssuesSearchIndexBatchesNoWrites(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	seedCoreWithADefaultAssignee(t, store)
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
		t.Errorf("issues_search held %d pages of pending entries, want none", pages)
	}

	if _, err := store.Pool.Exec(ctx, `alter index issues_search set (fastupdate = on)`); err != nil {
		t.Fatalf("turn fastupdate back on: %v", err)
	}
	writeIssuesForTheIndex(t, ctx, store, 1001, 200)
	if pages := issuesSearchPending(t, ctx, store); pages == 0 {
		t.Fatalf("issues_search held nothing pending with fastupdate on, so the reading above decided nothing")
	}
}
