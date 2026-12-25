package cievents

import (
	"context"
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

// During a roll a CI writer of the build before, which takes none of this build's object locks (a
// transaction of the test's own here), can deadlock with this build's batch: the old writer inserts
// suite 9901, then this build's batch of suites 9902 and 9901 inserts 9902 and waits for 9901, then
// the old writer inserts 9902. Postgres aborts one of them, here this build's batch, which waited
// first. The batch fails as a whole and parks nothing; applied again once the old writer commits,
// as the intake hands a failed batch back for redelivery, it applies both suites.
func TestABatchADeadlockWithAnotherBuildAbortsIsHandedBackAndAppliedOnRedelivery(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	a := headSHA(108)
	now := time.Now()
	suite := func(id int64, seq uint64) Raw { return rawOf(t, newTestSuite(id, a, 1, now).delivery(t, seq)) }
	batch := []Raw{suite(9902, 20), suite(9901, 21)}
	oldDone := make(chan error, 1)
	old, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Rollback(context.Background()) }()
	if _, err := old.Exec(ctx, oldInsertsSuite, 9901, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch); err != nil {
		t.Fatal(err)
	}
	newDone := make(chan error, 1)
	go func() {
		newDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
			_, err := ApplyBatch(ctx, tx, NewRegistry(CheckSuiteHandler()), batch)
			return err
		})
	}()
	testwait.Until(t, "this build's batch to wait for the old writer's suite", func() (string, bool) { return lockWaiters(t, pool) })
	go func() {
		_, err := old.Exec(ctx, oldInsertsSuite, 9902, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch)
		if err == nil {
			err = old.Commit(ctx)
		}
		oldDone <- err
	}()
	first := testwait.Receive(t, "this build's batch to end", newDone)
	oldErr := testwait.Receive(t, "the old writer to end", oldDone)
	t.Logf("this build's batch: %v; the old writer: %v", first, oldErr)
	if first != nil {
		if err := commitIn(ctx, pool, func(tx pgx.Tx) error {
			_, err := ApplyBatch(ctx, tx, NewRegistry(CheckSuiteHandler()), batch)
			return err
		}); err != nil {
			t.Fatalf("the batch applied again: %v", err)
		}
	}
	if got := parkedCount(t, pool); got != "0" {
		t.Errorf("%s messages are parked, want none", got)
	}
	if got := rowText(t, pool, `select string_agg(status, ',' order by check_suite_id) from ci_check_suites where check_suite_id in (9901, 9902)`); got != "completed,completed" {
		t.Errorf("suites 9901 and 9902 are %s, want both as the batch's deliveries hold them, completed", got)
	}
}

