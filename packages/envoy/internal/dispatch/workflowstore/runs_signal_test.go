package workflowstore

import (
	"context"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A write of a run signals its issue (dispatch://INFRA-4869's plan, decision 6): PutStep sends
// the issue's key on the channel below inside the write's own transaction, so Postgres delivers it
// at the commit, to every Dispatch process that listens, and a write that appends nothing sends
// nothing. The live view of the issue's Legion state moves its runs' revision on it.

// runsSignalChannel is the channel a run's write signals its issue on, by the name the live hub
// listens on, so the rows hold the wire's name whatever the package's constant is called.
const runsSignalChannel = "dispatch_workflow_runs"

// runsSignalMarker is the payload of the marker a row sends on the runs' channel after an action
// that must send nothing more (signalBeforeMarker).
const runsSignalMarker = "marker"

// listenForRuns opens a connection of its own to pool's database, outside the pool, listening on
// the runs' channel, as the live hub's listener does.
func listenForRuns(t *testing.T, pool *store.Pool) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "listen "+runsSignalChannel); err != nil {
		t.Fatalf("listen %s: %v", runsSignalChannel, err)
	}
	return conn
}

// nextRunsSignal is the next notification conn receives. It waits with no bound of its own, until
// the test binary's give-up (testwait.Context): a notification that never comes fails t there with
// missing, which says what the wait was for, and the error that ended the wait.
func nextRunsSignal(t *testing.T, conn *pgx.Conn, missing string) *pgconn.Notification {
	t.Helper()
	notification, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: %v", missing, err)
	}
	return notification
}

// signalBeforeMarker sends the marker on pool, in a transaction of its own, and returns the
// notification conn receives before it, or nil when the marker is the next one. Postgres delivers
// notifications to a listener in commit order, so a signal an action committed before the marker
// comes first, and a transaction still open has sent nothing yet: its signal comes at its commit,
// after the marker's.
func signalBeforeMarker(t *testing.T, pool *store.Pool, conn *pgx.Conn, after string) *pgconn.Notification {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `select pg_notify($1, $2)`, runsSignalChannel, runsSignalMarker); err != nil {
		t.Fatalf("after %s, send the marker on %s: %v", after, runsSignalChannel, err)
	}
	signal := nextRunsSignal(t, conn, fmt.Sprintf("after %s, the marker sent on %s did not arrive", after, runsSignalChannel))
	if signal.Payload == runsSignalMarker {
		return nil
	}
	return signal
}

// requireOneRunsSignal requires conn to receive one notification of issue, and no second one
// before the marker sent on pool after it.
func requireOneRunsSignal(t *testing.T, pool *store.Pool, conn *pgx.Conn, issue, after string) {
	t.Helper()
	signal := nextRunsSignal(t, conn, fmt.Sprintf("after %s, no notification on %s: an open page would never hear of the run", after, runsSignalChannel))
	if signal.Channel != runsSignalChannel || signal.Payload != issue {
		t.Fatalf("after %s, a notification on %s with payload %q, want %s with the issue %s", after, signal.Channel, signal.Payload, runsSignalChannel, issue)
	}
	if again := signalBeforeMarker(t, pool, conn, after); again != nil {
		t.Fatalf("after %s, a second notification on %s with payload %q, want one", after, again.Channel, again.Payload)
	}
}

// requireNoRunsSignal requires conn to receive nothing before the marker sent on pool after the
// action.
func requireNoRunsSignal(t *testing.T, pool *store.Pool, conn *pgx.Conn, after string) {
	t.Helper()
	if signal := signalBeforeMarker(t, pool, conn, after); signal != nil {
		t.Fatalf("after %s, a notification on %s with payload %q, want none", after, signal.Channel, signal.Payload)
	}
}

// TestAStepWriteSignalsItsIssueAtCommit holds the signal rows W-1 to W-3, each on a database of
// its own.
func TestAStepWriteSignalsItsIssueAtCommit(t *testing.T) {
	t.Run("W-1 a write that makes a run signals its issue once, at the commit", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		conn := listenForRuns(t, pool)
		ctx := context.Background()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if _, err := PutStep(ctx, tx, startOf(implementer(uuid.NewString()), minute(0)), daemon, minute(0)); err != nil {
			t.Fatalf("write the run: %v", err)
		}
		// The marker commits while the write is still open, so it comes first unless the write
		// signalled before its commit.
		requireNoRunsSignal(t, pool, conn, "a write that has not committed")
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit the write: %v", err)
		}
		requireOneRunsSignal(t, pool, conn, "LEG-1", "the write's commit")
	})
	t.Run("W-2 the same write again, which sets nothing, and a write rolled back signal nothing", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		conn := listenForRuns(t, pool)
		id := uuid.NewString()
		put(t, pool, startOf(implementer(id), minute(0)), minute(0))
		requireOneRunsSignal(t, pool, conn, "LEG-1", "the run's first write")
		put(t, pool, startOf(implementer(id), minute(0)), minute(0))
		requireNoRunsSignal(t, pool, conn, "the same write again, which sets nothing")

		ctx := context.Background()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the write rolled back: %v", err)
		}
		if _, err := PutStep(ctx, tx, startOf(implementer(uuid.NewString()), minute(1)), daemon, minute(1)); err != nil {
			t.Fatalf("write the run rolled back: %v", err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll the write back: %v", err)
		}
		requireNoRunsSignal(t, pool, conn, "a write rolled back")
	})
	t.Run("W-3 a rating written on a retro's record signals its issue", func(t *testing.T) {
		pool := storetest.Open(t).Pool
		conn := listenForRuns(t, pool)
		id := uuid.NewString()
		put(t, pool, startOf(retroOf(id), minute(0)), minute(0))
		requireOneRunsSignal(t, pool, conn, "LEG-1", "the retro's start")
		put(t, pool, rated(retroOf(id), 4, "The tester found the bug."), minute(3))
		requireOneRunsSignal(t, pool, conn, "LEG-1", "the rating of the retro")
	})
}
