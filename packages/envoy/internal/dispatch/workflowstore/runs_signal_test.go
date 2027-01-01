package workflowstore

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const runsSignalChannel = "dispatch_workflow_runs"

const runsSignalMarker = "marker"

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

func nextRunsSignal(t *testing.T, conn *pgx.Conn, missing string) *pgconn.Notification {
	t.Helper()
	notification, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("%s: %v", missing, err)
	}
	return notification
}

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

func requireOneRunsSignal(t *testing.T, pool *store.Pool, conn *pgx.Conn, issue, after string) {
	t.Helper()
	signal := nextRunsSignal(t, conn, fmt.Sprintf("after %s, no notification on %s: an open page would never hear of the run", after, runsSignalChannel))
	requireSignalOf(t, pool, signal, issue, after)
	if again := signalBeforeMarker(t, pool, conn, after); again != nil {
		t.Fatalf("after %s, a second notification on %s with payload %q, want one", after, again.Channel, again.Payload)
	}
}

func requireSignalOf(t *testing.T, pool *store.Pool, signal *pgconn.Notification, issue, after string) {
	t.Helper()
	if _, err := strconv.ParseInt(signal.Payload, 10, 64); err != nil || signal.Channel != runsSignalChannel {
		t.Fatalf("after %s, a notification on %s with payload %q, want %s with the number of a tuple", after, signal.Channel, signal.Payload, runsSignalChannel)
	}
	if issues, err := IssuesOfSignals(t.Context(), pool, []string{signal.Payload}); err != nil || !slices.Equal(issues, []string{issue}) {
		t.Fatalf("after %s, the number %s stands for %v (%v), want the issue %s", after, signal.Payload, issues, err, issue)
	}
}

func requireNoRunsSignal(t *testing.T, pool *store.Pool, conn *pgx.Conn, after string) {
	t.Helper()
	if signal := signalBeforeMarker(t, pool, conn, after); signal != nil {
		t.Fatalf("after %s, a notification on %s with payload %q, want none", after, signal.Channel, signal.Payload)
	}
}

func TestASignalStandsForItsIssueInEitherForm(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	conn := listenForRuns(t, pool)
	put(t, pool, startOf(implementer(uuid.NewString()), minute(0)), minute(0))
	signal := nextRunsSignal(t, conn, "hear the run's signal")
	for _, row := range []struct {
		what           string
		payloads, want []string
	}{
		{"a number", []string{signal.Payload}, []string{"LEG-1"}},
		{"the key that an older server sends", []string{"LEG-2"}, []string{"LEG-2"}},
		{"both", []string{signal.Payload, "LEG-2"}, []string{"LEG-2", "LEG-1"}},
		{"a number that no tuple has", []string{"9000000000000"}, nil},
		{"nothing", nil, nil},
	} {
		if issues, err := IssuesOfSignals(t.Context(), pool, row.payloads); err != nil || !slices.Equal(issues, row.want) {
			t.Errorf("%s, %q, stands for %q (%v), want %q", row.what, row.payloads, issues, err, row.want)
		}
	}
}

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
		if _, _, err := PutStep(ctx, tx, startOf(implementer(uuid.NewString()), minute(0)), daemon, minute(0)); err != nil {
			t.Fatalf("write the run: %v", err)
		}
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
		if _, _, err := PutStep(ctx, tx, startOf(implementer(uuid.NewString()), minute(1)), daemon, minute(1)); err != nil {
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