// A message the intake applies alone, after its fifth delivery, that a deadlock with a writer of
// another build aborts is handed back, never parked as poison: the old writer holds A's hold row,
// this build's retry of a status of A that replaces one made before the activation locks the
// status's row and waits for the hold row, and the old writer then asks for the status's row.
// Postgres aborts the retry, which waited first. The retry parks nothing and answers the deadlock,
// so the intake hands the message back; applied again once the old writer commits, it applies.
//
// Mutant (fails): any error of a message applied alone parked as poison (the retry parks the
// status).
func TestARetryADeadlockWithAnotherBuildAbortsIsHandedBackNotParked(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	a := headSHA(109)
	statusAt(t, pool, a, "ci/x", 1090, laneActivatedAt.Add(-time.Hour), 2)
	replacing := rawOf(t, statusAnswer(t, a, "ci/x", []testStatus{{sha: a, context: "ci/x", state: "failure", id: 1091, created: time.Now()}},
		1, time.Now(), 10))
	old, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Rollback(context.Background()) }()
	if _, err := old.Exec(ctx, `insert into ci_lane_head_holds (generation, repo, head_sha, held_at, cause_kind, cause_delivery)
		values (1, lower($1), $2, now(), 'status', 'old-build-hold')`, testRepo, a); err != nil {
		t.Fatal(err)
	}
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
	oldDone := make(chan error, 1)
	go func() {
		_, err := old.Exec(ctx, `select 1 from ci_commit_statuses where lower(repo) = lower($1) and head_sha = $2 and context = 'ci/x'
			for update`, testRepo, a)
		if err == nil {
			err = old.Commit(ctx)
		}
		oldDone <- err
	}()
	first := testwait.Receive(t, "the retry to end", newDone)
	oldErr := testwait.Receive(t, "the old writer to end", oldDone)
	t.Logf("the retry: parked %q, %v (%v); the old writer: %v", first.result.Parked, first.err, first.result.Err, oldErr)
	if first.result.Parked != "" {
		t.Errorf("the retry parked the status as %s (%v), want it handed back", first.result.Parked, first.result.Err)
	}
	if first.err != nil {
		if again := retry(); again.err != nil || again.result.Parked != "" {
			t.Fatalf("the retry applied again: parked %q, %v", again.result.Parked, again.err)
		}
	}
	if got := parkedCount(t, pool); got != "0" {
		t.Errorf("%s messages are parked, want none", got)
	}
	if got := rowText(t, pool, `select state from ci_commit_statuses where head_sha = $1 and context = 'ci/x'`, a); got != "failure" {
		t.Errorf("A's ci/x is %s, want failure, the retry's", got)
	}
}

// A replay that a deadlock with a writer of another build aborts leaves its rows parked as they
// were, for the next replay: the old writer inserts suite 9911; the replay of parked deliveries of
// suites 9912 and 9911 inserts 9912 and waits for 9911; the old writer inserts 9912. Postgres aborts
// the replay, which waited first. Its rows stay parked as no_handler with no attempt counted; once
// the old writer commits, the next replay applies both.
func TestAReplayADeadlockWithAnotherBuildAbortsLeavesItsRowsForTheNextReplay(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	a := headSHA(110)
	now := time.Now()
	suite := func(id int64, seq uint64) Raw { return rawOf(t, newTestSuite(id, a, 1, now).delivery(t, seq)) }
	applyCommitted(t, pool, NewRegistry(), suite(9912, 20), suite(9911, 21))
	old, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = old.Rollback(context.Background()) }()
	if _, err := old.Exec(ctx, oldInsertsSuite, 9911, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch); err != nil {
		t.Fatal(err)
	}
	replayer := NewReplayer(NewRegistry(CheckSuiteHandler()), nil)
	replayDone := make(chan error, 1)
	go func() {
		_, err := replayer.Batch(ctx, pool, time.Now())
		replayDone <- err
	}()
	testwait.Until(t, "the replay to wait for the old writer's suite", func() (string, bool) { return lockWaiters(t, pool) })
	oldDone := make(chan error, 1)
	go func() {
		_, err := old.Exec(ctx, oldInsertsSuite, 9912, testRepoID, testRepo, a, testApp, testAppSlug, testStart, testEpoch)
		if err == nil {
			err = old.Commit(ctx)
		}
		oldDone <- err
	}()
	first := testwait.Receive(t, "the replay to end", replayDone)
	oldErr := testwait.Receive(t, "the old writer to end", oldDone)
	t.Logf("the replay: %v; the old writer: %v", first, oldErr)
	if first != nil {
		if got := rowText(t, pool, `select string_agg(reason || ':' || attempts, ',' order by stream_seq) from ci_event_parked`); got != "no_handler:0,no_handler:0" {
			t.Errorf("after the aborted replay the parked rows are %s, want both no_handler with no attempt", got)
		}
		if _, err := replayer.Batch(ctx, pool, time.Now()); err != nil {
			t.Fatalf("the next replay: %v", err)
		}
	}
	if got := parkedCount(t, pool); got != "0" {
		t.Errorf("%s messages are still parked, want none", got)
	}
}
