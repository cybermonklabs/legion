//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

var quickTurns = TurnLimits{
	Wait: 10 * time.Second, Requests: 32, Places: 8,
	GiveWay: 300 * time.Millisecond, Round: 600 * time.Millisecond, Partial: 200 * time.Millisecond, Hold: 5 * time.Second,
}

func lockAtMost(owners []Owner) func(context.Context, pgx.Tx, int) error {
	return func(ctx context.Context, tx pgx.Tx, most int) error {
		if most > 0 && most < len(owners) {
			return LockOwners(ctx, tx, owners[:most]...)
		}
		return LockOwners(ctx, tx, owners...)
	}
}

var errStepWork = errors.New("the step's own work failed")

func noWork(context.Context, pgx.Tx) error { return nil }

func (p *turnProcess) startStep(ctx context.Context, step BackgroundStep) <-chan error {
	done := make(chan error, 1)
	go func() { done <- p.pool.InBackground(ctx, step) }()
	return done
}

func (p *turnProcess) writesWhere(is func(write *turn) bool) int {
	p.pool.turns.mu.Lock()
	defer p.pool.turns.mu.Unlock()
	writes := map[*turn]bool{}
	for _, turns := range p.pool.turns.byLock {
		for _, turn := range turns {
			if turn.request != nil && is(turn) {
				writes[turn] = true
			}
		}
	}
	return len(writes)
}

func requireStep(t *testing.T, what string, done <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, what+" to end", done); err != nil {
		t.Errorf("%s: %v", what, err)
	}
}

func (p *turnProcess) hasStepWithNumber() bool {
	p.pool.turns.mu.Lock()
	defer p.pool.turns.mu.Unlock()
	for _, turns := range p.pool.turns.byLock {
		for _, turn := range turns {
			if turn.request == nil && turn.number != stepWithoutNumber && turn.state != turnWorking {
				return true
			}
		}
	}
	return false
}

func TestAStepThatTheCountsCannotNameIsRefused(t *testing.T) {
	t.Parallel()
	process := newTurnProcess(t, openTestStore(t), "step-unnamed", quickTurns)
	err := process.pool.InBackground(turnBackground(t), BackgroundStep{
		Name: "no-such-step",
		Opening: func(context.Context, pgx.Tx, int) error {
			t.Error("the opening of a step without a known name ran")
			return nil
		},
		Work: noWork,
	})
	if err == nil || !strings.Contains(err.Error(), "no-such-step") {
		t.Errorf("a step without a known name got %v, want an error that names it", err)
	}
}

func TestAStepGivesWayToEachWriteAndThenKeepsItsPlace(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.GiveWay, limits.Round = time.Second, 2*time.Second
	process := newTurnProcess(t, database, "step-gives-way", limits)
	holder := process.begin(turnRequestContext(t), "the holder", issues[0])
	step := process.startStep(turnBackground(t), BackgroundStep{Name: "role-copies", Opening: lockAtMost(issues), Work: noWork})
	process.awaitCounts("the step in memory", turnCounts{inMemory: 1, working: 1})
	early := process.start(turnRequestContext(t), "a write that comes after the step", lockEach(issues[0]))
	process.awaitCounts("the write behind the holder too", turnCounts{inMemory: 2, working: 1})
	requireTurnCommit(t, holder)
	passed := process.granted(early, "the write that comes after the step")
	testwait.Eventually(t, "the step to take its place", process.hasStepWithNumber)
	late := process.start(turnRequestContext(t), "a write behind the step's place", lockEach(issues[0]))
	process.awaitCounts("the last write behind the step", turnCounts{inMemory: 2, working: 1})
	requireTurnCommit(t, passed)
	requireStep(t, "the step", step)
	requireTurnCommit(t, process.granted(late, "the write behind the step's place"))
	process.requireNobodyLeft()
}

func TestTheStepsOfAPassLetTheWritesGoFirstForOneTime(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name     string
		firstTry time.Duration
		owners   int
	}{
		{"the first step waits for its turn", 0, 1},
		{"the first try takes the whole time to give way", quickTurns.GiveWay, 1},
		{"the first try of several owners takes a whole round", quickTurns.Round, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(3*test.owners)
			process := newTurnProcess(t, database, "step-pass", quickTurns)
			pass := WithBackgroundPass(turnBackground(t))
			var tries atomic.Int32
			for index := range 3 {
				owners := issues[index*test.owners:][:test.owners]
				holder := process.begin(turnRequestContext(t), "the holder", owners[0])
				lock := lockAtMost(owners)
				step := process.startStep(WithBackgroundPass(pass), BackgroundStep{
					Name: "role-copies",
					Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
						if tries.Add(1) == 1 {
							time.Sleep(test.firstTry)
						}
						return lock(ctx, tx, most)
					},
					Work: noWork,
				})
				if test.owners > 1 {
					testwait.Eventually(t, "the step to begin again with fewer owners", func() bool { return tries.Load() > 1 })
				}
				process.awaitCounts("the step in memory", turnCounts{inMemory: 1, working: 1})
				if index == 0 && test.owners == 1 {
					testwait.Eventually(t, "the first step to take its place", process.hasStepWithNumber)
				} else if !process.hasStepWithNumber() {
					t.Errorf("step %d of the pass lets the writes go first again", index+1)
				}
				requireTurnCommit(t, holder)
				requireStep(t, fmt.Sprintf("step %d", index+1), step)
			}
			process.requireNobodyLeft()
		})
	}
}

func TestAStepOfManyOwnersEndsWhileRequestsKeepComing(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		opening func(owners []Owner) func(context.Context, pgx.Tx, int) error
	}{
		{"with fewer owners, down to the busy one", lockAtMost},
		{"with all its owners each time", func(owners []Owner) func(context.Context, pgx.Tx, int) error {
			return func(ctx context.Context, tx pgx.Tx, _ int) error { return LockOwners(ctx, tx, owners...) }
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			const owners = 50
			database, issues := openTestStore(t), turnIssues(owners)
			process := newTurnProcess(t, database, "step-many", quickTurns)
			release := holdOutside(t, database, issues[0])
			ctx, stop := context.WithCancel(turnBackground(t))
			defer stop()
			var stored atomic.Int64
			var writers sync.WaitGroup
			for index := range 6 {
				writers.Go(func() {
					own := poolguard.ForConcurrentWorker(ctx)
					for at := index; ctx.Err() == nil; at += 6 {
						tx, err := process.pool.BeginInTurn(WithTurnRequest(own), lockEach(issues[1+at%(owners-1)]))
						if err == nil {
							err = tx.Commit(context.Background())
						}
						if err != nil && ctx.Err() == nil {
							t.Errorf("a request to a free issue: %v", err)
							return
						}
						stored.Add(1)
					}
				})
			}
			lock := test.opening(issues)
			asked := make(chan int, 10_000)
			done := process.startStep(turnBackground(t), BackgroundStep{
				Name: "deploy-fan-out",
				Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
					asked <- most
					return lock(ctx, tx, most)
				},
				Work: noWork,
			})
			before := owners
			for before > 1 {
				most := testwait.Receive(t, "the step to ask for one owner in the end", asked)
				if most != 0 && most != before && most != max(1, before/2) {
					t.Fatalf("the step may lock %d owners after %d, want half as many", most, before)
				}
				if most != 0 {
					before = most
				}
			}
			select {
			case err := <-done:
				t.Fatalf("the step ended while one of its owners was busy: %v", err)
			default:
			}
			since := stored.Load()
			testwait.Eventually(t, "requests to be stored beside the step", func() bool { return stored.Load() > since+60 })
			release()
			requireStep(t, "the step of 50 issues", done)
			stop()
			testwait.Returns(t, "the requests to end", writers.Wait)
			process.requireNobodyLeft()
		})
	}
}

