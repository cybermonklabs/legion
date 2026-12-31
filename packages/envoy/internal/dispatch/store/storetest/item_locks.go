package storetest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// RequireItemLockedFirst runs write, which stores a row about pull request number of repo, while another transaction
// holds the locks that the item's own writer takes: the lock on the number where the pull request has no item, and the
// item where it has one. That transaction then runs wants, which locks at least one row that the item's writer locks after
// the item. The test fails where write holds that row already, since the two would wait for each other.
func RequireItemLockedFirst(t *testing.T, pool *store.Pool, repo string, number int, wants string, write func(ctx context.Context) error) {
	t.Helper()
	ctx := testwait.Context(t)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder of the item: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, itemWriterLocks, repo, number); err != nil {
		t.Fatalf("lock the number of a pull request without an item: %v", err)
	}
	if _, err := holder.Exec(ctx, `select 1 from pull_request_items where repo = $1 and number = $2 for update`, repo, number); err != nil {
		t.Fatalf("lock the item: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- write(ctx) }()
	early := testwait.Until(t, "the write to wait for the item, or to end", func() (early *error, settled bool) {
		select {
		case err := <-done:
			return &err, true
		default:
		}
		waiting, err := LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return nil, waiting > 0
	})
	if early != nil {
		t.Fatalf("the write ended with %v and never waited for the item", *early)
	}
	if _, err := holder.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
		t.Fatalf("bound the holder's wait: %v", err)
	}
	if tag, err := holder.Exec(ctx, wants); err != nil {
		t.Errorf("the write waits for the item and holds what the item's writer locks next: %s: %v", wants, err)
	} else if tag.RowsAffected() == 0 {
		t.Errorf("%s locks no row, so the test shows no order", wants)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the item: %v", err)
	}
	if err := testwait.Receive(t, "the write to end once the item is free", done); err != nil {
		t.Errorf("the write, once the item is free: %v", err)
	}
}

var itemWriterLocks = store.NewItemLocksSQL(`select $1::text as repo, $2::integer as number`,
	`select null::text as repo, null::integer as number, '' as head_sha, '' as head_ref, '' as read_via where false`)
