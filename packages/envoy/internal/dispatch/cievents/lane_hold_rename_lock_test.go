package cievents

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A repository's rename does not split the locks of a run's writers, and a replay locks its rows in
// the order a live batch does. The record holds check runs 1101 and 1102 of head A under the
// repository's old name; their deliveries under that name wait parked as no_handler, 1102 first.
// The replay applies 1102 and stops; a live batch of the same two runs under the repository's new
// name, with the same repository id, begins. Once the live batch waits on a lock, the replay goes
// on. Both commit, and no row stays parked. The control applies the parked deliveries in their
// order with no lock of the replay's: it holds 1102 and waits for 1101, which the live batch locked
// before it waited for 1102, and Postgres ends one of them with its deadlock (SQLSTATE 40P01).
//
// Mutant (fails): no object locks, head locks keyed by the repository's name alone, and the
// replay's rows locked in their stream order (the first case deadlocks).
func TestAReplayUnderARepositorysOldNameAndALiveBatchUnderItsNewNameNeverDeadlock(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		control bool
	}{
		{name: "the replay as the intake runs it"},
		{name: "the parked deliveries applied in their order without the replay's locks, the control", control: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := testPool(t)
			a := headSHA(101)
			const oldName, newName = "octo-org/octo-old", "octo-org/octo-new"
			run := func(repo string, id int64) testRun { return testRun{id: id, suite: 9100, sha: a, repo: repo} }
			insertRun(t, pool, run(oldName, 1101), 1)
			insertRun(t, pool, run(oldName, 1102), 2)
			body := func(r testRun, seq uint64) Raw { return rawOf(t, delivery(t, recorded(t, "completed", r, nil), seq)) }
			parked := []Raw{body(run(oldName, 1102), 10), body(run(oldName, 1101), 11)}
			if !tc.control {
				applyCommitted(t, pool, NewRegistry(), parked...)
			}

			paused, resume := make(chan struct{}), make(chan struct{})
			replaying := CheckRunHandler()
			apply := replaying.Apply
			replaying.Apply = func(ctx context.Context, tx pgx.Tx, msg Message) (Applied, error) {
				applied, err := apply(ctx, tx, msg)
				if msg.StreamSeq == 10 {
					close(paused)
					select {
					case <-resume:
					case <-time.After(30 * time.Second):
					}
				}
				return applied, err
			}
			replay := NewRegistry(replaying)
			replayDone := make(chan error, 1)
			go func() {
				if !tc.control {
					_, err := NewReplayer(replay, nil).Batch(ctx, pool, time.Now())
					replayDone <- err
					return
				}
				replayDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
					for _, raw := range parked {
						if _, err := applyOne(ctx, tx, replay, decodeRaw(raw), false); err != nil {
							return err
						}
					}
					return nil
				})
			}()
			testwait.Receive(t, "the replay to apply 1102 and stop", paused)
			liveDone := make(chan error, 1)
			go func() {
				liveDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
					_, err := ApplyBatch(ctx, tx, NewRegistry(CheckRunHandler()), []Raw{body(run(newName, 1101), 20), body(run(newName, 1102), 21)})
					return err
				})
			}()
			testwait.Until(t, "the live batch to wait on a lock", func() (string, bool) { return lockWaiters(t, pool) })
			close(resume)
			replayErr := testwait.Receive(t, "the replay to end", replayDone)
			liveErr := testwait.Receive(t, "the live batch to end", liveDone)
			if tc.control {
				if !isDeadlock(replayErr) && !isDeadlock(liveErr) {
					t.Errorf("the control did not deadlock (replay: %v; live: %v): it shows nothing", replayErr, liveErr)
				}
				return
			}
			if replayErr != nil || liveErr != nil {
				t.Errorf("the replay ended %v and the live batch %v, want both committed", replayErr, liveErr)
			}
			var still int
			if err := pool.QueryRow(ctx, `select count(*) from ci_event_parked`).Scan(&still); err != nil {
				t.Fatal(err)
			}
			if still != 0 {
				t.Errorf("%d rows are still parked after the replay, want none", still)
			}
		})
	}
}
