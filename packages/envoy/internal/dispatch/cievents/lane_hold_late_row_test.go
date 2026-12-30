package cievents

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A run that a copy commits while a headless answer to the run's read is between finding its heads
// and applying is never changed by that answer without the run's head lock. The record lacks run
// 1701; a batch of a 404 to the run's read, whose envelope names no commit, finds no head to lock,
// takes its Lock step and stops. A copy of the run at head A then applies, or waits; another
// transaction takes A's hold lock; the answer's batch goes on and ends. While A's lock is still held,
// no row of run 1701 at A holds the 404, since the answer either waited for A or wrote before the
// run was at A. Once the lock is let go, the copy commits.
//
// Mutant (fails): the heads an answer's object names found before its object's writers are held
// off (the copy commits the run at A, and the answer marks it gone under no lock of A).
func TestARunCommittedBetweenAnAnswersHeadsAndItsApplyIsNotChangedWithoutItsHeadLock(t *testing.T) {
	t.Parallel()
	pool, ctx := testPool(t)
	a := headSHA(105)
	run := testRun{id: 1701, suite: 9701, sha: a, repo: testRepo}
	headless := rawOf(t, repairOf(t, contracts.RepairInput{
		Kind: contracts.GithubCheckRun, Repo: testRepo, ObjectID: run.id, Need: "4", Reason: contracts.RepairUnresolved,
		Boundary: 1, BoundaryEpoch: testEpoch, ReadAt: time.Now(), Status: 404, Phase: contracts.RepairPhaseObject,
	}, 10))
	paused, resume := make(chan struct{}), make(chan struct{})
	runs := CheckRunHandler()
	lock := runs.Lock
	runs.Lock = func(ctx context.Context, tx pgx.Tx, msgs []Message) error {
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
	answerDone := make(chan error, 1)
	go func() {
		answerDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
			_, err := ApplyBatch(ctx, tx, NewRegistry(runs), []Raw{headless})
			return err
		})
	}()
	testwait.Receive(t, "the answer's batch to take its Lock step and stop", paused)

	copyDone := make(chan error, 1)
	go func() {
		copyDone <- commitIn(ctx, pool, func(tx pgx.Tx) error {
			_, err := ApplyBatch(ctx, tx, NewRegistry(CheckRunHandler()), []Raw{rawOf(t, delivery(t, recorded(t, "completed", run, nil), 20))})
			return err
		})
	}()
	copied := false
	var copyErr error
	testwait.Until(t, "the copy to commit or to wait on a lock", func() (string, bool) {
		select {
		case copyErr = <-copyDone:
			copied = true
			return "committed", true
		default:
		}
		return lockWaiters(t, pool)
	})
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, headKeyLock, testRepo, a); err != nil {
		t.Fatal(err)
	}
	close(resume)
	answerReturned := false
	var answerErr error
	testwait.Until(t, "the answer's batch to end or to wait for A", func() (string, bool) {
		select {
		case answerErr = <-answerDone:
			answerReturned = true
			return "ended", true
		default:
		}
		if !copied {
			return "the copy waits and the answer runs", false
		}
		return lockWaitersAtLeast(t, pool, 1)
	})
	marked := rowText(t, pool, `select count(*)::text from ci_check_runs where check_run_id = $1 and head_sha = $2
		and (read_status = 404 or gone)`, run.id, a)
	if marked != "0" {
		t.Errorf("while another transaction holds A's hold lock, run 1701 at A holds the headless answer's 404 (%s rows; the copy committed first: %t)",
			marked, copied)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if !answerReturned {
		answerErr = testwait.Receive(t, "the answer's batch to end", answerDone)
	}
	if !copied {
		copyErr = testwait.Receive(t, "the copy to end", copyDone)
	}
	if answerErr != nil || copyErr != nil {
		t.Errorf("the answer's batch ended %v and the copy %v, want both committed", answerErr, copyErr)
	}
	if got := mustStored(t, pool, run.id); got.HeadSHA != a {
		t.Errorf("after both run 1701 is at %q, want %q", got.HeadSHA, a)
	}
}
