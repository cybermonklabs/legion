package storetest

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var cloneSummaryOutput io.Writer = os.Stderr

// cloneTiming covers the per-test database alone, from its first wait for a creation slot
// through store.Open (or through the JIT statement for Empty, which opens no pool).
type cloneTiming struct {
	start, end         time.Time
	wait, create, open time.Duration
}

type cloneInterval struct{ start, end time.Time }

var clones struct {
	sync.Mutex
	intervals                              []cloneInterval
	wait, waitMax, create, createMax, open time.Duration
}

func (c *cloneTiming) record() {
	if c.end.IsZero() {
		return // The create statement never ran.
	}
	clones.Lock()
	defer clones.Unlock()
	clones.intervals = append(clones.intervals, cloneInterval{c.start, c.end})
	clones.wait += c.wait
	clones.waitMax = max(clones.waitMax, c.wait)
	clones.create += c.create
	clones.createMax = max(clones.createMax, c.create)
	clones.open += c.open
}

// timedAdminExec is adminExec, with its bound and its error, that also adds to timing the wait for
// the admin connection and the statement's run, for the clone summary. adminExec passes a timing
// it drops, so the summary counts the per-test databases alone.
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
	var connection *pgxpool.Conn
	var err error
	select {
	case shared.makeSlots <- struct{}{}:
		defer func() { <-shared.makeSlots }()
		connection, err = shared.admin.Acquire(ctx)
	case <-ctx.Done():
		err = ctx.Err()
	}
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

func printCloneSummary(w io.Writer, tests time.Duration) {
	clones.Lock()
	defer clones.Unlock()
	if len(clones.intervals) == 0 {
		tests = 0 // A run that made no clones reports an all-zero summary.
	}
	fmt.Fprintf(w, "storetest clones: n=%d wait_s=%.3f wait_max_s=%.3f create_s=%.3f create_max_s=%.3f open_s=%.3f in_progress_s=%.3f tests_s=%.3f\n",
		len(clones.intervals), clones.wait.Seconds(), clones.waitMax.Seconds(), clones.create.Seconds(), clones.createMax.Seconds(),
		clones.open.Seconds(), cloneWall(clones.intervals).Seconds(), tests.Seconds())
}
