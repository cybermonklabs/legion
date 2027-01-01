//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const hubActsWithin = time.Second

// TestAHubActsOnACommittedEventWhileALowerWriteIsOpen: a write of one issue draws an event id and
// stays open, which holds the safe horizon below every later id. An event of another issue reaches
// its view within a second all the same, in the hub that ran when the write began and in one that
// starts while it is open. Once the write commits, its event reaches the view too, though its id
// lies below the ones that the hub has taken. Until then each hub's position stays below that id.
func TestAHubActsOnACommittedEventWhileALowerWriteIsOpen(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	const held, other = "HUB-4", "HUB-5"
	apitest.SeedLegionBoards(t, handler, database, testserver.NoonToday(), "HUB")
	meter := testwait.StartStallMeter(t)

	watch := func() (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), nil)
		conn, snapshot := openBoard(t, rig)
		rig.Settle(t)
		return rig, conn, snapshot.Body
	}
	titleWithin := func(conn *testserver.FakeLiveConn, body json.RawMessage, committed time.Time, key, title, what string) json.RawMessage {
		t.Helper()
		return requireTitleWithin(t, handler, meter, conn, body, committed, key, title, what)
	}

	first, conn, body := watch()
	open, low := openRetitle(t, database, deps, held, "Held no more")

	patchHubIssue(t, handler, other, map[string]any{"title": "Other, once"})
	committed := time.Now()
	if high := apitest.EventHead(t, database); high <= low {
		t.Fatalf("the event of the open write has the id %d and the committed one %d, want the open one below", low, high)
	}
	titleWithin(conn, body, committed, other, "Other, once", "an event above an open write")
	requireBelowOpenWrite(t, first, apitest.EventHead(t, database), low)
	first.Stop()

	restarted, conn, body := watch()
	patchHubIssue(t, handler, other, map[string]any{"title": "Other, twice"})
	body = titleWithin(conn, body, time.Now(), other, "Other, twice", "an event above an open write, in a hub that started while it was open")
	restarted.Settle(t)
	requireBelowOpenWrite(t, restarted, apitest.EventHead(t, database), low)

	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write that stayed open: %v", err)
	}
	titleWithin(conn, body, time.Now(), held, "Held no more", "the event of the write that was open")
	restarted.RequireNothingSent(t, conn, "the three retitles")
}

func openRetitle(t *testing.T, database *store.Store, deps core.Deps, key, title string) (open pgx.Tx, id int64) {
	t.Helper()
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the write that stays open: %v", err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	event, err := deps.Events.Append(t.Context(), open, core.OwnerEventForTest(core.IssueOwnerForTest(key), "issue.updated", model.Actor{Kind: "user", ID: "alice"},
		model.IssueEventPayload{Issue: model.Issue{Key: key, Title: title, Status: "todo"}}))
	if err != nil {
		t.Fatalf("append the event of the write that stays open: %v", err)
	}
	if _, err := open.Exec(t.Context(), `update issues set title = $2 where key = $1`, key, title); err != nil {
		t.Fatalf("retitle the issue in the write that stays open: %v", err)
	}
	return open, event.ID
}

func requireBelowOpenWrite(t *testing.T, rig *testserver.HubRig, taken, open int64) {
	t.Helper()
	rig.WaitFor(t, 0, fmt.Sprintf("the end of the look that took event %d", taken), func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "events read" && core.DeliveryHubNoteEventIDForTest(&note) >= taken
	})
	if n := rig.Count(0, func(note core.DeliveryHubNoteForTest) bool {
		return core.DeliveryHubNoteWhatForTest(&note) == "events read" && core.DeliveryHubNoteThroughForTest(&note) >= open
	}); n != 0 {
		t.Errorf("%d looks left the hub's position at or above %d, the id of a write that is still open", n, open)
	}
}

