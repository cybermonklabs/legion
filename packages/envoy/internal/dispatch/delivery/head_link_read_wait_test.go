package delivery

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheHeadLinkReadWaitsStayOutsideTheirTransactions holds the head link read lock of
// acme/widgets#20 in another session for storetest.HeldWaitSpan once the writer under test queues
// behind it: a park of the pull request's owed link read (parkLinkReads) and a write of its head
// (UpsertPullRequestHead). Each waits for the lock with no transaction older than
// storetest.HeldWaitTransactionBound, and once the lock is given back parks the read or writes the
// head.
func TestTheHeadLinkReadWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	held := heldHeadLinkRead(parkedLinkRepo, 20)
	t.Run("park/parkLinkReads", func(t *testing.T) {
		r, _ := newWindowTestReconcile(t, &windowTestCI{present: true})
		ctx := t.Context()
		seedLinkIssues(t, ctx, r.pool, 2)
		linkPull(t, ctx, r.pool, "LINK-2", parkedLinkURL)
		got, samples := storetest.HoldPastTries(t, &store.Store{Pool: r.pool}, 0, held, func() error {
			return r.parkLinkReads(ctx, parkingTestRepo(t))
		})
		samples.RequireOutside(t, held.Statement)
		if got != nil {
			t.Fatalf("the park after the hold: %v", got)
		}
		var parked bool
		if err := r.pool.QueryRow(ctx, `select due_at = 'infinity' from pull_request_link_reads where repo = $1 and number = 20`,
			parkedLinkRepo).Scan(&parked); err != nil || !parked {
			t.Fatalf("#20's owed link read parked=%t, error=%v; want parked", parked, err)
		}
	})
	t.Run("head-write/UpsertPullRequestHead", func(t *testing.T) {
		database := storetest.Open(t)
		ctx := t.Context()
		got, samples := storetest.HoldPastTries(t, database, 0, held, func() error {
			return UpsertPullRequestHead(ctx, database.Pool, nil, firstParkingTestHead())
		})
		samples.RequireOutside(t, held.Statement)
		if got != nil {
			t.Fatalf("the head write after the hold: %v", got)
		}
		var stored bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pull_request_heads where repo = $1 and number = 20)`,
			parkedLinkRepo).Scan(&stored); err != nil || !stored {
			t.Fatalf("the head of #20 stored=%t, error=%v; want it stored", stored, err)
		}
	})
}

// heldHeadLinkRead is the head link read lock of repo#number as this test's holder takes it: the
// key refs.PullRequestHeadLockKey hashes, spelled here so the test reads the same lock whatever
// spelling the code under test takes it in. The waiter's statement is not checked, only that it
// waits on no transaction of its own.
func heldHeadLinkRead(repo string, number int64) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{
		Take: func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0))`,
				repo, number)
			return err
		},
	}
}
