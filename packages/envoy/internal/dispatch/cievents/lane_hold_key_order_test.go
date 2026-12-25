package cievents

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func lockWaitersAtLeast(t *testing.T, pool *store.Pool, n int) (string, bool) {
	t.Helper()
	var waiting int
	err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity
		where datname = current_database() and wait_event_type = 'Lock' and pid <> pg_backend_pid()`).Scan(&waiting)
	return fmt.Sprintf("waiting=%d, err=%v", waiting, err), err == nil && waiting >= n
}

const headKeyLock = `select pg_advisory_xact_lock(hashtext('ci_lane_head_holds'), hashtext(lower($1) || '@' || $2))`

// Two batches over heads 1-2 and 2-3, where heads 1 and 3 take the same 32-bit hold lock key, never
// deadlock: each takes its heads' locks in the order of the keys themselves, not of the heads. The
// test finds three commits s1 < s2 < s3 whose keys collide at s1 and s3 and not at s2. A third
// transaction holds the key of s1; batch X (statuses at s1 and s2) begins and waits, then batch Y
// (statuses at s2 and s3) begins and waits; then the third lets go. Both batches commit. The
// control takes each batch's keys one statement at a time in its heads' order (s1 then s2, s2 then
// s3): X waits for s1's key while Y holds s2's and queues for s3's, the same key, so X, granted it,
// waits for Y, and Postgres ends one of them with its deadlock (SQLSTATE 40P01).
//
// Mutant (fails): the hold locks taken in the order of the heads (the first case deadlocks).
func TestTwoBatchesWhoseHeadsShareALockKeyNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		control bool
	}{{name: "the batches as the intake applies them"}, {name: "each batch's keys locked in its heads' order, the control", control: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			var s1, s2, s3 string
			if err := pool.QueryRow(ctx, `select lpad(to_hex(min(i)), 40, '0'), lpad(to_hex(min(i) + 1), 40, '0'), lpad(to_hex(max(i)), 40, '0')
				from generate_series(1, 400000) i
				group by hashtext(lower($1) || '@' || lpad(to_hex(i), 40, '0'))
				having count(*) > 1 and max(i) - min(i) >= 2
					and hashtext(lower($1) || '@' || lpad(to_hex(min(i) + 1), 40, '0')) <> hashtext(lower($1) || '@' || lpad(to_hex(min(i)), 40, '0'))
				limit 1`, testRepo).Scan(&s1, &s2, &s3); err != nil {
				t.Fatalf("find two commits whose hold lock keys collide: %v", err)
			}
			now := time.Now()
			status := func(sha, context string, id int64, seq uint64) Raw {
				return rawOf(t, statusAnswer(t, sha, context, []testStatus{{sha: sha, context: context, state: "success", id: id, created: now}},
					1, now, seq))
			}
			run := func(heads []string, batch []Raw) func(context.Context, pgx.Tx) error {
				return func(ctx context.Context, tx pgx.Tx) error {
					if !tc.control {
						_, err := ApplyBatch(ctx, tx, NewRegistry(StatusHandler()), batch)
						return err
					}
					for _, sha := range heads {
						if _, err := tx.Exec(ctx, headKeyLock, testRepo, sha); err != nil {
							return err
						}
					}
					return nil
				}
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.Background()) }()
			if _, err := holder.Exec(ctx, headKeyLock, testRepo, s1); err != nil {
				t.Fatal(err)
			}
			start := func(apply func(context.Context, pgx.Tx) error) chan error {
				done := make(chan error, 1)
				go func() { done <- commitIn(ctx, pool, func(tx pgx.Tx) error { return apply(ctx, tx) }) }()
				return done
			}
			x := start(run([]string{s1, s2}, []Raw{status(s1, "ci/a", 701, 10), status(s2, "ci/b", 702, 11)}))
			testwait.Until(t, "batch X to wait on a lock", func() (string, bool) { return lockWaitersAtLeast(t, pool, 1) })
			y := start(run([]string{s2, s3}, []Raw{status(s2, "ci/c", 703, 20), status(s3, "ci/d", 704, 21)}))
			testwait.Until(t, "batch Y to wait on a lock too", func() (string, bool) { return lockWaitersAtLeast(t, pool, 2) })
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			xErr, yErr := testwait.Receive(t, "batch X to end", x), testwait.Receive(t, "batch Y to end", y)
			if tc.control {
				if !isDeadlock(xErr) && !isDeadlock(yErr) {
					t.Errorf("the control did not deadlock (X: %v; Y: %v): it shows nothing", xErr, yErr)
				}
				return
			}
			if xErr != nil || yErr != nil {
				t.Errorf("batch X ended %v and batch Y %v, want both committed", xErr, yErr)
			}
		})
	}
}
