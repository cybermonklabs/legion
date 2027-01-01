package cancel_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

var t0 = time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

func at(seconds int) time.Time { return t0.Add(time.Duration(seconds) * time.Second) }

const claimer = "claimer"

func openPool(t *testing.T) (*store.Pool, context.Context) {
	t.Helper()
	return storetest.Open(t).Pool, t.Context()
}

func delivery(guid string) cancel.Delivery {
	return cancel.Delivery{
		Key: "github." + guid, GUID: guid, Repo: testRepo, Workflow: testWorkflow, Action: cancel.ChecksRequested,
		HeadRef: cancel.QueueRefPrefix + "main/pr-7-" + guid, HeadSHA: "head-" + guid, BaseRef: "refs/heads/main",
		BaseSHA: "base-" + guid, IssuedAt: t0.Add(-time.Second),
	}
}

func record(t *testing.T, db cancel.DB, d cancel.Delivery, receivedAt time.Time) cancel.Recorded {
	t.Helper()
	recorded, err := cancel.RecordEvent(t.Context(), db, d, receivedAt)
	if err != nil {
		t.Fatalf("record %s: %v", d.GUID, err)
	}
	return recorded
}

func claim(t *testing.T, db cancel.DB, now time.Time) cancel.Claimed {
	t.Helper()
	return claimAs(t, db, claimer, now)
}

func claimAs(t *testing.T, db cancel.DB, worker string, now time.Time) cancel.Claimed {
	t.Helper()
	claimed, ok, err := cancel.Claim(t.Context(), db, worker, now, now.Add(30*time.Second), now.Add(time.Minute))
	if err != nil || !ok {
		t.Fatalf("worker %s's claim at %s: %t, %v; want an event", worker, now, ok, err)
	}
	return claimed
}

func refuseClaim(t *testing.T, db cancel.DB, now time.Time, why string) {
	t.Helper()
	refuseClaimAs(t, db, claimer, now, why)
}

func refuseClaimAs(t *testing.T, db cancel.DB, worker string, now time.Time, why string) {
	t.Helper()
	claimed, ok, err := cancel.Claim(t.Context(), db, worker, now, now.Add(30*time.Second), now.Add(time.Minute))
	if err != nil || ok {
		t.Fatalf("worker %s's claim at %s took %+v (%v); want none: %s", worker, now, claimed, err, why)
	}
}

func due(t *testing.T, db cancel.DB, now time.Time) []cancel.Event {
	t.Helper()
	events, err := cancel.DueEvents(t.Context(), db, now)
	if err != nil {
		t.Fatal(err)
	}
	for i := range events {
		events[i] = utc(events[i])
	}
	return events
}

func utc(e cancel.Event) cancel.Event {
	e.IssuedAt, e.ReceivedAt, e.NextDueAt = e.IssuedAt.UTC(), e.ReceivedAt.UTC(), e.NextDueAt.UTC()
	e.ClaimExpiresAt, e.RequestDeadline, e.DecidedAt = e.ClaimExpiresAt.UTC(), e.RequestDeadline.UTC(), e.DecidedAt.UTC()
	for _, snapshot := range []**cancel.RefSnapshot{&e.First, &e.Second} {
		if *snapshot != nil {
			copied := **snapshot
			copied.At = copied.At.UTC()
			*snapshot = &copied
		}
	}
	return e
}

func decision(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var outcome *string
	if err := pool.QueryRow(t.Context(), `select outcome from merge_group_cancel_events where id = $1`, id).Scan(&outcome); err != nil {
		t.Fatalf("read the decision of event %d: %v", id, err)
	}
	if outcome == nil {
		return ""
	}
	return *outcome
}

func calls(t *testing.T, pool *store.Pool, runs ...int64) []cancel.Call {
	t.Helper()
	rows, err := cancel.ReadCalls(t.Context(), pool, testRepo, runs)
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		rows[i] = utcCall(rows[i])
	}
	return rows
}

func utcCall(c cancel.Call) cancel.Call {
	c.AttemptedAt, c.AnsweredAt = c.AttemptedAt.UTC(), c.AnsweredAt.UTC()
	return c
}

func observed(t *testing.T, pool *store.Pool, run int64) cancel.Call {
	t.Helper()
	if rows := calls(t, pool, run); len(rows) == 1 {
		return rows[0]
	}
	return cancel.Call{}
}

func listen(t *testing.T, pool *store.Pool) func() string {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	if _, err := conn.Exec(t.Context(), "listen "+cancel.Channel); err != nil {
		t.Fatalf("listen on %s: %v", cancel.Channel, err)
	}
	return func() string {
		t.Helper()
		ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
		defer stop()
		notification, err := conn.WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("wait for a notification on %s: %v", cancel.Channel, err)
		}
		return notification.Payload
	}
}

func mark(t *testing.T, pool *store.Pool, name string) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `select pg_notify($1, $2)`, cancel.Channel, name); err != nil {
		t.Fatalf("send the marker %s: %v", name, err)
	}
}