func TestAStepOfTwoLocksThatNeedsBothGetsThemWhileWritesKeepComing(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "step-both", quickTurns)
	ctx, stop := context.WithCancel(turnBackground(t))
	defer stop()
	var writers sync.WaitGroup
	for range 3 {
		writers.Go(func() {
			own := poolguard.ForConcurrentWorker(ctx)
			for ctx.Err() == nil {
				tx, err := process.pool.BeginInTurn(own, lockEach(issues[0]))
				if err != nil {
					if ctx.Err() == nil {
						t.Errorf("a write: %v", err)
					}
					return
				}
				if _, err := tx.Exec(context.Background(), `select pg_sleep(0.05)`); err != nil {
					t.Errorf("an edit: %v", err)
				}
				_ = tx.Commit(context.Background())
			}
		})
	}
	pull := AdvisoryLock{Key: "hashtext('pull-request:' || $1)", Arg: "7002"}
	releasePull := holdAdvisoryOutside(t, database, pull)
	done := process.startStep(turnBackground(t), BackgroundStep{
		Name: "pull-request-heads",
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := LockAdvisory(ctx, tx, pull); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issues[0])
		},
		Work: noWork,
	})
	testwait.Eventually(t, "the step to take its place", process.hasStepWithNumber)
	releasePull()
	requireStep(t, "the step of a pull request and its issue", done)
	stop()
	testwait.Returns(t, "the writes to end", writers.Wait)
	process.requireNobodyLeft()
}

func TestAStepThatWaitsWithSomeOfItsLocksGivesThemBack(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.Round = time.Hour
	process := newTurnProcess(t, database, "step-partial", limits)
	other := newTurnProcess(t, database, "step-partial-other", limits)
	pull := AdvisoryLock{Key: "hashtext('pull-request:' || $1)", Arg: "7002"}
	release := holdOutside(t, database, issues...)
	done := process.startStep(turnBackground(t), BackgroundStep{
		Name: "pull-request-heads", GiveWay: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := LockAdvisory(ctx, tx, pull); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issues[0])
		},
		Work: noWork,
	})
	process.awaitCounts("the step in line for the busy issue, with the pull request's lock", turnCounts{inLine: 1})
	free := other.start(turnBackground(t), "a write that needs the pull request's lock alone", func(ctx context.Context, tx pgx.Tx) error {
		return LockAdvisory(ctx, tx, pull)
	})
	requireTurnCommit(t, other.granted(free, "a write that needs the pull request's lock alone"))
	release()
	requireStep(t, "the step of a pull request and its issue", done)
	process.requireNobodyLeft()
}

type stepSight struct {
	mu   sync.Mutex
	sent []string
}

func (s *stepSight) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.note(data.Args)
	return ctx
}

func (*stepSight) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *stepSight) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		s.note(queued.Arguments)
	}
	return ctx
}

func (*stepSight) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*stepSight) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *stepSight) note(args []any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, fmt.Sprint(args...))
}

func (s *stepSight) triesBefore(starts, waits string, wanted, held Owner) (tries int, sent bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	waiting := false
	for _, args := range s.sent[slices.Index(s.sent, starts):] {
		switch {
		case args == waits:
			waiting = true
		case !strings.Contains(args, wanted.LockKey()):
		case !strings.Contains(args, held.LockKey()):
			return tries, true
		case waiting:
			tries++
		}
	}
	return tries, false
}

func (s *stepSight) timesAsked(mark string, owners ...Owner) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	asked := 0
	for _, args := range s.sent[slices.Index(s.sent, mark):] {
		if !slices.ContainsFunc(owners, func(owner Owner) bool { return !strings.Contains(args, owner.LockKey()) }) {
			asked++
		}
	}
	return asked
}

func TestAStepThatGivesItsLocksBackLetsEachWaitingWriteGoFirst(t *testing.T) {
	t.Parallel()
	limits := quickTurns
	limits.GiveWay = -1
	oneRound := limits
	oneRound.Round = time.Hour
	withAll := func(owners []Owner) func(context.Context, pgx.Tx, int) error {
		return func(ctx context.Context, tx pgx.Tx, _ int) error { return LockOwners(ctx, tx, owners...) }
	}
	for _, test := range []struct {
		name    string
		limits  TurnLimits
		opening func([]Owner) func(context.Context, pgx.Tx, int) error
	}{
		{"in one round", oneRound, withAll},
		{"in rounds of fewer owners", limits, lockAtMost},
		{"in rounds of all its owners", limits, withAll},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(4)
			held, free, queued := issues[0], issues[1], issues[2]
			sight := &stepSight{}
			process := newTracedTurnProcess(t, database, "step-yields", test.limits, sight)
			other := newTurnProcess(t, database, "step-yields-other", test.limits)
			release := holdOutside(t, database, held)
			done := process.startStep(turnBackground(t), BackgroundStep{Name: "deploy-fan-out", Opening: test.opening(issues), Work: noWork})
			process.awaitCounts("the step in line for the held issue", turnCounts{inLine: 1})
			for at := range 6 {
				there := other.start(turnRequestContext(t), "a write of another process", lockEach(queued))
				starts, waits := fmt.Sprintf("write %d starts", at), fmt.Sprintf("write %d waits", at)
				sight.note([]any{starts})
				here := process.start(turnRequestContext(t), "a write of the step's process", lockEach(free))
				testwait.Eventually(t, "the write to wait behind the step or to have its turn", func() bool {
					counts := process.counts()
					return counts.working == 1 || counts.inMemory+counts.inLine == 2
				})
				sight.note([]any{waits})
				requireTurnCommit(t, process.granted(here, "a write of the step's process while the held issue is busy"))
				requireTurnCommit(t, other.granted(there, "a write of another process while the held issue is busy"))
				if tries, sent := sight.triesBefore(starts, waits, free, held); !sent {
					t.Errorf("write %d: its own statement is not among those that its process sent", at)
				} else if tries > 1 {
					t.Errorf("write %d: the step took its issue %d more times before it, want once at most", at, tries)
				}
			}
			release()
			requireStep(t, "the step", done)
			process.requireNobodyLeft()
		})
	}
}

