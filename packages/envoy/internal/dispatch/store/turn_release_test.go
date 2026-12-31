package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

type turnStep func(ctx context.Context, tx pgx.Tx) error

func inTurn(steps ...turnStep) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		for _, step := range steps {
			if err := step(ctx, tx); err != nil {
				return err
			}
		}
		return nil
	}
}

func takeAlone(lock AdvisoryLock) turnStep {
	return func(ctx context.Context, tx pgx.Tx) error { return LockAdvisory(ctx, tx, lock) }
}

func takeShared(lock AdvisoryLock) turnStep {
	return func(ctx context.Context, tx pgx.Tx) error { return LockAdvisoryShared(ctx, tx, lock) }
}

func turnTestLock(name string) AdvisoryLock {
	return AdvisoryLock{Key: "hashtextextended('turn-test:' || $1, 0)", Arg: name}
}

func releasingAfter(release time.Duration) TurnLimits {
	limits := defaultTurnLimits
	limits.Release = release
	return limits
}

func (p *turnProcess) reserved() []string {
	p.pool.turns.mu.Lock()
	defer p.pool.turns.mu.Unlock()
	var names []string
	for lock, turns := range p.pool.turns.byLock {
		for _, writer := range turns {
			if writer.state != turnWorking && (writer.known[lock] != 0 || writer.claims[lock] != 0) {
				names = append(names, lock.name())
			}
		}
	}
	slices.Sort(names)
	return names
}

func (p *turnProcess) awaitReserved(what string, owners ...Owner) {
	p.t.Helper()
	want := lockKeys(owners)
	slices.Sort(want)
	testwait.Until(p.t, fmt.Sprintf("%s: the waiting writers of %s to keep %v alone", what, p.name, want), func() ([]string, bool) {
		got := p.reserved()
		return got, slices.Equal(got, want)
	})
}

