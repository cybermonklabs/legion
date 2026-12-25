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

func parkedCount(t *testing.T, pool *store.Pool) string {
	t.Helper()
	return rowText(t, pool, `select count(*)::text from ci_event_parked`)
}

const oldInsertsSuite = `insert into ci_check_suites (check_suite_id, repository_id, repo, head_sha, app_id, app_slug, status,
	conclusion, latest_check_runs_count, lists_pull_request, updated_at, completed_attempt, first_stored_at,
	last_message_at, stream_seq, stream_epoch, delivery)
	values ($1, $2, $3, $4, $5, $6, 'queued', '', 1, true, $7, 1, $7, $7, 1, $8, 'old-build')`

// untilTheTestedSideIsAborted runs attempt 0, 1, ... until one reports that Postgres aborted the
// side under test with its deadlock (SQLSTATE 40P01), which Postgres does not promise for either
// side of a cycle, and fails the test where none of 5 attempts does.
func untilTheTestedSideIsAborted(t *testing.T, attempt func(t *testing.T, i int) bool) {
	t.Helper()
	for i := range 5 {
		if attempt(t, i) {
			return
		}
		t.Logf("attempt %d: Postgres aborted the old writer, not the side under test; trying again", i)
	}
	t.Fatal("in 5 attempts Postgres never aborted the side under test")
}

func beginOldWriter(t *testing.T, pool *store.Pool, first string, args ...any) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), first, args...); err != nil {
		t.Fatal(err)
	}
	return tx
}

func runOldWriter(ctx context.Context, tx pgx.Tx, then string, args ...any) chan error {
	done := make(chan error, 1)
	go func() {
		_, err := tx.Exec(ctx, then, args...)
		if err == nil {
			err = tx.Commit(ctx)
		}
		done <- err
	}()
	return done
}

// During a roll a CI writer of the build before, which takes none of this build's object locks (a
// transaction of the test's own here), can deadlock with this build's batch: the old writer inserts
// one suite, then this build's batch of two suites inserts the other and waits for the first, then
// the old writer inserts the other. Postgres aborts one of them; the test runs again until it
// aborts this build's batch. The batch fails as a whole and parks nothing; applied again once the
// old writer commits, as the intake hands a failed batch back for redelivery, it applies both.
func TestABatchADeadlockWithAnotherBuildAbortsIsHandedBackAndAppliedOnRedelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	untilTheTestedSideIsAborted(t, func(t *testing.T, i int) bool {
		a := headSHA(120 + i)
		one, two := int64(9901+10*i), int64(9902+10*i)
		now := time.Now()
		suite := func(id int64, seq uint64) Raw { return rawOf(t, newTestSuite(id, a, 1, now).delivery(t, seq)) }
		batch := []Raw{suite(two, uint64(200+10*i)), suite(one, uint64(201+10*i))}
		old := beginOldWriter(t, pool, oldInsertsSuite, one, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch)
		newDone := make(chan error, 1)
		go func() {
			newDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
				_, err := ApplyBatch(ctx, tx, NewRegistry(CheckSuiteHandler()), batch)
				return err
			})
		}()
		testwait.Until(t, "this build's batch to wait for the old writer's suite", func() (string, bool) { return lockWaiters(t, pool) })
		oldDone := runOldWriter(ctx, old, oldInsertsSuite, two, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch)
		first := testwait.Receive(t, "this build's batch to end", newDone)
		oldErr := testwait.Receive(t, "the old writer to end", oldDone)
		if !isDeadlock(first) {
			if !isDeadlock(oldErr) {
				t.Fatalf("this build's batch ended %v and the old writer %v, want one of them aborted with a deadlock", first, oldErr)
			}
			return false
		}
		if err := commitIn(ctx, pool, func(tx pgx.Tx) error {
			_, err := ApplyBatch(ctx, tx, NewRegistry(CheckSuiteHandler()), batch)
			return err
		}); err != nil {
			t.Fatalf("the batch applied again: %v", err)
		}
		if got := parkedCount(t, pool); got != "0" {
			t.Errorf("%s messages are parked, want none", got)
		}
		if got := rowText(t, pool, `select string_agg(status, ',' order by check_suite_id) from ci_check_suites
			where check_suite_id in ($1, $2)`, one, two); got != "completed,completed" {
			t.Errorf("suites %d and %d are %s, want both as the batch's deliveries hold them, completed", one, two, got)
		}
		return true
	})
}

