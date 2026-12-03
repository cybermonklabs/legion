package storetest

import (
	"context"
	"fmt"
	"io"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// cloneTiming covers the per-test database alone, from its first admin Acquire through
// store.Open (or through the JIT statement for Empty, which opens no pool).
type cloneTiming struct {
	start, end         time.Time
	wait, create, open time.Duration
}

type cloneInterval struct{ start, end time.Time }

type cloneStats struct {
	sync.Mutex
	intervals                              []cloneInterval
	wait, waitMax, create, createMax, open time.Duration
}

var clones cloneStats

func (c *cloneTiming) record() { clones.record(c) }

func (s *cloneStats) record(c *cloneTiming) {
	if c.end.IsZero() {
		return // The create statement never ran.
	}
	s.Lock()
	defer s.Unlock()
	s.intervals = append(s.intervals, cloneInterval{c.start, c.end})
	s.wait += c.wait
	s.waitMax = max(s.waitMax, c.wait)
	s.create += c.create
	s.createMax = max(s.createMax, c.create)
	s.open += c.open
}

// timedAdminExec runs statement on the admin pool and times the wait for a connection and the
// statement's run for the clone summary.
//
// Its wait for one of the pool's connections ends by the connect end (testdb.ConnectEnd), or a
// second from now where less than one is left: testdb.TimeoutUntil, the rule each new connection's
// connect bound follows (openAdmin). That one bound ends the wait whatever it waits for: the pool's
// semaphore, while drops or other statements hold all four of its connections (MaxConns); a new
// connection's connect, where the pool has none idle; and pgxpool's ping of a connection idle more
// than a second. So past the connect end the wait for a busy pool and that ping get one second,
// and a new connection's connect has a second of its own. A drop holds a connection for up to
// testdb.NoDeadlineConnectTimeout while the server holds its login, so a statement whose wait had
// no bound waited for four such drops past the connect end, into go test's alarm
// (TestATestsAdminStatementEndsByTheConnectEndWhileDropsHoldThePool, and in CI
// TestATestsAdminStatementEndsByTheConnectEndWhileEveryAdminConnectionIsHeld). The statement
// itself then runs with no bound of this package's, so a test that makes one after its connect
// end, on a server that answers, still gets its database once its wait has a connection within
// that second (TestATestsAdminStatementPastTheConnectEndStillRuns): a deadline on the statement
// failed docs' leak-check child, whose template, under load, was still being made 5 s past its
// connect end. So a statement that hangs once it has its connection, on a server that accepted it
// and never answers, is bounded only by go test's alarm, as at main: the connect end is too short
// a bound for it, and this package names no other. Where t names no deadline the wait has none.
// A failed wait says how long it waited and its bound ("wait for an admin connection (waited 1.001s
// of a 1s bound)"), so a reader can tell a wait that ran out from one that never waited
// (TestATestsAdminStatementPastTheConnectEndStillRuns skips only on the first). The wait is
// measured from before its deadline is set, so one that ran out reads at least its bound.
func timedAdminExec(t testing.TB, statement string, timing *cloneTiming) error {
	began := time.Now()
	if timing.start.IsZero() {
		timing.start = began
	}
	ctx, cancel := context.Background(), func() {}
	bound := "no"
	if end, bounded := testdb.ConnectEnd(t); bounded {
		timeout := testdb.TimeoutUntil(end)
		bound = "a " + timeout.String()
		ctx, cancel = context.WithTimeout(context.Background(), timeout)
	}
	connection, err := shared.admin.Acquire(ctx)
	acquired := time.Now()
	cancel()
	timing.wait += acquired.Sub(began)
	if err != nil {
		if !timing.end.IsZero() {
			// The create ran, but the wait for its ALTER failed.
			timing.end = acquired
		}
		return fmt.Errorf("wait for an admin connection (waited %s of %s bound): %w", acquired.Sub(began).Round(time.Millisecond), bound, err)
	}
	defer connection.Release()
	executing := time.Now()
	_, err = connection.Exec(context.Background(), statement)
	timing.end = time.Now()
	timing.create += timing.end.Sub(executing)
	return err
}

// cloneWall merges intervals in start order so parallel clones count only once against the wall.
func cloneWall(intervals []cloneInterval) time.Duration {
	slices.SortFunc(intervals, func(a, b cloneInterval) int { return a.start.Compare(b.start) })
	var wall time.Duration
	var end time.Time
	for _, interval := range intervals {
		start := interval.start
		if start.Before(end) {
			start = end
		}
		if interval.end.After(start) {
			wall += interval.end.Sub(start)
			end = interval.end
		}
	}
	return wall
}

func printCloneSummary(w io.Writer, tests time.Duration) { clones.print(w, tests) }

func (s *cloneStats) print(w io.Writer, tests time.Duration) {
	s.Lock()
	defer s.Unlock()
	if len(s.intervals) == 0 {
		tests = 0 // A run that made no clones reports an all-zero summary.
	}
	fmt.Fprintf(w, "storetest clones: n=%d wait_s=%.3f wait_max_s=%.3f create_s=%.3f create_max_s=%.3f open_s=%.3f in_progress_s=%.3f tests_s=%.3f\n",
		len(s.intervals), s.wait.Seconds(), s.waitMax.Seconds(), s.create.Seconds(), s.createMax.Seconds(),
		s.open.Seconds(), cloneWall(s.intervals).Seconds(), tests.Seconds())
}
