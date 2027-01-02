//go:build testhooks

package store

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAWriteThatRepeatsKeepsItsPlaceInLine(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name    string
		ctx     func(*testing.T) context.Context
		commits bool
	}{
		{name: "a request's step", ctx: turnRequestContext},
		{name: "a step of the server", ctx: turnBackground},
		{name: "a request's step whose attempt committed another write first", ctx: turnRequestContext, commits: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			process := newTurnProcess(t, database, "turn-repeat", defaultTurnLimits)
			overtaken := true
			ctx, release := KeepPlaceForRepeat(step.ctx(t), func() bool { return overtaken })
			if step.commits {
				requireTurnCommit(t, process.begin(ctx, "the attempt's other write", issues[1]))
			}
			attempt := process.begin(ctx, "the overtaken attempt", issues[0])
			waiter := process.start(turnRequestContext(t), "the writer behind it", lockEach(issues[0]))
			process.awaitCounts("one writer behind the attempt", turnCounts{inMemory: 1, working: 1})
			for range 2 {
				if err := attempt.Rollback(ctx); err != nil && err != pgx.ErrTxClosed {
					t.Fatalf("roll the attempt back: %v", err)
				}
			}
			process.awaitCounts("the attempt's place and the writer behind it", turnCounts{inMemory: 1, kept: 1})
			repeat := process.begin(ctx, "the repeat", issues[0])
			process.awaitCounts("the repeat at work before the writer behind it", turnCounts{inMemory: 1, working: 1})
			select {
			case got := <-waiter:
				t.Fatalf("%s got its turn before the repeat ended (%v)", got.what, got.err)
			default:
			}
			overtaken = false
			requireTurnCommit(t, repeat)
			requireTurnCommit(t, process.granted(waiter, "the writer behind it"))
			release()
			process.requireNobodyLeft()
		})
	}
}

func TestAnEditThatRepeatsKeepsItsPlaceAndLoadsAgain(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-repeat-load", defaultTurnLimits)
	overtaken := true
	ctx, release := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return overtaken })
	first, second := newParkedLoad(issues[0]), newParkedLoad(issues[0])
	first.finish()
	t.Cleanup(second.finish)
	attempt := process.granted(process.startLoading(ctx, "the overtaken edit", first.TurnLoad, lockEach(issues[0])), "the overtaken edit")
	next := process.startLoading(turnRequestContext(t), "the next edit", second.TurnLoad, lockEach(issues[0]))
	process.awaitCounts("the next edit behind the attempt", turnCounts{inMemory: 1, working: 1})
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatalf("roll the attempt back: %v", err)
	}
	process.awaitCounts("the attempt's place and the next edit", turnCounts{inMemory: 1, kept: 1})
	repeat := process.granted(process.startLoading(ctx, "the repeat", first.TurnLoad, lockEach(issues[0])), "the repeat")
	process.awaitCounts("the repeat at work before the next edit", turnCounts{inMemory: 1, working: 1})
	first.requireLoads(t, "the edit, over its attempt and its repeat,", 2)
	second.requireLoads(t, "the next edit, before the end of the repeat's turn,", 0)
	overtaken = false
	requireTurnCommit(t, repeat)
	testwait.Receive(t, "the next edit to load", second.reached)
	second.finish()
	requireTurnCommit(t, process.granted(next, "the next edit"))
	release()
	process.requireNobodyLeft()
}

func TestAWriterPassesARepeatOnlyWhileItsDocumentLoads(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-repeat-pass", defaultTurnLimits)
	overtaken := true
	ctx, release := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return overtaken })
	first, again := newParkedLoad(issues[0]), newParkedLoad(issues[0])
	first.finish()
	t.Cleanup(again.finish)
	attempt := process.granted(process.startLoading(ctx, "the overtaken edit", first.TurnLoad, claimDocuments(issues[0], first.Key, "another")), "the overtaken edit")
	comment := process.start(turnRequestContext(t), "a comment", lockEach(issues[0]))
	process.awaitCounts("the comment behind the attempt", turnCounts{inMemory: 1, working: 1})
	edit := process.start(turnRequestContext(t), "an edit of the other document", claimDocuments(issues[0], "another"))
	process.awaitCounts("the edit behind the attempt", turnCounts{inMemory: 2, working: 1})
	if err := attempt.Rollback(ctx); err != nil {
		t.Fatalf("roll the attempt back: %v", err)
	}
	process.awaitCounts("the attempt's place and the writers behind it", turnCounts{inMemory: 2, kept: 1})

	repeated := process.startLoading(ctx, "the repeat", again.TurnLoad, claimDocuments(issues[0], again.Key))
	testwait.Receive(t, "the repeat to load", again.reached)
	passed := process.granted(comment, "the comment while the repeat loads")
	process.awaitCounts("the edit behind the place", turnCounts{inMemory: 1, loading: 1, working: 1, kept: 1})
	again.finish()
	process.awaitCounts("the loaded repeat behind the comment", turnCounts{inMemory: 2, working: 1, kept: 1})
	requireTurnCommit(t, passed)
	repeat := process.granted(repeated, "the repeat before the edit")
	process.awaitCounts("the edit behind the repeat", turnCounts{inMemory: 1, working: 1})
	overtaken = false
	requireTurnCommit(t, repeat)
	requireTurnCommit(t, process.granted(edit, "the edit of the other document"))
	release()
	process.requireNobodyLeft()
}

