package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func storeHeadAndTexts(t *testing.T, store *Store, number int) {
	t.Helper()
	ctx := context.Background()
	if _, err := store.Pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, state) values ('acme/widgets', $1, 'aaaa', 'legion/ACME-1', 'merged')
	`, number); err != nil {
		t.Fatalf("store #%d: %v", number, err)
	}
	if _, err := store.Pool.Exec(ctx, `
		insert into pull_request_texts (repo, number, head_sha, head_ref, head_repo, base_ref, title, body)
		values ('acme/widgets', $1, 'aaaa', 'legion/ACME-1', 'acme/widgets', 'main', 'A change', 'No key here.')
	`, number); err != nil {
		t.Fatalf("store the texts of #%d: %v", number, err)
	}
}

func textsRows(t *testing.T, store *Store) []string {
	t.Helper()
	rows, err := store.Pool.Query(context.Background(), `select repo || '#' || number from pull_request_texts order by 1`)
	if err != nil {
		t.Fatalf("read pull_request_texts: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read pull_request_texts: %v", err)
	}
	return keys
}

func TestTheTextsGoWithTheirResultsRow(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	storeHeadAndTexts(t, store, 1)
	storeHeadAndTexts(t, store, 2)
	if _, err := store.Pool.Exec(context.Background(), `delete from pull_request_heads where repo = 'acme/widgets' and number = 1`); err != nil {
		t.Fatalf("delete #1: %v", err)
	}
	if got := textsRows(t, store); len(got) != 1 || got[0] != "acme/widgets#2" {
		t.Errorf("texts after the results row of #1 is deleted = %v, want [acme/widgets#2]", got)
	}
}

func TestARenameMovesTheTexts(t *testing.T) {
	t.Parallel()
	store := openTestStore(t)
	storeHeadAndTexts(t, store, 1)
	if _, err := store.Pool.Exec(context.Background(), `update pull_request_heads set repo = 'acme/gizmos' where repo = 'acme/widgets' and number = 1`); err != nil {
		t.Fatalf("rename #1's repository: %v", err)
	}
	if got := textsRows(t, store); len(got) != 1 || got[0] != "acme/gizmos#1" {
		t.Errorf("texts after the rename = %v, want [acme/gizmos#1]", got)
	}
}

func TestARefusalStampLogsNoDeliveryChange(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openTestStore(t)
	if _, err := store.Pool.Exec(ctx, `
		insert into delivery_pull_requests (repo, number, title, url, author)
		values ('acme/widgets', 1, 'A change', 'https://github.com/acme/widgets/pull/1', 'someone')
	`); err != nil {
		t.Fatalf("store #1's timeline row: %v", err)
	}
	changes := func() int {
		t.Helper()
		var n int
		if err := store.Pool.QueryRow(ctx, `select count(*) from delivery_changes`).Scan(&n); err != nil {
			t.Fatalf("count delivery_changes: %v", err)
		}
		return n
	}
	before := changes()
	if _, err := store.Pool.Exec(ctx, `update delivery_pull_requests set facts_refused_at = clock_timestamp() where repo = 'acme/widgets' and number = 1`); err != nil {
		t.Fatalf("stamp #1's refusal: %v", err)
	}
	if got := changes(); got != before {
		t.Errorf("a refusal stamp logged %d rows of delivery_changes, want none", got-before)
	}
	if _, err := store.Pool.Exec(ctx, `update delivery_pull_requests set title = 'A new title' where repo = 'acme/widgets' and number = 1`); err != nil {
		t.Fatalf("retitle #1: %v", err)
	}
	if got := changes(); got != before+1 {
		t.Errorf("a new title logged %d rows of delivery_changes, want 1 (the control)", got-before)
	}
}
