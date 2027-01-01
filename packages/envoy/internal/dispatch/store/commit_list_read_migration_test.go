package store

import (
	"testing"
)

// TestTheCommitListColumnsLeaveEachStoredRowUnread shows the migrations that add
// pull_request_heads.commit_list_read and delivery_pull_requests.attribution_commit_list_cut
// leaving every row stored before them, and every row the release before writes, with no answer,
// and refusing an answer the code does not write.
func TestTheCommitListColumnsLeaveEachStoredRowUnread(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const first, last = 20270101012000, 20270101012200
	store := openMigratedTestStore(t, migrationBefore(t, first))
	write := func(number int) {
		t.Helper()
		if _, err := store.Pool.Exec(ctx, `
			insert into pull_request_heads (repo, number, head_sha, state, event_at) values ('acme/widgets', $1, 'aaaa', 'merged', now())
		`, number); err != nil {
			t.Fatalf("store the head of #%d as the release before does: %v", number, err)
		}
		if _, err := store.Pool.Exec(ctx, `
			insert into delivery_pull_requests (repo, number, title, url, author, created_at) values ('acme/widgets', $1, 'Work', 'https://github.com/acme/widgets/pull/1', 'octocat', now())
		`, number); err != nil {
			t.Fatalf("store the delivery row of #%d as the release before does: %v", number, err)
		}
	}
	write(1)
	if err := store.migrate(ctx, migrationsThrough(t, last)); err != nil {
		t.Fatalf("migrate to %d: %v", last, err)
	}
	write(2)
	var answered int
	if err := store.Pool.QueryRow(ctx, `
		select count(h.commit_list_read) + count(h.incomplete_read_id) + count(d.attribution_commit_list_cut)
		from pull_request_heads h join delivery_pull_requests d using (repo, number)
	`).Scan(&answered); err != nil || answered != 0 {
		t.Fatalf("the rows stored without the columns hold %d answers, %v; want none", answered, err)
	}
	for _, read := range []string{"open", "open_cut", "merged", "merged_cut", "merged_unread"} {
		if _, err := store.Pool.Exec(ctx, `update pull_request_heads set commit_list_read = $1 where number = 1`, read); err != nil {
			t.Errorf("store the answer %q: %v", read, err)
		}
	}
	if _, err := store.Pool.Exec(ctx, `update pull_request_heads set commit_list_read = 'cut' where number = 1`); err == nil {
		t.Error("the answer \"cut\" was stored, want the column's check to refuse it")
	}
}
