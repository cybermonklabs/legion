package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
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
			process.awaitCounts("the attempt's place and the writer behind it", turnCounts{inMemory: 2})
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
				process.awaitCounts("the attempt's place and the writer behind it", turnCounts{inMemory: 2})
				release()
			}
			requireTurnCommit(t, process.granted(waiter, "the writer behind it"))
			release()
			process.requireNobodyLeft()
		})
	}
}