func TestAStepKeepsItsPlaceBeforeAWriteThatNeedsTheHeldIssueToo(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	held, free := issues[0], issues[1]
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, time.Hour
	sight := &stepSight{}
	process := newTracedTurnProcess(t, database, "step-place", limits, sight)
	release := holdOutside(t, database, held)
	turns := make(chan string, 2)
	done := process.startStep(turnBackground(t), BackgroundStep{
		Name:    "deploy-fan-out",
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error { return LockOwners(ctx, tx, issues...) },
		Work:    func(context.Context, pgx.Tx) error { turns <- "the step"; return nil },
	})
	process.awaitCounts("the step in line for the held issue", turnCounts{inLine: 1})
	granted := make(chan turnWriteResult, 1)
	behind := process.start(turnRequestContext(t), "a write that needs the held issue too", lockEach(free, held))
	go func() {
		got := <-behind
		turns <- "the write"
		granted <- got
	}()
	testwait.Eventually(t, "the write to wait for both issues", func() bool {
		return process.writesWhere(func(write *turn) bool { return len(write.known) == 2 }) == 1
	})
	const mark = "the write waits"
	sight.note([]any{mark})
	testwait.Eventually(t, "the step to give its locks back while the write waits, or the write to stand in line", func() bool {
		return sight.timesAsked(mark, free, held) >= 6 || process.writesWhere(func(write *turn) bool { return write.state == turnInLine }) > 0
	})
	release()
	if first := testwait.Receive(t, "the first turn after the held issue is free", turns); first != "the step" {
		t.Errorf("%s had the first turn, want the step, which came first", first)
	}
	requireTurnCommit(t, process.granted(granted, "the write that needs the held issue too"))
	requireStep(t, "the step", done)
	process.requireNobodyLeft()
}

func TestAStepBehindAWriteOfItsProcessHoldsUpNoOtherWrite(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, time.Hour
	process := newTurnProcess(t, database, "step-behind", limits)
	holder := process.begin(turnRequestContext(t), "the write that keeps the issue", issues[0])
	pull := AdvisoryLock{Key: "hashtext('pull-request:' || $1)", Arg: "7002"}
	done := process.startStep(turnBackground(t), stepOfPullRequest(pull, issues[0]))
	process.awaitCounts("the step in memory", turnCounts{inMemory: 1, working: 1})
	for range 2 {
		requireTurnCommit(t, process.granted(process.startLocking(t, pull), "a write that needs the pull request's lock alone"))
	}
	requireTurnCommit(t, holder)
	requireStep(t, "the step of a pull request and its issue", done)
	process.requireNobodyLeft()
}

func stepOfPullRequest(pull AdvisoryLock, issue Owner) BackgroundStep {
	return BackgroundStep{
		Name: "pull-request-heads",
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := LockAdvisory(ctx, tx, pull); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issue)
		},
		Work: noWork,
	}
}

func (p *turnProcess) startLocking(t *testing.T, lock AdvisoryLock) <-chan turnWriteResult {
	return p.start(turnBackground(t), "a write that needs "+lock.Arg+" alone", func(ctx context.Context, tx pgx.Tx) error {
		return LockAdvisory(ctx, tx, lock)
	})
}

func TestAStepThatHasWaitedOneRoundGoesBeforeNewWritesOfItsFreeLock(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, 50*time.Millisecond
	process := newTurnProcess(t, database, "step-old", limits)
	holder := process.begin(turnRequestContext(t), "the write that keeps the issue", issues[0])
	pull := AdvisoryLock{Key: "hashtext('pull-request:' || $1)", Arg: "7003"}
	done := process.startStep(turnBackground(t), stepOfPullRequest(pull, issues[0]))
	testwait.Eventually(t, "the step, with one owner left, to have waited a round", func() bool {
		process.pool.turns.mu.Lock()
		defer process.pool.turns.mu.Unlock()
		return slices.ContainsFunc(process.pool.turns.turns, func(turn *turn) bool { return turn.step && turn.waitedRound })
	})
	free := process.startLocking(t, pull)
	process.awaitCounts("the write behind the step", turnCounts{inMemory: 2, working: 1})
	requireTurnCommit(t, holder)
	requireStep(t, "the step of a pull request and its issue", done)
	requireTurnCommit(t, process.granted(free, "the write of the pull request's lock"))
	process.requireNobodyLeft()
}

func TestAStepOfOneIssueAndItsDocumentKeepsItsPlacePastARound(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, 300*time.Millisecond
	process := newTurnProcess(t, database, "step-document", limits)
	opening := claimDocuments(issues[0], "one-document")
	checking := process.granted(process.start(turnRequestContext(t), "the write that checks", opening), "the write that checks")
	release := HoldTurn(checking)
	requireTurnCommit(t, checking)
	LeaveOwners(checking)
	went := make(chan string, 2)
	done := process.startStep(turnBackground(t), BackgroundStep{
		Name:    "issue-ask-repair",
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error { return opening(ctx, tx) },
		Work:    func(context.Context, pgx.Tx) error { went <- "the step"; return nil },
	})
	process.awaitCounts("the step behind the check", turnCounts{inMemory: 1, working: 1})
	queue := process.pool.turns
	queue.mu.Lock()
	came := queue.turns[slices.IndexFunc(queue.turns, func(turn *turn) bool { return turn.step })]
	queue.mu.Unlock()
	late := process.start(turnRequestContext(t), "the later write", opening)
	process.awaitCounts("the later write behind the step", turnCounts{inMemory: 2, working: 1})
	granted := make(chan turnWriteResult, 1)
	go func() {
		got := <-late
		went <- "the later write"
		granted <- got
	}()
	testwait.Eventually(t, "the step to have waited a round, or to have begun again", func() bool {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		return came.waitedRound || !slices.Contains(queue.turns, came)
	})
	release()
	if first := testwait.Receive(t, "the first turn after the check", went); first != "the step" {
		t.Errorf("%s went first after the check, want the step, which came before it", first)
	}
	requireTurnCommit(t, process.granted(granted, "the later write"))
	requireStep(t, "the step of one issue and its document", done)
	process.requireNobodyLeft()
}

