//go:build testhooks

package delivery_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
)

// TestAChangeACrashLeftPendingWakesASubscribedViewOnceTheBootDrains: a Legion facts write killed
// between its commit and its drain leaves its change row in the change log's outbox, and the
// notification its commit sent reached no hub. The row alone wakes nothing: a live Legion board
// of its project is not recomputed. The boot of the next server drains the outbox before it
// serves (cmd/dispatch's main calls delivery.DrainPending), and its drain's notification wakes
// the hub, which reads the moved change and recomputes the board; the time from the drain to the
// recompute is recorded. A pending row left by a writer killed between its commit and its drain
// is moved by the next drain of any process, or else by the next process's boot before it serves
// (delivery.DrainPending states the bound); this test drives the boot's.
// If this test fails because it is brittle, delete it.
func TestAChangeACrashLeftPendingWakesASubscribedViewOnceTheBootDrains(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	apitest.NameLegionDaemon(t, rig.Handler, "HUB", "http://legion-hub.invalid:13370")
	apitest.SeedLegionBoard(t, rig.Database, "HUB", rig.Clock.Now())
	frame := testserver.LegionView("HUB")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", frame))
	conn.Snapshot(t, "b")
	rig.SettleConnected(t)

	mark := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into delivery_changes_pending (kind, repo, ref) values ('issue_facts', 'HUB', 'HUB-1')
	`); err != nil {
		t.Fatalf("leave a pending change as a crash between commit and drain leaves it: %v", err)
	}
	const later = "OTHER"
	notified := func(channel string) func(core.DeliveryHubNoteForTest) bool {
		return func(note core.DeliveryHubNoteForTest) bool {
			return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == channel
		}
	}
	if _, err := rig.Database.Pool.Exec(t.Context(), `select pg_notify($1, $2)`, legion.StateChannel, later); err != nil {
		t.Fatalf("notify the hub's listener of a project with no view: %v", err)
	}
	rig.WaitFor(t, mark, "the hub hearing the notification sent after the pending change's commit", func(note core.DeliveryHubNoteForTest) bool {
		return notified(legion.StateChannel)(note) && core.DeliveryHubNotePayloadForTest(&note) == later
	})
	heard, woken, owed := rig.Count(mark, notified(delivery.ChangesChannel)), rig.Count(mark, recomputeOfView(t, frame)), rig.OwesView(keyOfView(t, frame))
	if heard != 0 || woken != 0 || owed != "" {
		t.Fatalf("before any drain the hub heard %d changes, recomputed the Legion board %d times and owes it %q, so this test cannot tell what woke it", heard, woken, owed)
	}

	drained := time.Now()
	moved, err := delivery.DrainPending(t.Context(), rig.Database.Pool)
	if err != nil || moved != 1 {
		t.Fatalf("the boot's drain moved %d, %v; want the one pending change", moved, err)
	}
	rig.WaitFor(t, mark, "recompute of the Legion board after the boot's drain", recomputeOfView(t, frame))
	woke := time.Since(drained)
	var left int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes_pending`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("%d changes are still pending after the boot's drain", left)
	}
	t.Logf("the pending change woke nothing until the boot's drain moved it; the board's recompute began %s after the drain (the hub waits %s of quiet before a recompute)",
		woke.Round(time.Millisecond), core.ViewQuietForTest)
}

// TestTheHubDrainsBeforeItReadsTheLog: a Legion facts write leaves its change row in
// delivery_changes_pending until a drain moves it into delivery_changes, and the hub drains the
// outbox itself before each read of the change log (deliveryHub.catchUpChanges calls
// delivery.DrainPending). So a pending issue_facts row whose writer did not drain it still moves
// into the change log when the hub wakes to read, and marks the subscribed `legion` view of that
// project, which recomputes, with no drain by hand.
//
// The listener is blind here (dial refuses every connection), so nothing wakes the hub while the
// row sits in the outbox and the test sees the row still pending before catchUpNow wakes it.
// Negative control: remove delivery.DrainPending from deliveryHub.catchUpChanges; catchUpNow
// leaves the row in delivery_changes_pending and recomputes nothing.
func TestTheHubDrainsBeforeItReadsTheLog(t *testing.T) {
	t.Parallel()
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
		(*core.DeliveryHubDialForTest(hub)) = func(context.Context) (*pgx.Conn, error) { return nil, context.DeadlineExceeded }
	})
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	apitest.NameLegionDaemon(t, rig.Handler, "HUB", "http://legion-hub.invalid:13370")
	now := rig.Clock.Now()
	apitest.SeedLegionBoard(t, rig.Database, "HUB", now)

	frame := testserver.LegionView("HUB")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", frame))
	conn.Snapshot(t, "b")
	rig.Settle(t)

	workedAt := now.Add(-5 * time.Hour)
	writeIssueFacts(t, rig.Database, "HUB", "HUB-4", "HUB-3", workedAt, workedAt.Add(time.Hour), nil)
	var pending, logged int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select (select count(*) from delivery_changes_pending where kind = 'issue_facts' and repo = 'HUB' and ref = 'HUB-4'),
		       (select count(*) from delivery_changes where kind = 'issue_facts' and repo = 'HUB' and ref = 'HUB-4')
	`).Scan(&pending, &logged); err != nil {
		t.Fatalf("count pending and logged changes before the hub wakes: %v", err)
	}
	if pending != 1 || logged != 0 {
		t.Fatalf("before the hub wakes: %d pending and %d logged for HUB-4, want 1 pending and 0 logged", pending, logged)
	}

	mark := rig.Mark()
	core.DeliveryHubCatchUpNowForTest(rig.Hub)

	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from delivery_changes_pending`).Scan(&pending); err != nil {
		t.Fatalf("count pending changes after the hub woke: %v", err)
	}
	if pending != 0 {
		t.Fatalf("%d changes are still pending after the hub woke to read the log: the hub did not drain the outbox first", pending)
	}
	rig.WaitFor(t, mark, "recompute of the Legion board after the hub drained the outbox", recomputeOfView(t, frame))
	t.Log("the hub drained the pending issue_facts change before reading the log and recomputed the subscribed legion view")
}
