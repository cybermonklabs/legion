package delivery

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// If this test fails because it is brittle, delete it.
func TestAParkingThatWaitedParksTheLinkReadsOwedMeanwhile(t *testing.T) {
	t.Parallel()
	const name = "acme/widgets"
	ctx := t.Context()
	r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
	repo, err := settingRepo(name)
	if err != nil {
		t.Fatal(err)
	}
	link := func(pool *store.Pool, number int) error {
		tx, err := pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			windowAttributor().QueueLinkedReads(b, []string{fmt.Sprintf("https://github.com/%s/pull/%d", name, number)})
			return nil
		}); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	if err := link(r.pool, 101); err != nil {
		t.Fatal(err)
	}
	if err := storetest.AnswerAfterWait(t, &store.Store{Pool: r.pool}, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockAdvisory(ctx, tx, advisorystore.LockPullRequestLinkRead(name, 101))
	}, func() error { return r.parkLinkReads(ctx, repo) }, func(other *store.Store) error { return link(other.Pool, 102) }); err != nil {
		t.Fatal(err)
	}
	var parked int
	if err := r.pool.QueryRow(ctx, `select count(*) from pull_request_link_reads where due_at = 'infinity'`).Scan(&parked); err != nil {
		t.Fatal(err)
	}
	if parked != 2 {
		t.Errorf("%d link reads are parked, want 2: the one that waited for its head and the one owed during the wait", parked)
	}
}