func TestAStepThatKnowsNoIssueYetGivesUpItsFreeLocksAfterARound(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	limits := quickTurns
	limits.GiveWay, limits.Round = -1, 50*time.Millisecond
	process := newTurnProcess(t, database, "step-no-issue", limits)
	free, busy := PullRequestHeadLockOf("acme/widgets", 7004), PullRequestHeadLockOf("acme/widgets", 7005)
	holder := process.granted(process.startLocking(t, busy), "the write that keeps the busy head")
	var beganAgain atomic.Bool
	done := process.startStep(turnBackground(t), BackgroundStep{
		Name: "stored-attribution",
		Opening: func(ctx context.Context, tx pgx.Tx, most int) error {
			heads := []string{busy.Arg, free.Arg}
			if most == 1 {
				beganAgain.Store(true)
				heads = heads[:1]
			}
			return LockAdvisories(ctx, tx, PullRequestHeadAdvisoryKey, heads)
		},
		Work: noWork,
	})
	testwait.Eventually(t, "the step to have waited a round, or to have begun again", func() bool {
		process.pool.turns.mu.Lock()
		defer process.pool.turns.mu.Unlock()
		return beganAgain.Load() || slices.ContainsFunc(process.pool.turns.turns, func(turn *turn) bool { return turn.step && turn.waitedRound })
	})
	requireTurnCommit(t, process.granted(process.startLocking(t, free), "a write of the free head while the step waits for the busy one"))
	requireTurnCommit(t, holder)
	requireStep(t, "the step of two heads", done)
	process.requireNobodyLeft()
}

func TestAStepWaitsForASharedLockOnlyWhileAWriteHoldsItAlone(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "step-shared", quickTurns)
	const key = "hashtext('turn-test-shared:' || $1)"
	share := func(ctx context.Context, tx pgx.Tx) error { return LockAdvisoriesShared(ctx, tx, key, []string{"one"}) }
	step := BackgroundStep{
		Name: "pull-request-heads", GiveWay: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := share(ctx, tx); err != nil {
				return err
			}
			return LockOwner(ctx, tx, issues[0])
		},
		Work: noWork,
	}
	releaseShared := holdLockedOutside(t, database, share)
	requireStep(t, "a step beside another write that shares the lock", process.startStep(turnBackground(t), step))
	releaseShared()

	releaseAlone := holdAdvisoryOutside(t, database, AdvisoryLock{Key: key, Arg: "one"})
	done := process.startStep(turnBackground(t), step)
	process.awaitCounts("the step in line behind the write that holds the lock alone", turnCounts{inLine: 1})
	releaseAlone()
	requireStep(t, "the step after that write", done)
	process.requireNobodyLeft()
}

func holdAdvisoryOutside(t *testing.T, database *Store, lock AdvisoryLock) (release func()) {
	t.Helper()
	return holdLockedOutside(t, database, func(ctx context.Context, tx pgx.Tx) error { return LockAdvisory(ctx, tx, lock) })
}

func holdLockedOutside(t *testing.T, database *Store, lock func(context.Context, pgx.Tx) error) (release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("open the other process's transaction: %v", err)
	}
	release = sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
	t.Cleanup(release)
	if err := lock(context.Background(), tx); err != nil {
		t.Fatalf("lock in the other process: %v", err)
	}
	return release
}

func TestAStepStandsInLineForItsFirstLocksInTheOrderInWhichItAsks(t *testing.T) {
	t.Parallel()
	const pulls, bases = "hashtext('pull-request:' || $1)", "hashtext('base:' || $1)"
	database := openTestStore(t)
	limits := quickTurns
	limits.Round, limits.Partial = time.Hour, time.Hour
	process := newTurnProcess(t, database, "step-order", limits)
	other := newTurnProcess(t, database, "step-order-other", limits)
	releaseLast := holdAdvisoryOutside(t, database, AdvisoryLock{Key: bases, Arg: "main"})
	done := process.startStep(turnBackground(t), BackgroundStep{
		Name: "pull-request-heads", GiveWay: -1,
		Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
			if err := LockAdvisories(ctx, tx, pulls, []string{"3", "1", "2", "2"}); err != nil {
				return err
			}
			return LockAdvisory(ctx, tx, AdvisoryLock{Key: bases, Arg: "main"})
		},
		Work: noWork,
	})
	process.awaitCounts("the step in line for its last lock", turnCounts{inLine: 1})
	for _, number := range []string{"1", "2", "3"} {
		testwait.Eventually(t, "the step to hold pull request "+number+" while it waits", func() bool {
			tx, err := other.pool.Begin(turnBackground(t))
			if err != nil {
				t.Fatalf("open a transaction: %v", err)
			}
			defer tx.Rollback(context.Background())
			var free bool
			if err := tx.QueryRow(context.Background(), `select pg_try_advisory_xact_lock(hashtext('pull-request:' || $1))`, number).Scan(&free); err != nil {
				t.Fatalf("try the lock of pull request %s: %v", number, err)
			}
			return !free
		})
	}
	releaseLast()
	requireStep(t, "the step of three pull requests and their base", done)
	process.requireNobodyLeft()
}

type stepStore struct {
	database *Store
	process  *turnProcess
	registry *metrics.Registry
	issue    Owner
}

func newStepStore(t *testing.T, name string) stepStore {
	t.Helper()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(context.Background(), `create table step_rows (what text)`); err != nil {
		t.Fatalf("make the step's table: %v", err)
	}
	s := stepStore{database: database, process: newTurnProcess(t, database, name, quickTurns), registry: metrics.New(), issue: IssueOwner("TRN-1")}
	s.process.pool.RegisterTurnMetrics(s.registry)
	return s
}

func (s stepStore) step(what string, hold time.Duration, work func(context.Context, pgx.Tx) error) BackgroundStep {
	return BackgroundStep{
		Name: "stored-attribution", Subject: what, Hold: hold, Opening: lockAtMost([]Owner{s.issue}),
		Work: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `insert into step_rows (what) values ($1)`, what); err != nil {
				return err
			}
			return work(ctx, tx)
		},
	}
}

func (s stepStore) stored(t *testing.T, what string) int {
	t.Helper()
	var rows int
	if err := s.database.Pool.QueryRow(context.Background(), `select count(*) from step_rows where what = $1`, what).Scan(&rows); err != nil {
		t.Fatalf("count the rows of %s: %v", what, err)
	}
	return rows
}

const notRead = -1

func (s stepStore) requireCounts(t *testing.T, ended, again, passed int) {
	t.Helper()
	for name, want := range map[string]int{"holds_ended_total": ended, "holds_ended_again_total": again, "holds_passed_total": passed} {
		if want == notRead {
			continue
		}
		metric := "envoy_dispatch_background_" + name
		line := fmt.Sprintf("%s{step=\"stored-attribution\"} %d\n", metric, want)
		if served := string(s.registry.Text(metric)); !strings.Contains(served, line) {
			t.Errorf("the metrics lack %q:\n%s", line, served)
		}
	}
}