func awaitAdvisoryLocks(t *testing.T, database *Store, name string, held, awaited int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to hold %d advisory locks and wait for %d in Postgres", name, held, awaited), func() ([2]int, bool) {
		var got [2]int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) filter (where l.granted), count(*) filter (where not l.granted)
			from pg_locks l join pg_stat_activity a using (pid) where l.locktype = 'advisory' and a.datname = current_database() and a.application_name = $1`, name).Scan(&got[0], &got[1]); err != nil {
			t.Fatalf("read the locks of %s: %v", name, err)
		}
		return got, got == [2]int{held, awaited}
	})
}

func TestAWriteThatHasWaitedLongHoldsUpNoWriteOfSomethingFree(t *testing.T) {
	t.Parallel()
	first := turnTestLock("before the issues")
	for _, test := range []struct {
		name        string
		take, later turnStep
		release     time.Duration
	}{
		{"with a lock that every project shares", takeAlone(first), takeAlone(first), time.Second},
		{"with a project's lock that it shares", takeShared(first), takeAlone(first), time.Second},
		{"after the time that a server gives it", takeShared(first), takeAlone(first), defaultTurnLimits.Release},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(3)
			free, stuck, elsewhere := issues[0], issues[1], issues[2]
			limits := releasingAfter(test.release)
			process, other := newTurnProcess(t, database, "turn-release", limits), newTurnProcess(t, database, "turn-release-2", limits)
			release := holdOutside(t, database, stuck)
			write := process.start(turnRequestContext(t), "the write", inTurn(test.take, lockEach(free, stuck)))
			process.awaitCounts("the write in line for the held issue", turnCounts{inLine: 1})
			if test.release == defaultTurnLimits.Release {
				awaitAdvisoryLocks(t, database, process.name, 2, 1)
			}
			later := map[string]struct {
				process *turnProcess
				opening func(context.Context, pgx.Tx) error
			}{
				"a write of the free issue":                      {process, lockEach(free)},
				"a write of the free issue, in another process":  {other, lockEach(free)},
				"a write of another issue that needs the lock":   {process, inTurn(test.later, lockEach(elsewhere))},
				"a write of another issue, in the other process": {other, inTurn(test.later, lockEach(elsewhere))},
			}
			committed := make(chan string, len(later))
			for what, write := range later {
				result := write.process.start(turnRequestContext(t), what, write.opening)
				go func() {
					got := <-result
					if got.err == nil {
						got.err = got.tx.Commit(context.Background())
					}
					if got.err != nil {
						t.Errorf("%s while the held issue is still busy: %v", what, got.err)
					}
					committed <- what
				}()
			}
			for range later {
				testwait.Receive(t, "the next write that does not need the held issue", committed)
			}
			process.awaitReserved("past its time", stuck)
			awaitAdvisoryLocks(t, database, process.name, 0, 1)
			release()
			requireTurnCommit(t, process.granted(write, "the write"))
			process.requireNobodyLeft()
		})
	}
}

func TestAWriteThatWaitsForAConnectionPastItsTimeKeepsTheBusyIssueAlone(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name          string
		pastItsTimeIn string
	}{
		{"its time passes before the issue is free", "memory"},
		{"its time passes while it waits for a connection", "pool"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			free, stuck := issues[0], issues[1]
			process := newTurnProcess(t, database, "turn-full-pool", releasingAfter(2*time.Second))
			holder := process.begin(turnRequestContext(t), "the holder", stuck)
			var runs atomic.Int64
			write := process.start(turnRequestContext(t), "the write", inTurn(func(context.Context, pgx.Tx) error { runs.Add(1); return nil }, lockEach(free, stuck)))
			process.awaitCounts("the write behind the holder", turnCounts{inMemory: 1, working: 1})
			if test.pastItsTimeIn == "memory" {
				process.awaitReserved("past its time", stuck)
			}
			occupied := make([]pgx.Tx, turnTestPool)
			for index := range occupied[1:] {
				tx, err := process.pool.Begin(turnBackground(t))
				if err != nil {
					t.Fatalf("take a connection: %v", err)
				}
				occupied[index] = tx
			}
			last := make(chan pgx.Tx, 1)
			go func() {
				tx, err := process.pool.Begin(turnBackground(t))
				if err != nil {
					t.Errorf("take the holder's connection: %v", err)
				}
				last <- tx
			}()
			testwait.Eventually(t, "the last connection to have a taker", func() bool { return process.pool.Stat().EmptyAcquireCount() > 0 || len(last) > 0 })
			requireTurnCommit(t, holder)
			occupied[turnTestPool-1] = testwait.Receive(t, "the holder's connection", last)
			if test.pastItsTimeIn == "pool" {
				if before := runs.Load(); before != 1 {
					t.Fatalf("the write ran its opening %d times before it had a connection again, want once", before)
				}
			}
			process.awaitReserved("without a connection", stuck)
			for _, tx := range occupied {
				if err := tx.Rollback(context.Background()); err != nil {
					t.Fatalf("give a connection back: %v", err)
				}
			}
			requireTurnCommit(t, process.granted(write, "the write"))
			process.requireNobodyLeft()
		})
	}
}

func TestAWriteWhoseBusyIssueChangesKeepsTheNewOneAlone(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	first, second := issues[0], issues[1]
	limits := releasingAfter(3 * time.Second)
	process := newTurnProcess(t, database, "turn-changes", limits)
	releaseSecond := holdOutside(t, database, second)
	write := process.start(turnRequestContext(t), "the write", lockEach(first, second))
	process.awaitReserved("past its time", second)
	releaseFirst := holdOutside(t, database, first)
	releaseSecond()
	since := time.Now()
	requireTurnCommit(t, process.begin(turnRequestContext(t), "a write of the issue that the write gave back", second))
	if took := time.Since(since); took >= limits.Release {
		t.Errorf("the issue that the write gave back was free after %s, want less than the %s of a new wait", took, limits.Release)
	}
	process.awaitReserved("at its new busy issue", first)
	awaitAdvisoryLocks(t, database, process.name, 0, 1)
	releaseFirst()
	requireTurnCommit(t, process.granted(write, "the write"))
	process.requireNobodyLeft()
}

func TestAWriteThatNeedsASharedLockAloneLetsTheSharersPass(t *testing.T) {
	t.Parallel()
	lock := turnTestLock("proven sessions")
	for _, test := range []struct {
		name   string
		inside bool
	}{{"held in its own process", true}, {"held in another process", false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(5)
			limits := releasingAfter(2 * time.Second)
			process, other := newTurnProcess(t, database, "turn-alone", limits), newTurnProcess(t, database, "turn-alone-2", limits)
			holds := other
			if test.inside {
				holds = process
			}
			holder := holds.granted(holds.start(turnRequestContext(t), "the sharer that stays", inTurn(takeShared(lock), lockEach(issues[0]))), "the sharer that stays")
			ending, end := context.WithCancel(turnRequestContext(t))
			alone := map[string]<-chan turnWriteResult{
				"the write that needs the lock alone": process.start(turnRequestContext(t), "the write that needs the lock alone", takeAlone(lock)),
				"a second one, whose caller leaves":   process.start(ending, "a second one, whose caller leaves", takeAlone(lock)),
			}
			testwait.Eventually(t, "both to wait", func() bool { counts := process.counts(); return counts.inMemory+counts.inLine >= 2 })
			share := func(p *turnProcess, what string, issue Owner) <-chan turnWriteResult {
				return p.start(turnRequestContext(t), what, inTurn(takeShared(lock), lockEach(issue)))
			}
			early, earlyElsewhere := share(process, "a sharer behind them", issues[1]), share(other, "a sharer of the other process behind them", issues[2])
			requireTurnCommit(t, process.granted(early, "a sharer behind them"))
			requireTurnCommit(t, other.granted(earlyElsewhere, "a sharer of the other process behind them"))
			for index := range 4 {
				requireTurnCommit(t, process.granted(share(process, "a later sharer", issues[3]), fmt.Sprintf("later sharer %d", index)))
				requireTurnCommit(t, other.granted(share(other, "a later sharer of the other process", issues[4]), fmt.Sprintf("later sharer %d of the other process", index)))
			}
			end()
			for what, result := range alone {
				if what == "a second one, whose caller leaves" {
					if got := testwait.Receive(t, what, result); !errors.Is(got.err, context.Canceled) {
						t.Errorf("%s got %v, want context.Canceled", what, got.err)
					}
				} else if len(result) != 0 {
					t.Errorf("%s had its turn while another shared the lock", what)
				}
			}
			requireTurnCommit(t, holder)
			requireTurnCommit(t, process.granted(alone["the write that needs the lock alone"], "the write that needs the lock alone"))
			process.requireNobodyLeft()
			other.requireNobodyLeft()
		})
	}
}

func TestTwoWritesThatWaitForEachOthersIssueBothFinish(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		inside bool
	}{{"in one process", true}, {"in two processes", false}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			limits := releasingAfter(200 * time.Millisecond)
			one := newTurnProcess(t, database, "turn-pair", limits)
			two := one
			if !test.inside {
				two = newTurnProcess(t, database, "turn-pair-2", limits)
			}
			for round := range 10 {
				release := holdOutside(t, database, issues...)
				forth := one.start(turnRequestContext(t), "the write of the first issue, then the second", lockEach(issues[0], issues[1]))
				back := two.start(turnRequestContext(t), "the write of the second issue, then the first", lockEach(issues[1], issues[0]))
				if test.inside {
					one.awaitReserved("past their time", issues...)
				} else {
					one.awaitReserved("past its time", issues[0])
					two.awaitReserved("past its time", issues[1])
				}
				release()
				granted := make(chan turnWriteResult, 2)
				for _, write := range []<-chan turnWriteResult{forth, back} {
					go func() { granted <- <-write }()
				}
				for _, what := range []string{"the first turn", "the second turn"} {
					got := testwait.Receive(t, what, granted)
					if got.err != nil {
						t.Fatalf("round %d: %s: %v", round, what, got.err)
					}
					requireTurnCommit(t, got.tx)
				}
			}
			one.requireNobodyLeft()
			two.requireNobodyLeft()
		})
	}
}

func TestARequestCountsAtItsBusyIssueAloneOnceItHasWaitedLong(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(3)
	stuck, wanted, full := issues[0], issues[1], issues[2]
	limits := releasingAfter(time.Second)
	limits.Requests = 4
	process := newTurnProcess(t, database, "turn-counts", limits)
	releaseStuck := holdOutside(t, database, stuck)
	waiting := make([]<-chan turnWriteResult, limits.Requests)
	reserved := make([]Owner, limits.Requests)
	for index := range waiting {
		needs := []Owner{wanted, stuck}
		if index == 0 {
			needs = append(needs, full)
		}
		waiting[index], reserved[index] = process.start(turnRequestContext(t), fmt.Sprintf("request %d", index), lockEach(needs...)), stuck
		if index == 0 {
			process.awaitReserved("the first request past its time", stuck)
		}
	}
	process.awaitReserved("past their time", reserved...)
	releaseWanted := holdOutside(t, database, wanted)
	one := process.start(turnRequestContext(t), "a request that needs the wanted issue alone", lockEach(wanted))
	process.awaitReserved("one more", append(reserved, wanted)...)
	releaseWanted()
	requireTurnCommit(t, process.granted(one, "a request that needs the wanted issue alone"))

	releaseFull := holdOutside(t, database, full)
	behindFull := make([]<-chan turnWriteResult, limits.Requests)
	for index := range behindFull {
		behindFull[index] = process.start(turnRequestContext(t), fmt.Sprintf("request %d of the full issue", index), lockEach(full))
		reserved = append(reserved, full)
	}
	process.awaitReserved("as many at the full issue as may", reserved...)
	releaseStuck()
	got := testwait.Receive(t, "the request that learns of the full issue late", waiting[0])
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || !refusal.Full || refusal.Owner != full {
		t.Errorf("the request that learned of the full issue late got %v, want a refusal for a full queue that names %s", got.err, full.Key)
	}
	commitEach(t, process, waiting[1:])
	releaseFull()
	commitEach(t, process, behindFull)
	process.requireNobodyLeft()
}

const turnTestTry = 300 * time.Millisecond

func (p *turnProcess) startTry(call context.Context, opening func(context.Context, pgx.Tx) error) <-chan turnWriteResult {
	return p.start(WithTurnRequest(WithTurnWait(call, turnTestTry)), "a try of the call", opening)
}

func (p *turnProcess) expireTry(call context.Context, opening func(context.Context, pgx.Tx) error) {
	p.t.Helper()
	got := testwait.Receive(p.t, "the try to end", p.startTry(call, opening))
	var refusal *TurnRefusedError
	if !errors.As(got.err, &refusal) || refusal.Full || refusal.Waited != turnTestTry {
		p.t.Fatalf("the try got %v, want a refusal after its %s", got.err, turnTestTry)
	}
}

func TestAWriteThatIsTriedAgainKeepsNoPlaceAtALockOfNoOwner(t *testing.T) {
	t.Parallel()
	database, issue, lock := openTestStore(t), turnIssues(1)[0], turnTestLock("between")
	process := newTurnProcess(t, database, "turn-call", defaultTurnLimits)
	other := newTurnProcess(t, database, "turn-call-2", defaultTurnLimits)
	holder := other.granted(other.start(turnRequestContext(t), "the holder", takeAlone(lock)), "the holder")
	call, end := WithTurnCall(turnBackground(t))
	t.Cleanup(end)
	process.expireTry(call, inTurn(takeShared(lock), lockEach(issue)))
	alone := process.start(turnRequestContext(t), "a later write that needs the lock alone", takeAlone(lock))
	testwait.Eventually(t, "the later write to wait", func() bool { counts := process.counts(); return counts.inLine == 1 })
	requireTurnCommit(t, holder)
	requireTurnCommit(t, process.granted(alone, "a later write that needs the lock alone, between two tries of the call"))
	requireTurnCommit(t, process.granted(process.startTry(call, inTurn(takeShared(lock), lockEach(issue))), "the call"))
	end()
	process.requireNobodyLeft()
	other.requireNobodyLeft()
}

func TestAWriteThatIsTriedAgainKeepsItsPlaceBetweenItsTries(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name  string
		first string
		gap   func(t *testing.T, process *turnProcess, call context.Context, end func())
	}{
		{"and goes first when the issue is free", "the call", func(*testing.T, *turnProcess, context.Context, func()) {}},
		{"and lets a step of its own go before", "the call", func(t *testing.T, process *turnProcess, call context.Context, _ func()) {
			step := process.startStep(call, BackgroundStep{Name: BackgroundStepNames[0], Opening: func(ctx context.Context, tx pgx.Tx, _ int) error {
				return LockOwner(ctx, tx, turnIssues(1)[0])
			}, Work: func(context.Context, pgx.Tx) error { return nil }})
			if err := testwait.Receive(t, "the call's own step", step); err != nil {
				t.Fatal(err)
			}
		}},
		{"unless it waits for something else", "the later write", func(_ *testing.T, _ *turnProcess, call context.Context, _ func()) { YieldTurnPlace(call) }},
		{"until its caller stops", "the later write", func(_ *testing.T, _ *turnProcess, _ context.Context, end func()) { end() }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			stuck, free := issues[0], issues[1]
			process := newTurnProcess(t, database, "turn-call", defaultTurnLimits)
			release := holdOutside(t, database, stuck)
			call, end := WithTurnCall(turnBackground(t))
			t.Cleanup(end)
			process.expireTry(call, lockEach(free, stuck))
			process.expireTry(call, lockEach(free, stuck))
			testwait.Eventually(t, "each connection to come back between two tries", func() bool { return process.connections() == 0 })
			process.awaitReserved("between two tries", stuck)
			requireTurnCommit(t, process.begin(turnRequestContext(t), "a write of the free issue", free))
			later := process.start(turnRequestContext(t), "the later write", lockEach(stuck))
			testwait.Eventually(t, "the later write to wait", func() bool { return len(process.reserved()) == 2 })
			release()
			if test.first == "the call" {
				holdOutside(t, database, stuck)()
				process.awaitReserved("the later write behind the call", stuck, stuck)
			}
			test.gap(t, process, call, end)
			if test.first == "the call" && len(later) != 0 {
				t.Error("the later write had its turn between two tries of the call")
			}
			if test.first == "the later write" {
				requireTurnCommit(t, process.granted(later, "the later write"))
			}
			if call.Err() == nil && test.name != "until its caller stops" {
				requireTurnCommit(t, process.granted(process.startTry(call, lockEach(free, stuck)), "the call"))
			}
			if test.first == "the call" {
				requireTurnCommit(t, process.granted(later, "the later write"))
			}
			end()
			process.requireNobodyLeft()
		})
	}
}

func TestAWriteThatIsTriedAgainCountsOnceAtItsBusyIssue(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	stuck, free := issues[0], issues[1]
	limits := defaultTurnLimits
	limits.Requests = 2
	process := newTurnProcess(t, database, "turn-call", limits)
	release := holdOutside(t, database, stuck)
	call, end := WithTurnCall(turnBackground(t))
	t.Cleanup(end)
	process.expireTry(call, lockEach(free, stuck))
	other := process.start(turnRequestContext(t), "the other request that may wait", lockEach(stuck))
	process.awaitReserved("the other request and the call", stuck, stuck)
	requireFull := func(when string) {
		t.Helper()
		got := testwait.Receive(t, "one more request "+when, process.start(turnRequestContext(t), "one more request", lockEach(stuck)))
		var refusal *TurnRefusedError
		if !errors.As(got.err, &refusal) || !refusal.Full || refusal.Owner != stuck {
			t.Errorf("one more request %s got %v, want a refusal for a full queue that names %s", when, got.err, stuck.Key)
		}
	}
	requireFull("between two tries")
	process.expireTry(call, lockEach(free, stuck))
	requireFull("after the second try")
	release()
	requireTurnCommit(t, process.granted(process.startTry(call, lockEach(free, stuck)), "the call"))
	requireTurnCommit(t, process.granted(other, "the other request that may wait"))
	end()
	process.requireNobodyLeft()
}

func TestAWriteThatIsTriedAgainMovesItsPlaceToItsNewBusyIssue(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name    string
		release time.Duration
	}{
		{"before its time in all has passed", defaultTurnLimits.Release},
		{"once its time in all has passed", turnTestTry / 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			first, second := issues[0], issues[1]
			process := newTurnProcess(t, database, "turn-call", releasingAfter(test.release))
			call, end := WithTurnCall(turnBackground(t))
			t.Cleanup(end)
			releaseSecond := holdOutside(t, database, second)
			process.expireTry(call, lockEach(first, second))
			process.awaitReserved("after the first try", second)
			releaseFirst := holdOutside(t, database, first)
			releaseSecond()
			process.expireTry(call, lockEach(first, second))
			process.awaitReserved("after the second try", first)
			requireTurnCommit(t, process.begin(turnRequestContext(t), "a write of the issue that the call left", second))
			later := process.start(turnRequestContext(t), "a later write of the new busy issue", lockEach(first))
			process.awaitReserved("a later write behind the call", first, first)
			releaseFirst()
			requireTurnCommit(t, process.granted(process.startTry(call, lockEach(first, second)), "the call"))
			requireTurnCommit(t, process.granted(later, "a later write of the new busy issue"))
			end()
			process.requireNobodyLeft()
		})
	}
}

func TestAWriterThatAgedWaitsForNoFurtherLockWithOneHeld(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		aged, held bool
		limited    bool
	}{
		{"it is young and holds a lock", false, true, true},
		{"it is young and holds none", false, false, true},
		{"it has aged and holds a lock", true, true, true},
		{"it has aged and holds none", true, false, false},
	} {
		w := &turnWriter{queue: newTurnQueue(defaultTurnLimits), turn: &turn{aged: test.aged}, limits: defaultTurnLimits, request: &turnRequest{}, started: time.Now()}
		if test.held {
			w.firstHeld = time.Now()
		}
		left, limited := w.lineLeft(1)
		if limited != test.limited || (left <= 0) != (test.aged) {
			t.Errorf("%s: its next lock may keep it for %s (limited: %t), want a limit: %t", test.name, left, limited, test.limited)
		}
	}
}

func TestAPlaceKeptAtALockOfNoOwnerStaysGivenUpWhenItsWriterAges(t *testing.T) {
	t.Parallel()
	queue, lock := newTurnQueue(defaultTurnLimits), turnLock{advisory: turnTestLock("one project")}
	kept := queue.join(nil, nil)
	if !queue.claim(kept, []turnLock{lock}, turnExclusive, false, 0) {
		t.Fatal("the lock of an empty queue is busy")
	}
	kept.last = lock
	queue.standAside(kept, lock)
	queue.age(kept)
	if left := len(queue.byLock); left != 0 {
		t.Errorf("the writer stands at %d locks between its tries, want none", left)
	}
}

func TestAWriteThatTriesAgainWaitsForEachOfItsLocks(t *testing.T) {
	t.Parallel()
	queue := newTurnQueue(defaultTurnLimits)
	place, held := turnLock{owner: IssueOwner("AGAIN-1")}, turnLock{owner: IssueOwner("AGAIN-2")}
	holder, kept := queue.join(nil, nil), queue.join(nil, nil)
	if !queue.claim(holder, []turnLock{held}, turnExclusive, true, 0) || !queue.claim(kept, []turnLock{place}, turnExclusive, true, 0) {
		t.Fatal("a lock that nobody asked for is busy")
	}
	queue.grant(holder)
	if queue.claim(kept, []turnLock{held}, turnExclusive, true, 0) {
		t.Fatal("two writes hold one issue")
	}
	queue.giveBack(kept)
	queue.standAside(kept, place)
	queue.resume(kept, nil, nil)
	if queue.order().mayGo(kept) {
		t.Error("the next try may go while another write holds one of its issues, so it tries again and again")
	}
	queue.end(holder)
	if !queue.order().mayGo(kept) {
		t.Error("the next try waits, though each of its issues is free")
	}
}

func TestARequestTakesItsNumberUnderNoLockOfItsOwn(t *testing.T) {
	t.Parallel()
	call := &turnCall{}
	alone, ofCall := &turnRequest{}, &turnRequest{call: call}
	for name, take := range map[string]struct {
		request *turnRequest
		mu      *sync.Mutex
	}{"a request": {alone, &alone.mu}, "a request of a call": {ofCall, &call.mu}} {
		number := take.request.keptNumber(func() uint64 {
			if !take.mu.TryLock() {
				t.Errorf("%s holds its lock while it takes the queue's", name)
			} else {
				take.mu.Unlock()
			}
			return 7
		})
		if again := take.request.keptNumber(func() uint64 { return 8 }); number != 7 || again != 7 {
			t.Errorf("%s has the numbers %d and %d, want 7 for both", name, number, again)
		}
	}
}