// TestAHubThatStartsInAResetLogShowsAnEventThatWasOpen: the event log is reset before a hub starts, or
// between two reads of its start, while the new log's first event is still open and its process's
// safe horizon is still the old log's, which stands above that event. The hub's position stays below
// the open event all the same, and the event reaches the view once its write commits.
func TestAHubThatStartsInAResetLogShowsAnEventThatWasOpen(t *testing.T) {
	t.Parallel()
	for _, reset := range []struct {
		name   string
		within bool
	}{
		{"reset before the start", false},
		{"reset between the start's floor and its read of the events above it", true},
	} {
		t.Run(reset.name, func(t *testing.T) {
			t.Parallel()
			handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
			const held, other = "HUB-4", "HUB-5"
			apitest.SeedLegionBoards(t, handler, database, testserver.NoonToday(), "HUB")
			meter := testwait.StartStallMeter(t)
			gate := storetest.NewStatementGate()
			rig := testserver.HubOnStore(t, handler, database, deps, storetest.TracedStore(t, database, gate), testserver.NewNoonHubClock(), nil)

			horizon := api.DeliveryHubServerForTest(rig.Hub).Horizon()
			old, err := horizon.Await(t.Context())
			if err != nil {
				t.Fatalf("prove the old log's horizon: %v", err)
			}
			conn := testserver.NewFakeLiveConn()
			start := func() {
				rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
			}
			goOn := start
			if reset.within {
				stands, done := make(chan struct{}), make(chan struct{})
				gate.Arm(func(data pgx.TraceQueryStartData) bool {
					return strings.HasPrefix(data.SQL, "select id, created_at from events where id > $1")
				}, func(ctx context.Context, _ *pgx.Conn) {
					close(stands)
					select {
					case <-done:
					case <-ctx.Done():
					}
				})
				start()
				testwait.Receive(t, "the hub's start to have read its floor", stands)
				goOn = func() { close(done) }
			}
			if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
				t.Fatalf("truncate events: %v", err)
			}
			open, low := openRetitle(t, database, deps, held, "Held no more")
			patchHubIssue(t, handler, other, map[string]any{"title": "Other, once"})
			if high, safe := apitest.EventHead(t, database), horizon.Proven(); low >= high || low > old || safe != old {
				t.Fatalf("before the hub goes on, the new log's open event is %d, its newest %d and the horizon %d, want the open one below the newest and a horizon still at the old log's %d, not below the open one", low, high, safe, old)
			}
			goOn()

			body := conn.Snapshot(t, "b").Body
			rig.Settle(t)
			patchHubIssue(t, handler, other, map[string]any{"title": "Other, twice"})
			body = requireTitleWithin(t, handler, meter, conn, body, time.Now(), other, "Other, twice", "an event above an open write of a reset log")
			rig.Settle(t)
			requireBelowOpenWrite(t, rig, apitest.EventHead(t, database), low)

			if err := open.Commit(t.Context()); err != nil {
				t.Fatalf("commit the write that stayed open: %v", err)
			}
			requireTitleWithin(t, handler, meter, conn, body, time.Now(), held, "Held no more", "the event of the reset log's write that was open")
		})
	}
}

func requireTitleWithin(t *testing.T, handler http.Handler, meter *testwait.StallMeter, conn *testserver.FakeLiveConn, body json.RawMessage, committed time.Time, key, title, what string) json.RawMessage {
	t.Helper()
	delta, shown := conn.DeltaSent(t, "b")
	testwait.EndedOnTime(t, meter, what+" on the view", committed, shown, hubActsWithin, 0)
	testserver.RequireBoardTitles(t, "the delta after "+what, delta.Set["columns"], map[string]string{key: title})
	return testserver.RequireLandsOnRead(t, handler, core.LegionBoardViewForTest, body, delta)
}