// lastEndedAgain is the time at which the third end in a row, or a later one, was last served.
func (s stepStore) lastEndedAgain(t *testing.T) time.Time {
	t.Helper()
	const metric = "envoy_dispatch_background_last_hold_ended_again_timestamp_seconds"
	served := string(s.registry.Text(metric))
	_, value, found := strings.Cut(served, metric+"{step=\"stored-attribution\"} ")
	value, _, _ = strings.Cut(value, "\n")
	seconds, err := strconv.ParseFloat(value, 64)
	if !found || err != nil {
		t.Fatalf("the metrics lack the time of the last end of the step (%v):\n%s", err, served)
	}
	return time.UnixMilli(int64(math.Round(seconds * 1000)))
}

func untilItsLimit(ctx context.Context, _ pgx.Tx) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestAStepThatKeepsItsLocksTooLongEndsAndSavesNothing(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-hold")
	s.requireCounts(t, 0, 0, 0)
	if at := s.lastEndedAgain(t); at.Unix() != 0 {
		t.Errorf("before any end, the last third end in a row is served as %s, want 0", at)
	}
	started := time.Now().Truncate(time.Millisecond)
	for try := range 3 {
		err := s.process.pool.InBackground(turnBackground(t), s.step("held", 50*time.Millisecond, untilItsLimit))
		var ended *HoldEndedError
		if !errors.As(err, &ended) || ended.Subject != "held" {
			t.Fatalf("try %d of a step past its limit: %v, want a HoldEndedError", try, err)
		}
	}
	s.requireCounts(t, 3, 1, 0)
	third := s.lastEndedAgain(t)
	if third.Before(started) || third.After(time.Now()) {
		t.Errorf("the third end in a row is served at %s, want a time since %s", third, started)
	}
	if err := s.process.pool.InBackground(turnBackground(t), s.step("held", time.Minute, noWork)); err != nil {
		t.Fatalf("the step with more time: %v", err)
	}
	if rows := s.stored(t, "held"); rows != 1 {
		t.Errorf("three ends at the limit and one good run stored %d rows, want 1", rows)
	}
	_ = s.process.pool.InBackground(turnBackground(t), s.step("held", 50*time.Millisecond, untilItsLimit))
	s.requireCounts(t, 4, 1, 0)
	if at := s.lastEndedAgain(t); !at.Equal(third) {
		t.Errorf("a first end after a good run moved the time of the last third end from %s to %s", third, at)
	}
	for what, end := range map[string]func(pgx.Tx) error{
		"late":            func(pgx.Tx) error { return nil },
		"commits it late": func(tx pgx.Tx) error { return tx.Commit(context.Background()) },
	} {
		late := s.step(what, 50*time.Millisecond, func(ctx context.Context, tx pgx.Tx) error {
			<-ctx.Done()
			return end(tx)
		})
		var ended *HoldEndedError
		if err := s.process.pool.InBackground(turnBackground(t), late); !errors.As(err, &ended) || !CommitStoredNothing(err) || s.stored(t, what) != 0 {
			t.Errorf("%s, a step whose work ends after its limit: %v with %d rows, want a HoldEndedError that proves nothing is stored, and none", what, err, s.stored(t, what))
		}
	}
	s.process.requireNobodyLeft()
}

func TestAStepThatIsNotDoneWithItsSubjectKeepsItsEndsInARow(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-part")
	end := func() {
		t.Helper()
		var ended *HoldEndedError
		if err := s.process.pool.InBackground(turnBackground(t), s.step("part", 50*time.Millisecond, untilItsLimit)); !errors.As(err, &ended) {
			t.Fatalf("a step past its limit: %v, want a HoldEndedError", err)
		}
	}
	run := func(done bool) {
		t.Helper()
		part := s.step("part", time.Minute, noWork)
		part.Completes = func() bool { return done }
		if err := s.process.pool.InBackground(turnBackground(t), part); err != nil {
			t.Fatalf("a run within its limit: %v", err)
		}
	}
	end()
	end()
	run(false)
	end()
	s.requireCounts(t, 3, 1, 0)
	run(true)
	end()
	s.requireCounts(t, 4, 1, 0)
}

func TestAStepThatLiftedItsLimitGoesOnAndOneThatCameTooLateDoesNot(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-lift")
	s.process.pool.turns.limits.Hold = 100 * time.Millisecond
	sleeps := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_sleep(0.2)`)
		return err
	}
	lifts := s.step("lifts", 0, func(ctx context.Context, tx pgx.Tx) error {
		if err := LiftHold(tx); err != nil {
			return err
		}
		return sleeps(ctx, tx)
	})
	if err := s.process.pool.InBackground(turnBackground(t), lifts); err != nil {
		t.Errorf("a step that lifted its limit: %v", err)
	}
	if rows := s.stored(t, "lifts"); rows != 1 {
		t.Errorf("a step that lifted its limit stored %d rows, want 1", rows)
	}
	s.requireCounts(t, 0, 0, 1)

	changed := false
	tooLate := s.step("too late", 0, func(ctx context.Context, tx pgx.Tx) error {
		<-ctx.Done()
		if err := LiftHold(tx); err != nil {
			return err
		}
		changed = true
		return nil
	})
	var ended *HoldEndedError
	if err := s.process.pool.InBackground(turnBackground(t), tooLate); !errors.As(err, &ended) {
		t.Errorf("a step that states no limit and lifts the usual one too late: %v, want a HoldEndedError", err)
	}
	if changed {
		t.Error("LiftHold answered nil after the limit had ended the step")
	}
	s.requireCounts(t, 1, 0, notRead)
	s.process.requireNobodyLeft()
}

func TestAStepGoesOnToTheLimitOfItsOwn(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-longer")
	sleeps := func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_sleep(0.2)`)
		return err
	}
	s.process.pool.turns.limits.Hold = 100 * time.Millisecond
	for what, hold := range map[string]time.Duration{"longer": time.Minute, "without a limit": -1} {
		if err := s.process.pool.InBackground(turnBackground(t), s.step(what, hold, sleeps)); err != nil || s.stored(t, what) != 1 {
			t.Errorf("a step with a limit of %s: %v with %d rows, want it stored", hold, err, s.stored(t, what))
		}
	}
	s.requireCounts(t, 0, 0, 2)
	var ended *HoldEndedError
	if err := s.process.pool.InBackground(turnBackground(t), s.step("longer", 300*time.Millisecond, untilItsLimit)); !errors.As(err, &ended) {
		t.Errorf("a step past its own longer limit: %v, want a HoldEndedError", err)
	}
	s.requireCounts(t, 1, 0, 3)
	if err := s.process.pool.InBackground(turnBackground(t), s.step("usual", 0, untilItsLimit)); !errors.As(err, &ended) || ended.Limit != 100*time.Millisecond {
		t.Errorf("a step that states no limit, past the usual one: %v, want a HoldEndedError at 100ms", err)
	}
	s.requireCounts(t, 2, 0, notRead)
	s.process.requireNobodyLeft()
}

