package workflowstore

import (
	"context"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const plansSignalChannel = "dispatch_workflow_plans"

func listenForPlans(t *testing.T, pool *store.Pool) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect a listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "listen "+plansSignalChannel); err != nil {
		t.Fatalf("listen %s: %v", plansSignalChannel, err)
	}
	return conn
}

func requirePlansSignals(t *testing.T, conn *pgx.Conn, pool *store.Pool, after string, want ...string) {
	t.Helper()
	mark := "the mark after " + after
	if _, err := pool.Exec(t.Context(), `select pg_notify($1, $2)`, plansSignalChannel, mark); err != nil {
		t.Fatalf("send %q on %s: %v", mark, plansSignalChannel, err)
	}
	for _, expected := range append(want, mark) {
		signal, err := conn.WaitForNotification(testwait.Context(t))
		if err != nil {
			t.Fatalf("after %s, wait for %q on %s: %v", after, expected, plansSignalChannel, err)
		}
		if expected != mark {
			requireSignalOf(t, pool, signal, plansSignalChannel, expected, after)
		} else if signal.Channel != plansSignalChannel || signal.Payload != mark {
			t.Fatalf("after %s, the next notification is on %s with payload %q, want the mark on %s (want %q, then the mark)",
				after, signal.Channel, signal.Payload, plansSignalChannel, want)
		}
	}
}

func TestASignalStandsForItsIssueInEitherForm(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	conn := listenForPlans(t, pool)
	putPlan(t, pool, defaultPlan(uuid.NewString(), "LEG-1", 1), minute(0))
	signal, err := conn.WaitForNotification(testwait.Context(t))
	if err != nil {
		t.Fatalf("hear the plan's signal: %v", err)
	}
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

func TestAPlanWriteSignalsItsIssueAtCommit(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	conn := listenForPlans(t, pool)
	ctx := t.Context()
	id := uuid.NewString()

	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, _, err := PutPlan(ctx, tx, defaultPlan(id, "LEG-1", 1), daemon, minute(0)); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	requirePlansSignals(t, conn, pool, "a write that has not committed")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the write: %v", err)
	}
	requirePlansSignals(t, conn, pool, "the write's commit", "LEG-1")

	putPlan(t, pool, defaultPlan(id, "LEG-1", 1), minute(1))
	requirePlansSignals(t, conn, pool, "the same write again, which appends nothing")

	rolledBack, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the write rolled back: %v", err)
	}
	if _, _, err := PutPlan(ctx, rolledBack, defaultPlan(uuid.NewString(), "LEG-2", 1), daemon, minute(2)); err != nil {
		t.Fatalf("write the plan rolled back: %v", err)
	}
	if err := rolledBack.Rollback(ctx); err != nil {
		t.Fatalf("roll the write back: %v", err)
	}
	requirePlansSignals(t, conn, pool, "a write rolled back")

	putPlan(t, pool, PlanWrite{
		ID: id, Issue: "LEG-1", Generation: new(int64(1)), Source: new(PlanSourceOwner),
		Document: PlanDocument{ArtifactID: uuid.NewString(), Version: 1},
		Tasks:    []PlanTask{{ID: "work", Steps: []string{"implementer", "reviewer", "acceptance:owner"}}},
	}, minute(3))
	requirePlansSignals(t, conn, pool, "the owner's version 1, which replaces the default plan's fact", "LEG-1")
}