// TestAHubActsWhileAWriteHoldsTheChangeLog: a write holds the change log's lock and stands at its
// commit. An event of another issue reaches the Legion board, and new Legion facts recompute it,
// within a second all the same, in the hub that ran when the write took the lock and in one that
// starts while it holds it. The write's own change reaches the board once it commits.
func TestAHubActsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	now := testserver.NoonToday()
	apitest.SeedLegionBoards(t, handler, database, now, "HUB")
	board := testserver.LegionView("HUB")
	meter := testwait.StartStallMeter(t)

	watch := func() (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), nil)
		conn, snapshot := openBoard(t, rig)
		rig.Settle(t)
		return rig, conn, snapshot.Body
	}
	actsOnBoth := func(rig *testserver.HubRig, conn *testserver.FakeLiveConn, body json.RawMessage, title string, worked time.Time, hub string) json.RawMessage {
		t.Helper()
		patchHubIssue(t, handler, "HUB-5", map[string]any{"title": title})
		body = requireTitleWithin(t, handler, meter, conn, body, time.Now(), "HUB-5", title, "an event while a write holds the change log, in "+hub)
		rig.Settle(t)
		mark := rig.Mark()
		writeIssueFacts(t, database, "HUB", "HUB-4", "HUB-3", worked, worked.Add(time.Hour), nil)
		committed := time.Now()
		rig.WaitFor(t, mark, "a recompute of the Legion board for the facts that wait, in "+hub, recomputeOfView(t, board))
		testwait.OnTimeWithin(t, meter, "new facts on the Legion board in "+hub, committed, hubActsWithin, 0)
		return body
	}

	first, conn, body := watch()
	write := deliverytest.HoldChangeLog(t, database)
	if _, err := write.Exec(t.Context(), apitest.LogRetitleSQL, "Held at its commit", []string{"HUB-6"}); err != nil {
		t.Fatalf("log a change in the write that holds the change log: %v", err)
	}
	actsOnBoth(first, conn, body, "Other, once", now.Add(-5*time.Hour), "the hub that ran before")
	first.Stop()
	restarted, conn, body := watch()
	body = actsOnBoth(restarted, conn, body, "Other, twice", now.Add(-4*time.Hour), "a hub that started meanwhile")

	if err := write.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write that held the change log: %v", err)
	}
	requireTitleWithin(t, handler, meter, conn, body, time.Now(), "HUB-6", "Held at its commit", "the change of the write that held the log")
	deliverytest.AwaitNoWaitingChange(t, database)
}

// TestAWaitingChangeMarksABoardThatIsBeingRead: a change that waits for the change log's lock has no
// place in the log to compare with a read's. One that commits after the board was read, and before
// that read has ended, makes the board be read once more, and looking at it again makes no further
// read.
func TestAWaitingChangeMarksABoardThatIsBeingRead(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	board := testserver.LegionView("HUB")
	openBoard(t, rig)
	rig.SettlePastQuiet(t)
	deliverytest.HoldChangeLog(t, rig.Database)
	worked := rig.Clock.Now().Add(-5 * time.Hour)
	start := rig.Mark()
	requireReads := func(want int, when string) {
		t.Helper()
		if n := rig.Count(start, recomputeOfView(t, board)); n != want {
			t.Errorf("%s the board was read %d times, want %d", when, n, want)
		}
	}

	point := pause.At(testserver.NoteIs("recompute read"))
	writeIssueFacts(t, rig.Database, "HUB", "HUB-4", "HUB-3", worked, worked.Add(time.Hour), nil)
	rig.PassQuiet(t)
	point.Wait(t, "of the board's read, before it ends")
	writeIssueFacts(t, rig.Database, "HUB", "HUB-8", "HUB-3", worked, worked.Add(time.Hour), nil)
	core.DeliveryHubCatchUpNowForTest(rig.Hub)
	point.proceed()
	rig.SettlePastQuiet(t)
	requireReads(2, "after a change that waits committed during the board's read")
	rig.SettlePastQuiet(t)
	requireReads(2, "after another look at the changes that wait")
}