func TestTheWorkOfAStepLeavesTimeForItsCommit(t *testing.T) {
	t.Parallel()
	for hold, want := range map[time.Duration]time.Duration{
		time.Second: 900 * time.Millisecond, 5 * time.Second: 4500 * time.Millisecond, time.Minute: 59500 * time.Millisecond,
	} {
		if got := workTime(hold); got != want {
			t.Errorf("a step that may hold its locks for %s works for %s, want %s", hold, got, want)
		}
	}
}

func TestAStepOfSeveralLocksLeavesTheLineInTime(t *testing.T) {
	t.Parallel()
	const hour = time.Hour
	ago := func(past time.Duration) time.Time { return time.Now().Add(-past) }
	for _, test := range []struct {
		name  string
		knows int
		asks  int
		hold  time.Duration
		lined time.Duration
		held  time.Time
		want  time.Duration
	}{
		{"with no lock yet", 2, 1, 2 * hour, 0, time.Time{}, 5 * hour},
		{"with no lock yet, for several at once", 2, 2, 2 * hour, 0, time.Time{}, hour},
		{"with some of its locks", 2, 1, 4 * hour, 0, ago(hour), hour},
		{"with some of its locks, without a hold", 2, 1, -1, 0, ago(hour), 5 * hour},
		{"with the hold of the server", 2, 1, 0, 0, ago(hour), 3 * hour},
		{"with a lock that it got late", 2, 1, -1, 4 * hour, ago(0), hour},
		{"with its only lock", 1, 1, 2 * hour, 6 * hour, time.Time{}, 0},
	} {
		known := map[turnLock]turnMode{}
		for _, issue := range turnIssues(test.knows) {
			known[turnLock{owner: issue}] = turnExclusive
		}
		w := &turnWriter{
			queue: &turnQueue{}, turn: &turn{known: known}, limits: TurnLimits{Round: 10 * hour, Partial: 5 * hour, Hold: 8 * hour}, firstHeld: test.held,
			step: &stepWait{step: BackgroundStep{Hold: test.hold}, tries: ago(0), lined: ago(test.lined)},
		}
		if got, limited := w.partialLeft(test.asks); got > test.want || got < test.want-time.Minute || limited != (test.knows > 1) {
			t.Errorf("a step that stands in line %s may stay for %s more (limited: %t), want %s", test.name, got, limited, test.want)
		}
	}
}

func TestAStepThatLocksNothingRunsWithoutBeingStopped(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-no-lock")
	step := s.step("no lock", 0, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `select pg_sleep(0.2)`)
		return err
	})
	s.process.pool.turns.limits.Hold = 100 * time.Millisecond
	step.Opening = func(context.Context, pgx.Tx, int) error { return nil }
	if err := s.process.pool.InBackground(turnBackground(t), step); err != nil || s.stored(t, "no lock") != 1 {
		t.Errorf("a step that locks nothing: %v with %d rows, want it stored", err, s.stored(t, "no lock"))
	}
	s.requireCounts(t, 0, 0, 0)
	s.process.requireNobodyLeft()
}

func TestTheEndsOfASubjectStayInARowUntilADayWithoutATry(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-forgets")
	queue := s.process.pool.turns
	end := func(what string) {
		t.Helper()
		var ended *HoldEndedError
		if err := s.process.pool.InBackground(turnBackground(t), s.step(what, 50*time.Millisecond, untilItsLimit)); !errors.As(err, &ended) {
			t.Fatalf("the step of %s: %v, want a HoldEndedError", what, err)
		}
	}
	leaveAlone := func(since time.Duration) {
		queue.mu.Lock()
		defer queue.mu.Unlock()
		for key, ends := range queue.holdsEnded {
			ends.last = ends.last.Add(-since)
			queue.holdsEnded[key] = ends
		}
	}
	const longestWait = 6 * time.Hour
	end("owed")
	leaveAlone(longestWait)
	end("owed")
	leaveAlone(longestWait)
	end("owed")
	s.requireCounts(t, 3, 1, 0)
	leaveAlone(2 * holdEndsKept)
	end("another")
	queue.mu.Lock()
	defer queue.mu.Unlock()
	if len(queue.holdsEnded) != 1 {
		t.Errorf("%d subjects are kept after one was left alone for two days, want the other alone: %v", len(queue.holdsEnded), queue.holdsEnded)
	}
}

func TestAStepMayCommitItselfAndGoOn(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-commits")
	const hold = 100 * time.Millisecond
	step := s.step("commits", hold, func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the publish after the commit was stopped: %w", context.Cause(ctx))
		case <-time.After(2 * hold):
			return nil
		}
	})
	if err := s.process.pool.InBackground(turnBackground(t), step); err != nil {
		t.Errorf("a step that commits itself: %v", err)
	}
	if rows := s.stored(t, "commits"); rows != 1 {
		t.Errorf("a step that commits itself stored %d rows, want 1", rows)
	}
	failed := s.step("fails", hold, func(context.Context, pgx.Tx) error { return errStepWork })
	if err := s.process.pool.InBackground(turnBackground(t), failed); !errors.Is(err, errStepWork) || s.stored(t, "fails") != 0 {
		t.Errorf("a step whose work fails: %v with %d rows, want its own error and none", err, s.stored(t, "fails"))
	}
	s.requireCounts(t, 0, 0, 0)
	s.process.requireNobodyLeft()
}

func TestAStepOutsideThePlacesTakesNone(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(9)
	process := newTurnProcess(t, database, "step-outside", quickTurns)
	release := holdOutside(t, database, issues...)
	var writers []<-chan turnWriteResult
	for _, issue := range issues[:quickTurns.Places] {
		writers = append(writers, process.start(turnRequestContext(t), "a write to "+issue.Key, lockEach(issue)))
	}
	process.awaitCounts("each place taken", turnCounts{inLine: quickTurns.Places})
	inside := BackgroundStep{Name: "role-copies", GiveWay: -1, Opening: lockAtMost(issues[quickTurns.Places:]), Work: noWork}
	outside := inside
	outside.OutsidePlaces = true
	waits := process.startStep(turnBackground(t), outside)
	process.awaitCounts("the step outside the places at its lock", turnCounts{inLine: quickTurns.Places + 1})
	second := process.startStep(turnBackground(t), inside)
	testwait.Eventually(t, "the other step to wait in memory", func() bool { return process.counts().inMemory == 1 })
	release()
	commitEach(t, process, writers)
	requireStep(t, "the step outside the places", waits)
	requireStep(t, "the other step", second)
	process.requireNobodyLeft()
}