func TestAStepThatRepeatsNoMoreLeavesItsPlace(t *testing.T) {
	t.Parallel()
	for _, step := range []struct {
		name  string
		again bool
	}{
		{name: "a write rolled back without a repeat"},
		{name: "a step that ends in place of its repeat", again: true},
	} {
		t.Run(step.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(1)
			process := newTurnProcess(t, database, "turn-no-repeat", defaultTurnLimits)
			ctx, release := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return step.again })
			attempt := process.begin(ctx, "the attempt", issues[0])
			waiter := process.start(turnRequestContext(t), "the writer behind it", lockEach(issues[0]))
			process.awaitCounts("one writer behind the attempt", turnCounts{inMemory: 1, working: 1})
			if err := attempt.Rollback(ctx); err != nil {
				t.Fatalf("roll the attempt back: %v", err)
			}
			if step.again {
				process.awaitCounts("the attempt's place and the writer behind it", turnCounts{inMemory: 1, kept: 1})
				release()
			}
			requireTurnCommit(t, process.granted(waiter, "the writer behind it"))
			release()
			process.requireNobodyLeft()
		})
	}
}

func (p *turnProcess) leavePlaceOfAnOvertakenAttempt(ctx context.Context, owners ...Owner) {
	p.t.Helper()
	if err := p.begin(ctx, "the overtaken attempt", owners...).Rollback(ctx); err != nil {
		p.t.Fatalf("roll the attempt back: %v", err)
	}
	p.awaitCounts("the attempt's place", turnCounts{kept: 1})
}

func TestARepeatThatFindsARowBusyStillGoesBeforeTheWriterBehindItsPlace(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	if _, err := database.Pool.Exec(t.Context(), `create table repeat_rows as select 1 as id`); err != nil {
		t.Fatal(err)
	}
	process := newTurnProcess(t, database, "turn-repeat-row", defaultTurnLimits)
	overtaken := true
	ctx, release := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return overtaken })
	process.leavePlaceOfAnOvertakenAttempt(ctx, issues[0])
	waiter := process.start(turnRequestContext(t), "the writer behind the place", lockEach(issues[0]))
	process.awaitCounts("the place and the writer behind it", turnCounts{inMemory: 1, kept: 1})
	lockRow := func(ctx context.Context, tx pgx.Tx) error {
		_, err := LockRows(ctx, tx, `select id from repeat_rows for update`)
		return err
	}
	releaseRow := holdLockedOutside(t, database, lockRow)
	var tries atomic.Int64
	started := process.start(ctx, "the repeat", func(ctx context.Context, tx pgx.Tx) error {
		tries.Add(1)
		return errors.Join(LockOwner(ctx, tx, issues[0]), lockRow(ctx, tx))
	})
	testwait.Eventually(t, "the repeat to try twice", func() bool { return tries.Load() >= 2 })
	releaseRow()
	repeat := process.granted(started, "the repeat whose row is free")
	process.awaitCounts("the repeat at work before the writer behind its place", turnCounts{inMemory: 1, working: 1})
	overtaken = false
	requireTurnCommit(t, repeat)
	requireTurnCommit(t, process.granted(waiter, "the writer behind the place"))
	release()
	process.requireNobodyLeft()
}

