//go:build testhooks

package store

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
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

func backendAtAnAdvisoryLock(t *testing.T, database *Store, name string) uint32 {
	t.Helper()
	var pid int64
	if err := database.Pool.QueryRow(context.Background(), `select pid from pg_stat_activity
		where datname = current_database() and application_name = $1 and `+lockwaittest.WaitingOn("advisory"), name).Scan(&pid); err != nil {
		t.Fatalf("read the backend of %s at a lock: %v", name, err)
	}
	return uint32(pid)
}

// TestAWriteWhoseCancelIsLostHoldsNoLockOnceItsConnectionCloses: a request stands in line in Postgres for a busy issue,
// and its statement has taken the lock of a free issue first. Its client goes away, and no cancel reaches the backend:
// the test refuses pgx's dial for the cancel and closes the socket itself, as where PostgreSQL drops a cancel that lands
// between two statements of the pipeline, or the cancel is lost on the way. A later write of the free issue gets its
// turn within clientGoneBound, once the backend sees that its client is gone, and does not wait until the busy issue is
// free. The request releases its places after an hour, so the statement_timeout of its line, the time left until then,
// does not end the backend's wait within the test. The control is pgx's dial for the cancel, which the test refused.
func TestAWriteWhoseCancelIsLostHoldsNoLockOnceItsConnectionCloses(t *testing.T) {
	t.Parallel()
	if wakes, err := epollWakesOnPeerCloseAlone(); err != nil {
		t.Fatalf("probe whether an EPOLLRDHUP-only wait wakes when the peer closes: %v", err)
	} else if !wakes {
		t.Skip("this kernel does not wake an EPOLLRDHUP-only wait (gVisor); run with --class build-nosandbox-spot or --bazel")
	}
	database, issues := openTestStore(t), turnIssues(2)
	free, stuck := issues[0], issues[1]
	var refuse atomic.Bool
	var refused atomic.Int32
	var sockets sync.Map
	process := newTurnProcessWith(t, database, "turn-lost-cancel", releasingAfter(time.Hour), func(config *pgxpool.Config) {
		dial := config.ConnConfig.DialFunc
		config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
			if refuse.Load() {
				refused.Add(1)
				return nil, errors.New("the test refuses this dial, so the cancel does not reach the backend")
			}
			return dial(ctx, network, address)
		}
		connected := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			sockets.Store(conn.PgConn().PID(), conn.PgConn().Conn())
			if connected == nil {
				return nil
			}
			return connected(ctx, conn)
		}
	})
	release := holdOutside(t, database, stuck)
	first, stop := context.WithCancel(turnRequestContext(t))
	defer stop()
	ended := process.start(first, "the first request", lockEach(free, stuck))
	process.awaitCounts("the first request in line for the stuck issue", turnCounts{inLine: 1})
	awaitBackendsAtAnAdvisoryLock(t, database, process.name, 1)
	socket, seen := sockets.Load(backendAtAnAdvisoryLock(t, database, process.name))
	if !seen {
		t.Fatal("the backend of the first request has no socket that its pool opened")
	}
	refuse.Store(true)
	if err := socket.(net.Conn).Close(); err != nil {
		t.Fatalf("close the socket of the first request: %v", err)
	}
	stop()
	if got := testwait.Receive(t, "the first request to end", ended); got.err == nil {
		_ = got.tx.Rollback(context.Background())
		t.Fatal("the first request got its turn after its socket closed, want its failure")
	}
	testwait.Eventually(t, "pgx to dial for the cancel of the first request", func() bool { return refused.Load() > 0 })
	refuse.Store(false)
	began := time.Now()
	later := process.start(turnRequestContext(t), "a later write of the free issue", lockEach(free))
	bound := time.NewTimer(clientGoneBound)
	defer bound.Stop()
	select {
	case got := <-later:
		if got.err != nil {
			t.Fatalf("a later write of the free issue: %v", got.err)
		}
		requireTurnCommit(t, got.tx)
		t.Logf("the later write of the free issue got its turn %s after the first request ended", time.Since(began).Round(time.Millisecond))
	case <-bound.C:
		release()
		if got := testwait.Receive(t, "the later write of the free issue, once the stuck issue is free", later); got.err == nil {
			_ = got.tx.Rollback(context.Background())
		}
		t.Fatalf("a later write of the free issue waited %s, want its turn once the backend of the ended request sees that its client is gone: that backend holds the free issue while it waits for the stuck one", clientGoneBound)
	}
	release()
	process.requireNobodyLeft()
}

// TestAWriteThatStoodInLineKeepsTheClientCheckOfItsSession: the line statement sets a
// client_connection_check_interval for itself alone. A write that stood in line in Postgres and
// then got its turn runs its own statements under the interval of its session: the server's 0, or
// 100ms that its pool sets. The control reads each interval on the pool first.
func TestAWriteThatStoodInLineKeepsTheClientCheckOfItsSession(t *testing.T) {
	t.Parallel()
	for _, session := range []string{"0", "100ms"} {
		t.Run("session "+session, func(t *testing.T) {
			t.Parallel()
			database, issues := openTestStore(t), turnIssues(2)
			free, stuck := issues[0], issues[1]
			name := "turn-line-check-" + session
			process := newTurnProcessWith(t, database, name, defaultTurnLimits, func(config *pgxpool.Config) {
				if session != "0" {
					config.ConnConfig.RuntimeParams["client_connection_check_interval"] = session
				}
			})
			if before := clientCheckOf(t, process.pool.pool, "on the pool of "+name); before != session {
				t.Fatalf("the sessions of %s check their client each %q, want %q, or this case reads nothing", name, before, session)
			}
			release := holdOutside(t, database, stuck)
			write := process.start(turnRequestContext(t), "the write", lockEach(free, stuck))
			awaitBackendsAtAnAdvisoryLock(t, database, name, 1)
			release()
			tx := process.granted(write, "the write")
			if after := clientCheckOf(t, tx, "in the write's turn"); after != session {
				t.Errorf("a write of %s that stood in line checks its client each %q in its turn, want its session's %q", name, after, session)
			}
			requireTurnCommit(t, tx)
			process.requireNobodyLeft()
		})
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