func TestAStepWhoseContextEndsWithItsGivingWayIsStillDone(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	const bound = 6 * time.Second
	limits := quickTurns
	limits.GiveWay = bound
	process := newTurnProcess(t, database, "step-bound", limits)
	ctx, stop := context.WithCancel(turnBackground(t))
	defer stop()
	var writers sync.WaitGroup
	for range 3 {
		writers.Go(func() {
			own := poolguard.ForConcurrentWorker(ctx)
			for ctx.Err() == nil {
				tx, err := process.pool.BeginInTurn(own, lockEach(issues[0]))
				if err != nil {
					if ctx.Err() == nil {
						t.Errorf("a write: %v", err)
					}
					return
				}
				if _, err := tx.Exec(context.Background(), `select pg_sleep(0.05)`); err != nil {
					t.Errorf("a write's work: %v", err)
				}
				_ = tx.Commit(context.Background())
			}
		})
	}
	testwait.Eventually(t, "the writes to stand behind one another", func() bool { return process.counts().inMemory > 0 })
	bounded, cancel := context.WithTimeout(turnBackground(t), bound)
	defer cancel()
	if err := process.pool.InBackground(bounded, BackgroundStep{Name: "role-copies", Opening: lockAtMost(issues), Work: noWork}); err != nil {
		t.Errorf("a step whose context lasts as long as it gives way: %v", err)
	}
	stop()
	testwait.Returns(t, "the writes to end", writers.Wait)
	process.requireNobodyLeft()
}

func TestAStepWaitsForItsTurnForAsLongAsItsWaitAlone(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	for i, place := range []struct {
		name string
		hold func(process *turnProcess, issue Owner) (release func())
	}{
		{"in memory", func(process *turnProcess, issue Owner) func() {
			holder := process.begin(turnRequestContext(process.t), "the holder", issue)
			return func() { requireTurnCommit(process.t, holder) }
		}},
		{"in Postgres", func(process *turnProcess, issue Owner) func() {
			return holdOutside(process.t, database, issue)
		}},
	} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			issues := turnIssues(2)[i : i+1]
			process := newTurnProcess(t, database, fmt.Sprintf("step-wait-%d", i), quickTurns)
			release := place.hold(process, issues[0])
			step := BackgroundStep{Name: "role-copies", Wait: 2 * quickTurns.GiveWay, Opening: lockAtMost(issues), Work: func(context.Context, pgx.Tx) error {
				t.Error("the work of a step that did not get its turn ran")
				return nil
			}}
			if err := testwait.Receive(t, "the step to end at its wait", process.startStep(turnBackground(t), step)); !errors.Is(err, ErrStepWaited) {
				t.Errorf("a step that waited for as long as it may: %v, want %v", err, ErrStepWaited)
			}
			step.Wait = time.Hour
			ending, end := context.WithTimeout(turnBackground(t), 2*quickTurns.GiveWay)
			defer end()
			if err := testwait.Receive(t, "the step to end with its context", process.startStep(ending, step)); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrStepWaited) {
				t.Errorf("a step whose context ended first: %v, want %v alone", err, context.DeadlineExceeded)
			}
			release()
			process.requireNobodyLeft()
		})
	}
}

func TestTheWorkOfAStepMayOutlastItsWait(t *testing.T) {
	t.Parallel()
	s := newStepStore(t, "step-wait-work")
	var waitEnds time.Time
	step := s.step("long work", -1, func(ctx context.Context, tx pgx.Tx) error {
		time.Sleep(time.Until(waitEnds) + 50*time.Millisecond)
		return ctx.Err()
	})
	step.Wait = 5 * time.Second
	opening := step.Opening
	step.Opening = func(ctx context.Context, tx pgx.Tx, most int) error {
		waitEnds, _ = ctx.Deadline()
		return opening(ctx, tx, most)
	}
	if err := s.process.pool.InBackground(turnBackground(t), step); err != nil || waitEnds.IsZero() || s.stored(t, "long work") != 1 {
		t.Errorf("a step whose work went on past its wait, which ended at %s: %v with %d rows, want it stored", waitEnds, err, s.stored(t, "long work"))
	}
	s.process.requireNobodyLeft()
}

type lineMoment struct {
	line  int
	ended bool
}

type lineStop struct {
	reached chan struct{}
	goes    chan struct{}
	let     func()
}

type lineGate struct {
	stepSight
	keys  []string
	lines atomic.Int32
	stops map[lineMoment]lineStop
}

func newLineGate(keys []string, moments ...lineMoment) *lineGate {
	gate := &lineGate{keys: keys, stops: map[lineMoment]lineStop{}}
	for _, moment := range moments {
		stop := lineStop{reached: make(chan struct{}), goes: make(chan struct{})}
		stop.let = sync.OnceFunc(func() { close(stop.goes) })
		gate.stops[moment] = stop
	}
	return gate
}

func (g *lineGate) open() {
	for _, stop := range g.stops {
		stop.let()
	}
}

func (g *lineGate) stopAt(moment lineMoment) {
	if stop, ok := g.stops[moment]; ok {
		close(stop.reached)
		<-stop.goes
	}
}

func (g *lineGate) await(t *testing.T, moment lineMoment) (let func()) {
	t.Helper()
	testwait.Receive(t, fmt.Sprintf("the step to come to %+v", moment), g.stops[moment].reached)
	return g.stops[moment].let
}

type lineOfTheStep struct{}

func (g *lineGate) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		args := fmt.Sprint(queued.Arguments...)
		if strings.Contains(queued.SQL, "try") || slices.ContainsFunc(g.keys, func(key string) bool { return !strings.Contains(args, key) }) {
			continue
		}
		moment := lineMoment{line: int(g.lines.Add(1))}
		g.stopAt(moment)
		return context.WithValue(ctx, lineOfTheStep{}, moment.line)
	}
	return ctx
}

func (g *lineGate) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if line, ok := ctx.Value(lineOfTheStep{}).(int); ok {
		g.stopAt(lineMoment{line: line, ended: true})
	}
}

