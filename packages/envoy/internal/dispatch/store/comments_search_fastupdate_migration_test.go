package store

import (
	"context"
	"testing"
)

func TestACommentIsInItsSearchIndexAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedIssueWithSpec(t, ctx, store, 1, "Harbour survey", "The spec.")
	if _, err := store.Pool.Exec(ctx, `alter table comments set (autovacuum_enabled = false)`); err != nil {
		t.Fatalf("turn autovacuum off on comments: %v", err)
	}
	pendingAfterWrites := func() (pages int) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `
			insert into comments (issue_key, author, body)
			select (select key from issues limit 1), '{"kind":"user","id":"alice"}', 'The astrolabe reads altitude ' || n
			from generate_series(1, 200) n`); err != nil {
			t.Fatalf("write 200 comments: %v", err)
		}
		if err := store.Pool.QueryRow(ctx, `select gin_clean_pending_list('comments_search')`).Scan(&pages); err != nil {
			t.Fatalf("empty the pending list: %v", err)
		}
		return pages
	}
	if pages := pendingAfterWrites(); pages != 0 {
		t.Errorf("200 comments left %d pages of comments_search to a later write, want none", pages)
	}
	if _, err := store.Pool.Exec(ctx, `alter index comments_search set (fastupdate = on)`); err != nil {
		t.Fatalf("turn fastupdate on: %v", err)
	}
	if pages := pendingAfterWrites(); pages == 0 {
		t.Fatal("with fastupdate on 200 comments left nothing pending, so the reading above decided nothing")
	}
}
