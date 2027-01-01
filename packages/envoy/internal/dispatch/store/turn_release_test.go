package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func releasingAfter(release time.Duration) TurnLimits {
	limits := defaultTurnLimits
	limits.Release = release
	return limits
}

func TestAWriteThatHasWaitedLongHoldsUpNoWriteOfSomethingFree(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		release time.Duration
	}{{"before its time", time.Hour}, {"after its time", time.Second}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			free, stuck := issues[0], issues[1]
			process := newTurnProcess(t, database, "turn-release", releasingAfter(test.release))
			other := newTurnProcess(t, database, "turn-release-2", releasingAfter(test.release))
			release := holdOutside(t, database, stuck)
			write := process.start(turnRequestContext(t), "the write", lockEach(free, stuck))
			process.awaitCounts("the write in line for the stuck issue", turnCounts{inLine: 1})
			later := process.start(turnRequestContext(t), "a later write of the free issue", lockEach(free))
			elsewhere := other.start(turnRequestContext(t), "one of another process", lockEach(free))
			if test.release == time.Hour {
				process.awaitCounts("the later write behind it", turnCounts{inLine: 1, inMemory: 1})
				other.awaitCounts("the write of the other process behind it", turnCounts{inLine: 1})
				release()
				requireTurnCommit(t, process.granted(write, "the write"))
			}
			requireTurnCommit(t, process.granted(later, "a later write of the free issue"))
			requireTurnCommit(t, other.granted(elsewhere, "one of another process"))
			if test.release != time.Hour {
				process.awaitCounts("the write in line for the stuck issue alone", turnCounts{inLine: 1})
				release()
				requireTurnCommit(t, process.granted(write, "the write"))
			}
			process.requireNobodyLeft()
			other.requireNobodyLeft()
		})
	}
}

func TestAWriteThatHasWaitedLongForALockAloneLetsThoseWhoShareItPass(t *testing.T) {
	t.Parallel()
	const key = "hashtextextended('turn-release:' || $1, 0)"
	share := func(ctx context.Context, tx pgx.Tx) error {
		return LockAdvisoriesShared(ctx, tx, key, []string{"one"})
	}
	for _, test := range []struct {
		name   string
		inside bool
	}{{"shared in its own process", true}, {"shared in another process", false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			process := newTurnProcess(t, database, "turn-alone", releasingAfter(time.Second))
			other := newTurnProcess(t, database, "turn-alone-2", releasingAfter(time.Second))
			holds := other
			if test.inside {
				holds = process
			}
			holder := holds.granted(holds.start(turnRequestContext(t), "the one that shares it", share), "the one that shares it")
			alone := process.start(turnRequestContext(t), "the write that needs it alone", func(ctx context.Context, tx pgx.Tx) error {
				return LockAdvisories(ctx, tx, key, []string{"one"})
			})
			testwait.Eventually(t, "the write that needs it alone to wait", func() bool {
				counts := process.counts()
				return counts.inMemory+counts.inLine == 1
			})
			for _, later := range []*turnProcess{process, other} {
				requireTurnCommit(t, later.granted(later.start(turnRequestContext(t), "a later one that shares it", share), "a later one that shares it, in "+later.name))
			}
			if len(alone) != 0 {
				t.Error("the write that needs the lock alone had its turn while another one shared it")
			}
			requireTurnCommit(t, holder)
			requireTurnCommit(t, process.granted(alone, "the write that needs it alone"))
			process.requireNobodyLeft()
			other.requireNobodyLeft()
		})
	}
}

func TestAWriteThatGaveItsOtherLocksBackGoesBeforeALaterOneOfItsBusyIssue(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	process := newTurnProcess(t, database, "turn-release-order", releasingAfter(time.Millisecond))
	release := holdOutside(t, database, issues[1])
	write := process.start(turnRequestContext(t), "the write", lockEach(issues...))
	process.awaitCounts("the write in line", turnCounts{inLine: 1})
	requireTurnCommit(t, process.begin(turnRequestContext(t), "a write of the issue that it gave back", issues[0]))
	later := process.start(turnRequestContext(t), "the later write", lockEach(issues[1]))
	process.awaitCounts("the later write behind it", turnCounts{inLine: 1, inMemory: 1})
	release()
	select {
	case got := <-write:
		if got.err != nil {
			t.Fatal(got.err)
		}
		requireTurnCommit(t, got.tx)
	case got := <-later:
		t.Fatalf("the later write went first (%v)", errors.Join(got.err, got.tx.Commit(context.Background())))
	}
	requireTurnCommit(t, process.granted(later, "the later write"))
	process.requireNobodyLeft()
}
