package cievents

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A live batch of a check run and a status of head A, and a replay of a parked status and a parked
// check run of A, never deadlock: the live batch takes A's hold lock before it locks any row, the
// check run's among them, as the replay takes it before its rows. The record holds A's check run C
// and A's ci/x, made before the activation; the replay's rows wait, parked as no_handler. The live
// batch locks C and stops there; the replay begins. Once the replay waits on a lock, the live batch
// goes on. Both commit. The control, the live batch's Lock step and applies without A's hold lock
// first, holds C while the replay holds A and ci/x and waits for C, and then waits for ci/x or A
// itself: Postgres ends one of them with its deadlock (SQLSTATE 40P01).
//
// Mutant (fails): a live batch that locks its check runs before its heads' hold locks (the first
// case deadlocks).
func TestALiveMixedBatchAndAReplayOfOneHeadNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		control bool
	}{{name: "the live batch as the intake applies it"}, {name: "the live batch without its head locks, the control", control: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a := headSHA(99)
			run := testRun{id: 870, suite: 8700, sha: a, repo: testRepo}
			before, now := laneActivatedAt.Add(-time.Hour), time.Now()
			applyEach(t, pool, runAt(t, run, before, before, 2))
			statusAt(t, pool, a, "ci/x", 950, before, 3)
			replacing := func(id int64, seq uint64) Raw {
				return rawOf(t, statusAnswer(t, a, "ci/x", []testStatus{{sha: a, context: "ci/x", state: "failure", id: id, created: now}},
					1, now, seq))
			}
			applyCommitted(t, pool, NewRegistry(), replacing(960, 10), rawOf(t, runAt(t, run, now, now, 11)))

			paused, resume := make(chan struct{}), make(chan struct{})
			checkRuns := CheckRunHandler()
			lock := checkRuns.Lock
			checkRuns.Lock = func(ctx context.Context, tx pgx.Tx, msgs []Message) error {
				if err := lock(ctx, tx, msgs); err != nil {
					return err
				}
				close(paused)
				select {
				case <-resume:
				case <-time.After(30 * time.Second):
				}
				return nil
			}
			live := NewRegistry(checkRuns, StatusHandler())
			batch := []Raw{rawOf(t, runAt(t, run, now, now.Add(time.Minute), 20)), replacing(970, 21)}
			liveDone := make(chan error, 1)
			go func() {
				liveDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
					if !tc.control {
						_, err := ApplyBatch(ctx, tx, live, batch)
						return err
					}
					messages := make([]decoded, len(batch))
					for i, raw := range batch {
						messages[i] = decodeRaw(raw)
					}
					if err := lockBatch(ctx, tx, live, messages); err != nil {
						return err
					}
					for _, d := range messages {
						if _, err := applyOne(ctx, tx, live, d, false); err != nil {
							return err
						}
					}
					return nil
				})
			}()
			testwait.Receive(t, "the live batch to lock C and stop", paused)
			replayDone := make(chan error, 1)
			go func() {
				_, err := NewReplayer(NewRegistry(CheckRunHandler(), StatusHandler()), nil).Batch(ctx, pool, time.Now())
				replayDone <- err
			}()
			testwait.Until(t, "the replay to wait on a lock", func() (string, bool) { return lockWaiters(t, pool) })
			close(resume)
			liveErr := testwait.Receive(t, "the live batch to end", liveDone)
			replayErr := testwait.Receive(t, "the replay to end", replayDone)
			if tc.control {
				if !isDeadlock(liveErr) && !isDeadlock(replayErr) {
					t.Errorf("the control did not deadlock (live: %v; replay: %v): it shows nothing", liveErr, replayErr)
				}
				return
			}
			if liveErr != nil || replayErr != nil {
				t.Errorf("the live batch ended %v and the replay %v, want both committed", liveErr, replayErr)
			}
			var parked int
			if err := pool.QueryRow(ctx, `select count(*) from ci_event_parked`).Scan(&parked); err != nil {
				t.Fatal(err)
			}
			if parked != 0 {
				t.Errorf("%d rows are still parked after the replay, want none", parked)
			}
		})
	}
}
