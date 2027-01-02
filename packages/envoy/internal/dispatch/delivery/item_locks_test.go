//go:build testhooks

package delivery

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const lockedPullRequest = 153

type lockedRig struct{ *itemProtectionRig }

func newLockedRig(t *testing.T, headStored bool) *lockedRig {
	t.Helper()
	r := &lockedRig{newItemProtectionRig(t)}
	if headStored {
		if err := storesHead.run(r.ctx, r, r.pool); err != nil {
			t.Fatalf("seed the head: %v", err)
		}
	}
	return r
}

type lockedWrite struct {
	name string
	run  func(context.Context, *lockedRig, *store.Pool) error
}

const changeLogHeld = `select pg_advisory_xact_lock(6900, 0)`

var (
	numberHeld = fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, %s)`, store.ValueLockNamespace,
		store.ValueLockKey("pull_request_items", fmt.Sprintf("'%s#%d'", gadgetsRepo, lockedPullRequest)))
	storesHead = lockedWrite{name: "its first head", run: func(ctx context.Context, _ *lockedRig, pool *store.Pool) error {
		return UpsertPullRequestHead(ctx, pool, nil, unattributedHead(gadgetsRepo, lockedPullRequest))
	}}
)

func delivers(issue string) lockedWrite {
	return lockedWrite{name: "its delivery", run: func(ctx context.Context, _ *lockedRig, pool *store.Pool) error {
		return UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: gadgetsRepo, Number: lockedPullRequest, Title: "the work", URL: firstSourceURL(lockedPullRequest), Author: "octocat",
			IssueKey: &issue, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{}),
		})
	}}
}

func (r *lockedRig) keys(t *testing.T) string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `
		select format('head: %s %s', issue_key, target_project_keys) from pull_request_heads where number = $1
		union all select format('delivery: %s', issue_key) from delivery_pull_requests where number = $1
		union all select format('item: %s %s', item_claim_issue_keys, target_project_keys) from pull_request_items where number = $1
		union all select format('marks: %s', count(*)) from pull_request_item_claim_marks
		order by 1`, lockedPullRequest)
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	return strings.Join(keys, "\n")
}

// A third session holds the first write before its last lock and lets it go once the second write waits. The keys
// afterwards are those that the same two writes leave one after the other.
func TestTwoWritesAboutANewPullRequestCrossWithoutADeadlock(t *testing.T) {
	t.Parallel()
	for _, deliveryFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("its delivery before its first head: %t", deliveryFirst), func(t *testing.T) {
			t.Parallel()
			crossed, sequence := newLockedRig(t, false), newLockedRig(t, false)
			first, second := storesHead, delivers(crossed.own)
			if deliveryFirst {
				first, second = second, first
			}
			writer := func(write lockedWrite) crossingWriter {
				return crossingWriter{write.name, func(ctx context.Context, pool *store.Pool) error { return write.run(ctx, crossed, pool) }}
			}
			if !crossBehindALock(t, crossed.pool, changeLogHeld, writer(first), writer(second)) {
				t.Fatalf("%s ended before %s, so the two did not cross", second.name, first.name)
			}
			for _, write := range []lockedWrite{first, second} {
				if err := write.run(sequence.ctx, sequence, sequence.pool); err != nil {
					t.Fatalf("%s, in sequence: %v", write.name, err)
				}
			}
			if got, want := crossed.keys(t), sequence.keys(t); got != want {
				t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
			}
		})
	}
}

// Until it ends, a transaction that stored a row about a number without an item holds the lock on that number.
func TestAWriteBehindAnOpenTransactionThatNamesItsPullRequestEnds(t *testing.T) {
	t.Parallel()
	for _, write := range []lockedWrite{storesHead, delivers("GDGT-501")} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, false)
			open, err := r.pool.Begin(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			if _, err := open.Exec(r.ctx, numberHeld); err != nil {
				t.Fatal(err)
			}
			var held *store.HoldEndedError
			if err := write.run(r.ctx, r, r.pool); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) && !errors.As(err, &held) {
				t.Fatalf("%s behind an open transaction ends with %v, want the end of its lock wait, which its caller tries again", write.name, err)
			}
			if err := open.Rollback(r.ctx); err != nil {
				t.Fatal(err)
			}
			if err := write.run(r.ctx, r, r.pool); err != nil {
				t.Errorf("%s once that transaction has ended: %v", write.name, err)
			}
		})
	}
}

// The bound of the wait for a number ends with that wait, and the bound before it stands again.
func TestTheLockOnANumberLeavesNoBoundBehind(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for name, take := range map[string]func(pgx.Tx) error{
		"a head": func(tx pgx.Tx) error { return lockHeadNumber(ctx, tx, gadgetsRepo, 7) },
		"a delivery": func(tx pgx.Tx) error {
			return lockPullRequestRows(ctx, tx, PullRequestKey{Repo: gadgetsRepo, Number: 7})
		},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `set local lock_timeout = '7s'`); err != nil {
			t.Fatal(err)
		}
		bounds := func() (bounds [2]string) {
			t.Helper()
			if err := tx.QueryRow(ctx, `select current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&bounds[0], &bounds[1]); err != nil {
				t.Fatal(err)
			}
			return bounds
		}
		before := bounds()
		if err := take(tx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if after := bounds(); after != before {
			t.Errorf("%s: the bounds after the locks are %v, want %v", name, after, before)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func TestManyWritesAboutAPullRequestThatMovesDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const rounds = 25
	r := newLockedRig(t, false)
	pool := wideTestPool(t, r.pool)
	moves := func(first, second string) func(int) error {
		return func(round int) error { return delivers([]string{first, second}[round%2]).run(r.ctx, r, pool) }
	}
	again := func(int) error { return storesHead.run(r.ctx, r, pool) }
	writers := []struct {
		name  string
		write func(round int) error
	}{
		{"a move", moves(r.own, r.away)}, {"a move the other way", moves(r.away, r.own)},
		{"its head", again}, {"its head once more", again},
		{"its settlement", func(int) error { return settleItemMarks(r.ctx, pool) }},
	}
	failures := make([]error, len(writers))
	var writing sync.WaitGroup
	for place, writer := range writers {
		writing.Go(func() {
			for round := range rounds {
				if err := writer.write(round); err != nil {
					failures[place] = fmt.Errorf("%s, round %d: %w", writer.name, round, err)
					return
				}
			}
		})
	}
	writing.Wait()
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	r.settle(t)
	if stale := staleKeys(t, r.ctx, r.pool); len(stale) != 0 {
		t.Errorf("rows with stale keys after the writes: %v", stale)
	}
}