// A message the intake applies alone, after its fifth delivery, that a deadlock with a writer of
// another build aborts is handed back, never parked as poison: the old writer holds A's hold row,
// this build's retry of a status of A that replaces one made before the activation locks the
// status's row and waits for the hold row, and the old writer then asks for the status's row.
// Postgres aborts one of them; the test runs again until it aborts the retry. The retry parks
// nothing and answers the deadlock, so the intake hands the message back; applied again once the
// old writer commits, it applies.
//
// Mutant (fails): any error of a message applied alone parked as poison (the retry parks the
// status).
func TestARetryADeadlockWithAnotherBuildAbortsIsHandedBackNotParked(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	untilTheTestedSideIsAborted(t, func(t *testing.T, i int) bool {
		a := headSHA(130 + i)
		name := fmt.Sprintf("ci/x%d", i)
		statusAt(t, pool, a, name, int64(1090+10*i), laneActivatedAt.Add(-time.Hour), uint64(300+10*i))
		replacing := rawOf(t, statusAnswer(t, a, name, []testStatus{{sha: a, context: name, state: "failure", id: int64(1091 + 10*i),
			created: time.Now()}}, 1, time.Now(), uint64(301+10*i)))
		old := beginOldWriter(t, pool, `insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
			values (1, lower($1), $2, now(), 'status', 'old-build-hold')`, testRepo, a)
		type retried struct {
			result Result
			err    error
		}
		retry := func() retried {
			var result Result
			err := commitIn(ctx, pool, func(tx pgx.Tx) error {
				var err error
				result, err = ApplyAlone(ctx, tx, NewRegistry(StatusHandler()), replacing)
				return err
			})
			return retried{result: result, err: err}
		}
		newDone := make(chan retried, 1)
		go func() { newDone <- retry() }()
		testwait.Until(t, "the retry to wait for the old writer's hold row", func() (string, bool) { return lockWaiters(t, pool) })
		oldDone := runOldWriter(ctx, old, `select 1 from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2
			and context = $3 for update`, testRepo, a, name)
		first := testwait.Receive(t, "the retry to end", newDone)
		oldErr := testwait.Receive(t, "the old writer to end", oldDone)
		if !isDeadlock(first.err) && !isDeadlock(first.result.Err) {
			if !isDeadlock(oldErr) {
				t.Fatalf("the retry ended parked %q, %v (%v) and the old writer %v, want one of them aborted with a deadlock",
					first.result.Parked, first.err, first.result.Err, oldErr)
			}
			return false
		}
		if first.result.Parked != "" {
			t.Errorf("the retry parked the status as %s (%v), want it handed back", first.result.Parked, first.result.Err)
		}
		if again := retry(); again.err != nil || again.result.Parked != "" {
			t.Fatalf("the retry applied again: parked %q, %v", again.result.Parked, again.err)
		}
		if got := parkedCount(t, pool); got != "0" {
			t.Errorf("%s messages are parked, want none", got)
		}
		if got := rowText(t, pool, `select state from ci_commit_statuses where head_sha = $1 and context = $2`, a, name); got != "failure" {
			t.Errorf("A's %s is %s, want failure, the retry's", name, got)
		}
		return true
	})
}

// A replay that a deadlock with a writer of another build aborts leaves its rows parked as they
// were, for the next replay: the old writer inserts one suite; the replay of parked deliveries of
// two suites inserts the other and waits for the first; the old writer inserts the other. Postgres
// aborts one of them; the test runs again until it aborts the replay. Its rows stay parked as
// no_handler with no attempt counted; once the old writer commits, the next replay applies both.
func TestAReplayADeadlockWithAnotherBuildAbortsLeavesItsRowsForTheNextReplay(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	untilTheTestedSideIsAborted(t, func(t *testing.T, i int) bool {
		a := headSHA(140 + i)
		one, two := int64(9911+10*i), int64(9912+10*i)
		now := time.Now()
		suite := func(id int64, seq uint64) Raw { return rawOf(t, newTestSuite(id, a, 1, now).delivery(t, seq)) }
		applyCommitted(t, pool, NewRegistry(), suite(two, uint64(400+10*i)), suite(one, uint64(401+10*i)))
		old := beginOldWriter(t, pool, oldInsertsSuite, one, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch)
		replayer := NewReplayer(NewRegistry(CheckSuiteHandler()), nil)
		replayDone := make(chan error, 1)
		go func() {
			_, err := replayer.Batch(ctx, pool, time.Now())
			replayDone <- err
		}()
		testwait.Until(t, "the replay to wait for the old writer's suite", func() (string, bool) { return lockWaiters(t, pool) })
		oldDone := runOldWriter(ctx, old, oldInsertsSuite, two, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch)
		first := testwait.Receive(t, "the replay to end", replayDone)
		oldErr := testwait.Receive(t, "the old writer to end", oldDone)
		if !isDeadlock(first) {
			if !isDeadlock(oldErr) {
				t.Fatalf("the replay ended %v and the old writer %v, want one of them aborted with a deadlock", first, oldErr)
			}
			return false
		}
		if got := rowText(t, pool, `select string_agg(reason || ':' || attempts, ',' order by stream_seq) from ci_event_parked`); got != "no_handler:0,no_handler:0" {
			t.Errorf("after the aborted replay the parked rows are %s, want both no_handler with no attempt", got)
		}
		if _, err := replayer.Batch(ctx, pool, time.Now()); err != nil {
			t.Fatalf("the next replay: %v", err)
		}
		if got := parkedCount(t, pool); got != "0" {
			t.Errorf("%s messages are still parked, want none", got)
		}
		return true
	})
}