func TestAWriteThatWaitedForALockOfAStepGoesBeforeTheStepsNextTry(t *testing.T) {
	t.Parallel()
	const partial = 200 * time.Millisecond
	pull := AdvisoryLock{Key: "hashtext('pull-request:' || $1)", Arg: "7002"}
	for _, row := range []struct {
		name  string
		step  func([]Owner) func(context.Context, pgx.Tx, int) error
		write func([]Owner) func(context.Context, pgx.Tx) error
		scene func(t *testing.T, database *Store, issues []Owner) (gate *lineGate, untilWrite, afterWrite func())
	}{
		{
			name: "both locks in one statement",
			step: func(issues []Owner) func(context.Context, pgx.Tx, int) error {
				return func(ctx context.Context, tx pgx.Tx, _ int) error { return LockOwners(ctx, tx, issues...) }
			},
			write: func(issues []Owner) func(context.Context, pgx.Tx) error { return lockEach(issues[0]) },
			scene: func(t *testing.T, database *Store, issues []Owner) (*lineGate, func(), func()) {
				starts, ends := lineMoment{line: 1}, lineMoment{line: 1, ended: true}
				gate := newLineGate([]string{issues[0].LockKey(), issues[1].LockKey()}, starts, ends)
				releaseFirst := holdOutside(t, database, issues[0])
				return gate, func() { gate.await(t, starts) }, func() {
					releaseSecond := holdOutside(t, database, issues[1])
					releaseFirst()
					gate.await(t, starts)()
					let := gate.await(t, ends)
					releaseSecond()
					let()
				}
			},
		},
		{
			name: "each lock in its own statement, with no time left for the second",
			step: func(issues []Owner) func(context.Context, pgx.Tx, int) error {
				return func(ctx context.Context, tx pgx.Tx, _ int) error {
					if err := LockAdvisory(ctx, tx, pull); err != nil {
						return err
					}
					return LockOwner(ctx, tx, issues[1])
				}
			},
			write: func([]Owner) func(context.Context, pgx.Tx) error {
				return func(ctx context.Context, tx pgx.Tx) error { return LockAdvisory(ctx, tx, pull) }
			},
			scene: func(t *testing.T, database *Store, issues []Owner) (*lineGate, func(), func()) {
				ends, startsAgain, endsAgain := lineMoment{line: 1, ended: true}, lineMoment{line: 2}, lineMoment{line: 2, ended: true}
				gate := newLineGate([]string{pull.Arg}, ends, startsAgain, endsAgain)
				releaseIssue := holdOutside(t, database, issues[1])
				releasePull := func() {}
				return gate, func() {
						let := gate.await(t, ends)
						releasePull = standOutside(t, database, pull)
						let()
						gate.await(t, startsAgain)
					}, func() {
						releasePull()
						gate.await(t, startsAgain)()
						let := gate.await(t, endsAgain)
						time.Sleep(partial)
						releaseIssue()
						let()
					}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			var inOrder bool
			if err := database.Pool.QueryRow(turnBackground(t), `select hashtext($1) < hashtext($2)`, issues[0].LockKey(), issues[1].LockKey()).Scan(&inOrder); err != nil {
				t.Fatalf("read the order of the two issues' locks: %v", err)
			}
			if !inOrder {
				slices.Reverse(issues)
			}
			limits := quickTurns
			limits.GiveWay, limits.Round, limits.Partial = -1, time.Hour, partial
			gate, untilWrite, afterWrite := row.scene(t, database, issues)
			process := newTracedTurnProcess(t, database, "step-line", limits, gate)
			defer gate.open()
			turns := make(chan string, 2)
			step := process.startStep(turnBackground(t), BackgroundStep{Name: "pull-request-heads", Opening: row.step(issues), Work: func(context.Context, pgx.Tx) error {
				turns <- "the step"
				return nil
			}})
			untilWrite()
			opening := row.write(issues)
			write := process.start(turnRequestContext(t), "a write that needs the step's free lock", func(ctx context.Context, tx pgx.Tx) error {
				if err := opening(ctx, tx); err != nil {
					return err
				}
				turns <- "the write"
				return nil
			})
			process.awaitCounts("the write behind the step in line", turnCounts{inMemory: 1, inLine: 1})
			afterWrite()
			if first := testwait.Receive(t, "the first turn", turns); first != "the write" {
				t.Errorf("%s had its turn first, want the write that waited while the step stood in line", first)
			}
			requireTurnCommit(t, process.granted(write, "the write"))
			requireStep(t, "the step", step)
			process.requireNobodyLeft()
		})
	}
}

func standOutside(t *testing.T, database *Store, lock AdvisoryLock) (release func()) {
	t.Helper()
	ctx, reads := turnBackground(t), turnBackground(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the other process's transaction: %v", err)
	}
	pid, taken := BackendPID(tx), make(chan error, 1)
	release = sync.OnceFunc(func() {
		if err := testwait.Receive(t, "the other process to get the lock", taken); err != nil {
			t.Errorf("lock in the other process: %v", err)
		}
		_ = tx.Rollback(context.Background())
	})
	t.Cleanup(release)
	go func() { taken <- LockAdvisory(ctx, tx, lock) }()
	testwait.Eventually(t, "the other process to stand behind the step or to have the lock", func() bool {
		var stands bool
		if err := database.Pool.QueryRow(reads, `select exists (select 1 from pg_locks where pid = $1 and not granted)`, pid).Scan(&stands); err != nil {
			t.Fatalf("read the other process's wait: %v", err)
		}
		return stands || len(taken) > 0
	})
	return release
}

type secondBegin struct {
	stepSight
	begins atomic.Int32
	hold   func()
}

func (b *secondBegin) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "begin") && b.begins.Add(1) == 2 {
		b.hold()
	}
	return ctx
}

func TestAWriteWhoseTimeEndsBeforeItStandsInLineNamesTheBusyIssue(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	limits := refusingTurnLimits
	limits.Wait = time.Second
	began := time.Now()
	process := newTracedTurnProcess(t, database, "late-line", limits, &secondBegin{hold: func() { time.Sleep(time.Until(began.Add(limits.Wait + 100*time.Millisecond))) }})
	defer holdOutside(t, database, issues[1])()
	began = time.Now()
	result := testwait.Receive(t, "the write to be refused", process.start(turnRequestContext(t), "a write", func(ctx context.Context, tx pgx.Tx) error {
		return LockOwners(ctx, tx, issues...)
	}))
	var refused *TurnRefusedError
	if !errors.As(result.err, &refused) || refused.Owner != issues[1] || refused.Full {
		t.Errorf("the write got %v, want a refusal that names %s, the issue another process holds", result.err, issues[1].LockKey())
	}
	process.requireNobodyLeft()
}

func TestAStepWhoseWorkPanicsLeavesNoTransactionAndNoTurn(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(1)
	process := newTurnProcess(t, database, "step-panics", quickTurns)
	recovered := make(chan any, 1)
	go func() {
		defer func() { recovered <- recover() }()
		_ = process.pool.InBackground(turnBackground(t), BackgroundStep{
			Name: "role-copies", GiveWay: -1, Opening: lockAtMost(issues),
			Work: func(context.Context, pgx.Tx) error { panic("the step's work") },
		})
	}()
	if got := testwait.Receive(t, "the step to panic", recovered); got != "the step's work" {
		t.Fatalf("the step's caller recovered %v, want the panic of its work", got)
	}
	process.requireNobodyLeft()
	if open := process.connections(); open != 0 {
		t.Errorf("the step left %d connections in use, want none", open)
	}
	requireTurnCommit(t, process.begin(turnRequestContext(t), "a write after the panic", issues[0]))
}