// TestAHubBehindTheLogGoesOnFromItsPosition: more events than one read takes commit while the hub's
// intake is held. The hub then takes each of them once, in the order of their ids, and recomputes
// only the view whose issue one of them changed. It does not start again in the log.
func TestAHubBehindTheLogGoesOnFromItsPosition(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB", "OTHER")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("o", testserver.LegionView("OTHER")))
	held := conn.FirstSnapshots(t, "b", "o")["b"].Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("event"))
	testcleanup.Add(t, point.proceed)
	unread := core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{})
	first := testserver.AppendHubEvent(t, rig, unread)
	point.Wait(t, "event")
	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Ship the widgets"})
	last := testserver.AppendHubEvents(t, rig, 1200, unread)
	var committed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where id >= $1`, first.ID).Scan(&committed); err != nil {
		t.Fatalf("count the events that the hub is behind: %v", err)
	}
	point.proceed()
	rig.WaitForEventCursor(t, last.ID, "the events that committed while the intake was held")
	rig.PassQuiet(t)

	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the retitle", delta.Set["columns"], map[string]string{"HUB-4": "Ship the widgets"})
	landsOnBoard(t, rig, held, delta)
	rig.RequireNothingSentPastQuiet(t, conn, "the retitled issue's delta")
	applied := rig.EventsApplied(start)
	if len(applied) != committed || !slices.IsSorted(applied) || len(slices.Compact(slices.Clone(applied))) != committed {
		t.Fatalf("the hub applied %d events, want each of the %d from %d to %d once and in order", len(applied), committed, first.ID, last.ID)
	}
	if n := rig.RecomputesSince(start); n != 1 {
		t.Fatalf("the hub recomputed %d views, want the one that shows the retitled issue", n)
	}
	if n := rig.Count(start, testserver.NoteIs("events seeded")); n != 0 {
		t.Fatalf("the hub started again in the log %d times, want none", n)
	}
}

// TestAHubReadsOnPastTheLargestFourByteEventID: Postgres gives a parameter compared with a bare
// number the type integer, which holds no id above 2,147,483,647.
func TestAHubReadsOnPastTheLargestFourByteEventID(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	openBoard(t, rig)
	rig.Settle(t)
	if _, err := rig.Database.Pool.Exec(t.Context(), `select setval('events_id_seq', $1)`, int64(math.MaxInt32)); err != nil {
		t.Fatalf("move the event ids on: %v", err)
	}
	event := core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{})
	for _, which := range []string{"first", "second"} {
		appended := testserver.AppendHubEvent(t, rig, event)
		if appended.ID <= math.MaxInt32 {
			t.Fatalf("the %s event has the id %d, want one above %d", which, appended.ID, math.MaxInt32)
		}
		rig.WaitForEventCursor(t, appended.ID, "the "+which+" event above the largest four-byte id")
	}
}

// TestAHubPageAboveManyTakenEventsIsReadInTime reads above 40,000 events that the hub took while a
// write below them stayed open. It reads under the generic plan that Postgres settles on for a
// prepared statement, which a first call does not show.
func TestAHubPageAboveManyTakenEventsIsReadInTime(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seed := func(count int) []model.Event {
		t.Helper()
		pastTriggers, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		defer pastTriggers.Rollback(t.Context())
		if _, err := pastTriggers.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		rows, err := pastTriggers.Query(t.Context(), `
			insert into events (seq, type, actor, payload, notify)
			select 0, 'test.seeded', '{"kind":"system","id":"test"}', '{}', false from generate_series(1, $1::int)
			returning id, created_at`, count)
		if err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		seeded, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event model.Event, err error) {
			return event, row.Scan(&event.ID, &event.CreatedAt)
		})
		if err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		if err := pastTriggers.Commit(t.Context()); err != nil {
			t.Fatalf("seed %d events: %v", count, err)
		}
		return seeded
	}
	var log core.HubEventLogForTest
	taken := core.HubEventLogTakenForTest(&log)
	for _, event := range seed(40_000) {
		taken.Take(event.ID, event.CreatedAt)
	}
	*core.HubEventLogPositionForTest(&log) = taken.IDs()[0] - 1
	untaken := seed(3)
	limited := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.RuntimeParams["plan_cache_mode"] = "force_generic_plan"
		config.ConnConfig.RuntimeParams["statement_timeout"] = "2s"
	})
	hub := api.NewDeliveryHubForTest(testserver.DirectServer(core.Deps{Store: limited}), t.Context(), nil)
	page, err := core.DeliveryHubEventPageForTest(hub, t.Context(), &log)
	if err != nil {
		t.Fatalf("read the page above %d taken events: %v", len(taken.IDs()), err)
	}
	same := func(read, want model.Event) bool { return read.ID == want.ID }
	if !slices.EqualFunc(page, untaken, same) {
		t.Errorf("the page above the taken events holds %d events, want the %d untaken", len(page), len(untaken))
	}
}

// TestAReadThatGoesOnFailingHasOneRetryWaiting: the hub looks again on every wake, so reads that go
// on failing must not each leave a retry behind.
func TestAReadThatGoesOnFailingHasOneRetryWaiting(t *testing.T) {
	t.Parallel()
	clock := testserver.NewStillHubClock()
	inbox := core.NewHubInboxForTest(core.HubInboxFieldsForTest{Filled: make(chan struct{}, 1)})
	asked := core.HubInboxHeardForTest(inbox)
	events, changes := core.HubHeardEventsForTest(asked), core.HubHeardChangesForTest(asked)
	if !core.HubInboxRetryForTest(inbox, clock, events) || core.HubInboxRetryForTest(inbox, clock, events) {
		t.Fatal("two failed reads of the events must leave one retry waiting")
	}
	if !core.HubInboxRetryForTest(inbox, clock, changes) {
		t.Fatal("a failed read of the changes has no retry, because one of the events waits")
	}
	clock.Advance(time.Second)
	heard := core.HubInboxTakeForTest(inbox)
	if !*core.HubHeardEventsForTest(&heard) || !*core.HubHeardChangesForTest(&heard) {
		t.Fatalf("a second after both reads failed the inbox asks for %+v, want a read of the events and one of the changes", heard)
	}
	if !core.HubInboxRetryForTest(inbox, clock, events) {
		t.Fatal("a read that fails after its retry ran must have another")
	}
}

// TestASlowViewDelaysNoOther holds one view's read open until the other views have shown their
// changes, or for five seconds after the last of them committed. Meanwhile the issue of each of four
// other views changes once, and each view shows its change within a second of the commit. Each view
// is the board of a project of its own, so it shows no issue of another view's.
func TestASlowViewDelaysNoOther(t *testing.T) {
	t.Parallel()
	const heldFor = 5 * time.Second
	var slow string
	var armed atomic.Bool
	reading := make(chan struct{})
	held, release := context.WithCancel(t.Context())
	defer release()
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe, lifetime := *core.DeliveryHubObserveForTest(hub), core.DeliveryHubLifetimeForTest(hub)
		*core.DeliveryHubObserveForTest(hub) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteViewForTest(&note) == slow && armed.CompareAndSwap(true, false) {
				close(reading)
				select {
				case <-held.Done():
				case <-lifetime.Done():
				}
			}
		}
	})
	projects := []string{"HUBA", "HUBB", "HUBC", "HUBD", "HUBE"}
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), projects...)
	slow = keyOfView(t, testserver.LegionView(projects[0]), projects[1:]...)
	type page struct {
		issue string
		conn  *testserver.FakeLiveConn
		body  json.RawMessage
	}
	pages := make([]page, len(projects))
	for n, project := range projects {
		conn := testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView(project)))
		pages[n] = page{issue: project + "-4", conn: conn, body: conn.Snapshot(t, "b").Body}
	}
	rig.Settle(t)
	meter := testwait.StartStallMeter(t)

	armed.Store(true)
	patchHubIssue(t, rig.Handler, pages[0].issue, map[string]any{"title": "Slow"})
	testwait.Receive(t, "the slow view's read", reading)
	committed := make([]time.Time, len(pages))
	for n := 1; n < len(pages); n++ {
		patchHubIssue(t, rig.Handler, pages[n].issue, map[string]any{"title": "Changed"})
		committed[n] = time.Now()
	}
	heldUntil := time.Now().Add(heldFor)
	time.AfterFunc(heldFor, release)
	deltas := make([]core.DeliveryLiveDelta, len(pages))
	for n := 1; n < len(pages); n++ {
		delta, shown := pages[n].conn.DeltaSent(t, "b")
		testwait.EndedOnTime(t, meter, "the change of view "+strconv.Itoa(n)+" beside a view whose read is held", committed[n], shown, hubActsWithin, 0)
		if shown.After(heldUntil) {
			t.Fatalf("view %d showed its change %v after the slow view's read could end", n, shown.Sub(heldUntil))
		}
		deltas[n] = delta
	}
	release()
	for n := 1; n < len(pages); n++ {
		testserver.RequireBoardTitles(t, "the delta of view "+strconv.Itoa(n), deltas[n].Set["columns"], map[string]string{pages[n].issue: "Changed"})
		landsOnBoard(t, rig, pages[n].body, deltas[n])
	}
	testserver.RequireBoardTitles(t, "the slow view's delta", pages[0].conn.Delta(t, "b").Set["columns"], map[string]string{pages[0].issue: "Slow"})
}
