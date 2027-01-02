package store

import (
	"context"
	"testing"
)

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