func TestAStepBehindAKeptPlaceHoldsUpNoWriteOfItsOtherLock(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, time.Hour
	process := newTurnProcess(t, database, "turn-repeat-step", limits)
	overtaken := true
	ctx, release := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return overtaken })
	process.leavePlaceOfAnOvertakenAttempt(ctx, issues[0])
	pull := advisorystore.LockPullRequestLinkRead("acme/widgets", 7010)
	step := process.startStep(turnBackground(t), stepOfPullRequest(pull, issues[0]))
	process.awaitCounts("the step behind the place", turnCounts{inMemory: 1, kept: 1})
	requireTurnCommit(t, process.granted(process.startLocking(t, pull), "a write that needs the step's other lock alone"))
	process.awaitCounts("the step still behind the place", turnCounts{inMemory: 1, kept: 1})
	repeat := process.begin(ctx, "the repeat", issues[0])
	process.awaitCounts("the repeat at work before the step", turnCounts{inMemory: 1, working: 1})
	overtaken = false
	requireTurnCommit(t, repeat)
	requireStep(t, "the step", step)
	release()
	process.requireNobodyLeft()
}

func TestAStepOfTheServerTakesTheKeptPlaceOfItsCallerOutOfTheLine(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.GiveWay = -1
	process := newTurnProcess(t, database, "turn-repeat-own-step", limits)
	ctx, release := KeepPlaceForRepeat(turnBackground(t), func() bool { return true })
	process.leavePlaceOfAnOvertakenAttempt(ctx, issues[0])
	err := testwait.Receive(t, "the step that the overtaken step starts to end", process.startStep(ctx, BackgroundStep{
		Name: "role-copies", Opening: lockAtMost(issues),
		Work: func(context.Context, pgx.Tx) error { return errStepWork },
	}))
	if !errors.Is(err, errStepWork) {
		t.Fatalf("the step = %v, want %v", err, errStepWork)
	}
	process.awaitCounts("no place of the failed step", turnCounts{})
	release()
	process.requireNobodyLeft()
}

func TestTheCheckBeforeAWriteRunsOnceForAllAttemptsThatKeepTheirPlace(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	if _, err := database.Pool.Exec(t.Context(), `create table repeat_writes (attempt integer)`); err != nil {
		t.Fatal(err)
	}
	process := newTurnProcess(t, database, "turn-repeat-check", defaultTurnLimits)
	checks, committed := 0, 0
	checked := WithBeforeWrite(turnRequestContext(t), func(context.Context) (func(), error) {
		checks++
		return func() { committed++ }, nil
	}, nil)
	overtaken := true
	ctx, release := KeepPlaceForRepeat(checked, func() bool { return overtaken })
	write := func(what string) pgx.Tx {
		tx := process.begin(ctx, what, issues[0])
		if _, err := tx.Exec(ctx, `insert into repeat_writes values (1)`); err != nil {
			t.Fatalf("write in %s: %v", what, err)
		}
		return tx
	}
	for _, attempt := range []string{"the first attempt", "the second attempt"} {
		if err := write(attempt).Rollback(ctx); err != nil {
			t.Fatalf("roll %s back: %v", attempt, err)
		}
	}
	overtaken = false
	requireTurnCommit(t, write("the attempt that stands"))
	if checks != 1 || committed != 1 {
		t.Errorf("the check before the write ran %d times and heard of %d commits over three attempts, want 1 and 1", checks, committed)
	}
	requireTurnCommit(t, write("the step's next write"))
	if checks != 2 || committed != 2 {
		t.Errorf("the check ran %d times and heard of %d commits after the next write, want 2 and 2", checks, committed)
	}
	release()
	process.requireNobodyLeft()
}

func TestARepeatWhoseContextEndsWhileItWaitsLeavesItsPlaceToItsStep(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "turn-repeat-ended", defaultTurnLimits)
	ctx, release := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return true })
	process.leavePlaceOfAnOvertakenAttempt(ctx, issues[0])
	releaseIssue := holdOutside(t, database, issues[0])
	ended, end := context.WithCancel(ctx)
	repeat := process.start(ended, "the repeat", lockEach(issues[0]))
	process.awaitCounts("the repeat in line before its place", turnCounts{inLine: 1, kept: 1})
	waiter := process.start(turnRequestContext(t), "the writer behind the place", lockEach(issues[0]))
	process.awaitCounts("the writer behind both", turnCounts{inMemory: 1, inLine: 1, kept: 1})
	end()
	if got := testwait.Receive(t, "the repeat to end", repeat); !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the repeat whose context ended = %v, want %v", got.err, context.Canceled)
	}
	process.awaitCounts("the place without its repeat", turnCounts{inMemory: 1, kept: 1})
	release()
	process.awaitCounts("the writer in line once the step ended", turnCounts{inLine: 1})
	releaseIssue()
	requireTurnCommit(t, process.granted(waiter, "the writer behind the place"))
	process.requireNobodyLeft()
}
