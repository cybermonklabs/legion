//go:build testhooks

package store

import (
	"context"
	"errors"
	"net"
	"sync"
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
	database, issues := openTestStore(t), turnIssues(2)
	free, stuck := issues[0], issues[1]
	process := newTurnProcess(t, database, "turn-release", releasingAfter(time.Second))
	other := newTurnProcess(t, database, "turn-release-2", releasingAfter(time.Second))
	release, began := holdOutside(t, database, stuck), time.Now()
	write := process.start(turnRequestContext(t), "the write", lockEach(free, stuck))
	process.awaitCounts("the write in line for the stuck issue", turnCounts{inLine: 1})
	later := process.begin(turnRequestContext(t), "a later write of the free issue", free)
	if waited := time.Since(began); waited < time.Second {
		t.Errorf("the later write of the free issue went after %s, before the first one's time was over", waited)
	}
	requireTurnCommit(t, later)
	requireTurnCommit(t, other.begin(turnRequestContext(t), "one of another process", free))
	process.awaitCounts("the write in line for the stuck issue alone", turnCounts{inLine: 1})
	release()
	requireTurnCommit(t, process.granted(write, "the write"))
	process.requireNobodyLeft()
	other.requireNobodyLeft()
}

func TestAWriteSentAgainHasWaitedAsLongAsItsRequestsTogether(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	free, stuck := issues[0], issues[1]
	process := newTurnProcess(t, database, "turn-release-again", releasingAfter(time.Hour))
	release := holdOutside(t, database, stuck)
	call := WithTurnClock(turnBackground(t))
	first, stop := context.WithCancel(WithTurnRequest(call))
	ended := process.start(first, "the first request", lockEach(free, stuck))
	process.awaitAtLock("the first request", database)
	stop()
	if got := testwait.Receive(t, "the first request to end", ended); !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the first request ended with %v, want its context's end", got.err)
	}
	turnClockOf(first).noteWait(time.Hour)
	again := process.start(WithTurnRequest(call), "the second request", lockEach(free, stuck))
	process.awaitCounts("the second request in line for the stuck issue", turnCounts{inLine: 1})
	requireTurnCommit(t, process.begin(turnRequestContext(t), "a later write of the free issue", free))
	release()
	requireTurnCommit(t, process.granted(again, "the second request"))
	process.requireNobodyLeft()
}

func TestAWriteWhoseServerIsGoneLeavesItsLocksWhileItWaitsInLine(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	free, stuck := issues[0], issues[1]
	config := database.Pool.Config()
	var server lostServer
	config.ConnConfig.DialFunc = server.dial
	process := openTurnProcess(t, config, "turn-server-gone", defaultTurnLimits)
	holdOutside(t, database, stuck)
	write := process.start(turnRequestContext(t), "the write", lockEach(free, stuck))
	process.awaitAtLock("the write", database)
	server.lose()
	if got := testwait.Receive(t, "the write to end", write); got.err == nil {
		t.Fatal("the write got its turn while another process held its lock")
	}
	next := newTurnProcess(t, database, "turn-next-server", defaultTurnLimits)
	requireTurnCommit(t, next.begin(turnRequestContext(t), "a write of the free issue", free))
}

type lostServer struct {
	mu    sync.Mutex
	gone  bool
	conns []net.Conn
}

func (s *lostServer) dial(ctx context.Context, network, address string) (net.Conn, error) {
	conn, err := new(net.Dialer).DialContext(ctx, network, address)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gone {
		return nil, errors.Join(net.ErrClosed, conn.Close())
	}
	s.conns = append(s.conns, conn)
	return conn, nil
}

func (s *lostServer) lose() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gone = true
	for _, conn := range s.conns {
		_ = conn.Close()
	}
}

func TestARepeatThatHasWaitedLongLeavesThePlaceOfItsOvertakenAttempt(t *testing.T) {
	t.Parallel()
	database, issues := openTestStore(t), turnIssues(2)
	free, stuck := issues[0], issues[1]
	process := newTurnProcess(t, database, "turn-release-repeat", releasingAfter(time.Second))
	ctx, leave := KeepPlaceForRepeat(turnRequestContext(t), func() bool { return true })
	t.Cleanup(leave)
	began := time.Now()
	process.leavePlaceOfAnOvertakenAttempt(ctx, free, stuck)
	release := holdOutside(t, database, stuck)
	repeat := process.start(ctx, "the repeat", lockEach(stuck))
	later := process.begin(turnRequestContext(t), "a later write of the free issue", free)
	if waited := time.Since(began); waited < time.Second {
		t.Errorf("the later write of the free issue went after %s, before the repeat's time was over", waited)
	}
	requireTurnCommit(t, later)
	process.awaitCounts("the repeat in line, and no place of its attempt", turnCounts{inLine: 1})
	release()
	requireTurnCommit(t, process.granted(repeat, "the repeat"))
	process.requireNobodyLeft()
}

func TestAWriteThatHasWaitedLongForALockAloneLetsThoseWhoShareItPass(t *testing.T) {
	t.Parallel()
	const key = "hashtextextended('turn-release:' || $1, 0)"
	share := func(ctx context.Context, tx pgx.Tx) error {
		return LockAdvisoriesShared(ctx, tx, key, []string{"one"})
	}
	for _, test := range []struct {
		name    string
		inside  bool
		release time.Duration
	}{{"shared in its own process", true, time.Millisecond}, {"shared in another process", false, time.Second}} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			process := newTurnProcess(t, database, "turn-alone", releasingAfter(test.release))
			other := newTurnProcess(t, database, "turn-alone-2", releasingAfter(test.release))
			holds := other
			if test.inside {
				holds = process
			}
			holder := holds.granted(holds.start(turnRequestContext(t), "the one that shares it", share), "the one that shares it")
			began := time.Now()
			alone := process.start(turnRequestContext(t), "the write that needs it alone", func(ctx context.Context, tx pgx.Tx) error {
				return LockAdvisories(ctx, tx, key, []string{"one"})
			})
			testwait.Eventually(t, "the write that needs it alone to wait", func() bool {
				counts := process.counts()
				return counts.inMemory+counts.inLine == 1
			})
			for _, later := range []*turnProcess{process, other} {
				shared := later.granted(later.start(turnRequestContext(t), "a later one that shares it", share), "a later one that shares it, in "+later.name)
				if waited := time.Since(began); waited < test.release {
					t.Errorf("a later one that shares it went after %s, before the time of the one that needs it alone was over", waited)
				}
				requireTurnCommit(t, shared)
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
		if got.err == nil {
			got.err = got.tx.Commit(context.Background())
		}
		t.Fatalf("the later write went first (%v)", got.err)
	}
	requireTurnCommit(t, process.granted(later, "the later write"))
	process.requireNobodyLeft()
}
