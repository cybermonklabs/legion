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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliverytest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
	apitest.SeedHubSettings(t, database)
	held := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Held"})
	other := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Other"})
	apitest.UpsertPR(t, database, prNaming(1, testserver.NoonToday().Add(-3*time.Hour), held))
	apitest.UpsertPR(t, database, prNaming(2, testserver.NoonToday().Add(-2*time.Hour), other))
	meter := testwait.StartStallMeter(t)

	watch := func() (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), nil)
		conn := testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
		body := conn.Snapshot(t, "t").Body
		rig.Settle(t)
		return rig, conn, body
	}
	titleWithin := func(conn *testserver.FakeLiveConn, body json.RawMessage, committed time.Time, key, title, what string) json.RawMessage {
		t.Helper()
		return requireTitleWithin(t, handler, database, meter, conn, body, committed, key, title, what)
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
			apitest.SeedHubSettings(t, database)
			held := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Held"})
			other := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Other"})
			apitest.UpsertPR(t, database, prNaming(1, testserver.NoonToday().Add(-3*time.Hour), held))
			apitest.UpsertPR(t, database, prNaming(2, testserver.NoonToday().Add(-2*time.Hour), other))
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
				rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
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

			body := conn.Snapshot(t, "t").Body
			rig.Settle(t)
			patchHubIssue(t, handler, other, map[string]any{"title": "Other, twice"})
			body = requireTitleWithin(t, handler, database, meter, conn, body, time.Now(), other, "Other, twice", "an event above an open write of a reset log")
			rig.Settle(t)
			requireBelowOpenWrite(t, rig, apitest.EventHead(t, database), low)

			if err := open.Commit(t.Context()); err != nil {
				t.Fatalf("commit the write that stayed open: %v", err)
			}
			requireTitleWithin(t, handler, database, meter, conn, body, time.Now(), held, "Held no more", "the event of the reset log's write that was open")
		})
	}
}

func requireTitleWithin(t *testing.T, handler http.Handler, database *store.Store, meter *testwait.StallMeter, conn *testserver.FakeLiveConn, body json.RawMessage, committed time.Time, key, title, what string) json.RawMessage {
	t.Helper()
	delta := conn.Delta(t, "t")
	testwait.OnTimeWithin(t, meter, what+" on the view", committed, hubActsWithin, 0)
	return requireTitleDelta(t, handler, database, body, delta, key, title, what)
}

func requireTitleDelta(t *testing.T, handler http.Handler, database *store.Store, body json.RawMessage, delta core.DeliveryLiveDelta, key, title, what string) json.RawMessage {
	t.Helper()
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != title {
		t.Fatalf("after %s the delta's issue_titles = %v, want %s titled %q", what, got, key, title)
	}
	return testserver.RequireLandsOnRead(t, handler, database, core.DeliveryLiveTimelineForTest, body, delta, "")
}

func traceChangeLogHub(t *testing.T, name string) func(*core.DeliveryHubForTest) {
	t.Helper()
	type phase struct {
		at   time.Time
		note core.DeliveryHubNoteForTest
	}
	var mu sync.Mutex
	var phases []phase
	t.Cleanup(func() {
		mu.Lock()
		recorded := slices.Clone(phases)
		mu.Unlock()
		for _, entry := range recorded {
			note := &entry.note
			t.Logf("hub phase in %s at %s: %s view=%q cause=%q event=%d through=%d",
				name, entry.at.UTC().Format(time.RFC3339Nano), core.DeliveryHubNoteWhatForTest(note),
				core.DeliveryHubNoteViewForTest(note), core.DeliveryHubNoteCauseForTest(note),
				core.DeliveryHubNoteEventIDForTest(note), core.DeliveryHubNoteThroughForTest(note))
		}
	})
	return func(hub *core.DeliveryHubForTest) {
		hook := core.DeliveryHubObserveForTest(hub)
		observe := *hook
		*hook = func(note core.DeliveryHubNoteForTest) {
			at := time.Now()
			switch core.DeliveryHubNoteWhatForTest(&note) {
			case "event", "events read", "recompute begin", "recompute read", "recompute end":
				mu.Lock()
				phases = append(phases, phase{at: at, note: note})
				mu.Unlock()
			}
			observe(note)
		}
	}
}

func timeChangeLogDelta(t *testing.T, conn *testserver.FakeLiveConn, what string, written time.Time) (core.DeliveryLiveDelta, time.Time) {
	t.Helper()
	var received time.Time
	defer func() {
		if received.IsZero() {
			t.Logf("timeline frame for %s: writer returned at %s, no frame received by %s",
				what, written.UTC().Format(time.RFC3339Nano), time.Now().UTC().Format(time.RFC3339Nano))
		}
	}()
	frame := testwait.Receive(t, "a delta of t", conn.Frames)
	received = time.Now()
	t.Logf("timeline frame for %s: writer returned at %s, hub sent at %s, test received at %s",
		what, written.UTC().Format(time.RFC3339Nano), frame.At.UTC().Format(time.RFC3339Nano), received.UTC().Format(time.RFC3339Nano))
	delta, ok := frame.Frame.(core.DeliveryLiveDelta)
	if !ok || delta.Sub != "t" {
		raw, _ := json.Marshal(frame.Frame)
		t.Fatalf("frame = %s, want a delta of t", raw)
	}
	return delta, frame.At
}

// TestAHubActsWhileAWriteHoldsTheChangeLog: a pull request's write holds the change log's lock and
// stands at its commit. The hub sends another issue's event to the view, and new Legion facts
// recompute the board, within a second in both the running hub and one that starts during the hold.
// The hub sends the held write's own change once it commits.
// The hub can send a frame before the writer returns, or while the test goroutine is off CPU.
func TestAHubActsWhileAWriteHoldsTheChangeLog(t *testing.T) {
	t.Parallel()
	const project = "BOARD"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedHubSettings(t, database)
	credited := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Credited"})
	other := testserver.CreateHubIssue(t, handler, map[string]any{"title": "Other"})
	apitest.SeedLegionProjects(t, handler, project)
	apitest.NameLegionDaemon(t, handler, project, "http://legion-hub.internal:13370")
	now := testserver.NoonToday()
	apitest.SeedLegionBoard(t, database, project, now)
	pr := apitest.HubPR(1, now.Add(-3*time.Hour))
	apitest.UpsertPR(t, database, pr)
	apitest.UpsertPR(t, database, prNaming(2, now.Add(-2*time.Hour), other))
	board := testserver.LegionView(project)
	meter := testwait.StartStallMeter(t)

	watch := func(name string) (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), traceChangeLogHub(t, name))
		conn, onBoard := testserver.NewFakeLiveConn(), testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
		rig.Hub.Subscribe(onBoard, testserver.SubscribeFrame("b", board))
		body := conn.Snapshot(t, "t").Body
		onBoard.Snapshot(t, "b")
		rig.Settle(t)
		return rig, conn, body
	}
	actsOnBoth := func(rig *testserver.HubRig, conn *testserver.FakeLiveConn, body json.RawMessage, title string, worked time.Time, hub string) json.RawMessage {
		t.Helper()
		patchHubIssue(t, handler, other, map[string]any{"title": title})
		committed := time.Now()
		what := "an event while a write holds the change log, in " + hub
		delta, sent := timeChangeLogDelta(t, conn, what, committed)
		testwait.OnTimeBetween(t, meter, "send to the view for "+what, committed, sent, hubActsWithin, 0)
		body = requireTitleDelta(t, handler, database, body, delta, other, title, what)
		mark := rig.Mark()
		writeIssueFacts(t, database, project, project+"-4", project+"-3", worked, worked.Add(time.Hour), nil)
		committed = time.Now()
		rig.WaitFor(t, mark, "a recompute of the Legion board for the facts that wait, in "+hub, recomputeOfView(t, board, "HUB"))
		testwait.OnTimeWithin(t, meter, "new facts on the Legion board in "+hub, committed, hubActsWithin, 0)
		return body
	}

	const runningHub = "the hub that ran before"
	const restartedHub = "a hub that started meanwhile"
	first, conn, body := watch(runningHub)
	write := deliverytest.HoldPullRequestWrite(t, database, pr, credited)
	actsOnBoth(first, conn, body, "Other, once", now.Add(-5*time.Hour), runningHub)
	first.Stop()
	restarted, conn, body := watch(restartedHub)
	body = actsOnBoth(restarted, conn, body, "Other, twice", now.Add(-4*time.Hour), restartedHub)

	write.Commit(t)
	committed := time.Now()
	const releasedChange = "the change of the write that held the log"
	delta, sent := timeChangeLogDelta(t, conn, releasedChange, committed)
	testwait.OnTimeBetween(t, meter, "send to the view for "+releasedChange, committed, sent, hubActsWithin, 0)
	if got := testserver.LiveUpsertIDs(t, delta, "prs"); !slices.Equal(got, []string{"acme/widgets#1"}) {
		t.Errorf("after the write that held the log commits the delta upserts %v, want its pull request", got)
	}
	testserver.RequireLandsOnRead(t, handler, database, core.DeliveryLiveTimelineForTest, body, delta, "")
	deliverytest.AwaitNoWaitingChange(t, database)
}

// TestAWaitingChangeMarksABoardThatIsBeingRead: a change that waits for the change log's lock has no
// place in the log to compare with a read's. One that commits after the board was read, and before
// that read has ended, makes the board be read once more, and looking at it again makes no further
// read.
func TestAWaitingChangeMarksABoardThatIsBeingRead(t *testing.T) {
	t.Parallel()
	const project = "HUB"
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionProjects(t, rig.Handler, project)
	apitest.NameLegionDaemon(t, rig.Handler, project, "http://legion-hub.internal:13370")
	apitest.SeedLegionBoard(t, rig.Database, project, rig.Clock.Now())
	board := testserver.LegionView(project)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", board))
	conn.Snapshot(t, "b")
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
	writeIssueFacts(t, rig.Database, project, "HUB-4", "HUB-3", worked, worked.Add(time.Hour), nil)
	rig.PassQuiet(t)
	point.Wait(t, "of the board's read, before it ends")
	writeIssueFacts(t, rig.Database, project, "HUB-8", "HUB-3", worked, worked.Add(time.Hour), nil)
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
	apitest.SeedHubSettings(t, rig.Database)
	key := testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Ship widgets"})
	apitest.UpsertPR(t, rig.Database, prNaming(1, rig.Clock.Now().Add(-3*time.Hour), key))
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("p", testserver.LivePipelineView(nil)))
	held := conn.FirstSnapshots(t, "t", "p")["t"].Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("event"))
	testcleanup.Add(t, point.proceed)
	unread := core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{})
	first := testserver.AppendHubEvent(t, rig, unread)
	point.Wait(t, "event")
	patchHubIssue(t, rig.Handler, key, map[string]any{"title": "Ship the widgets"})
	last := testserver.AppendHubEvents(t, rig, 1200, unread)
	var committed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where id >= $1`, first.ID).Scan(&committed); err != nil {
		t.Fatalf("count the events that the hub is behind: %v", err)
	}
	point.proceed()
	rig.WaitForEventCursor(t, last.ID, "the events that committed while the intake was held")
	rig.PassQuiet(t)

	delta := conn.Delta(t, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[key] != "Ship the widgets" {
		t.Fatalf("the delta's issue_titles = %v, want %s retitled", got, key)
	}
	testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, held, delta, "")
	rig.RequireNothingSentPastQuiet(t, conn, "the retitled issue's delta")
	applied := rig.EventsApplied(start)
	if len(applied) != committed || !slices.IsSorted(applied) || len(slices.Compact(slices.Clone(applied))) != committed {
		t.Fatalf("the hub applied %d events, want each of the %d from %d to %d once and in order", len(applied), committed, first.ID, last.ID)
	}
	if n := rig.RecomputesSince(start); n != 1 {
		t.Fatalf("the hub recomputed %d views, want the one that names the retitled issue", n)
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
	apitest.SeedHubSettings(t, rig.Database)
	testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Hold the project"})
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("t", testserver.PresetView(core.DeliveryLiveTimelineForTest, 7, "")))
	conn.Snapshot(t, "t")
	rig.Settle(t)
	if _, err := rig.Database.Pool.Exec(t.Context(), `select setval('events_id_seq', $1)`, int64(math.MaxInt32)); err != nil {
		t.Fatalf("move the event ids on: %v", err)
	}
	event := core.OwnerEventForTest(core.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{})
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
	events := func(heard *core.HubHeardForTest) { *core.HubHeardEventsForTest(heard) = true }
	if !core.HubInboxRetryForTest(inbox, clock, "events", events) || core.HubInboxRetryForTest(inbox, clock, "events", events) {
		t.Fatal("two failed reads of the events must leave one retry waiting")
	}
	if !core.HubInboxRetryForTest(inbox, clock, "changes", func(heard *core.HubHeardForTest) { *core.HubHeardChangesForTest(heard) = true }) {
		t.Fatal("a failed read of the changes has no retry, because one of the events waits")
	}
	clock.Advance(time.Second)
	heard := core.HubInboxTakeForTest(inbox)
	if !*core.HubHeardEventsForTest(&heard) || !*core.HubHeardChangesForTest(&heard) {
		t.Fatalf("a second after both reads failed the inbox asks for %+v, want a read of the events and one of the changes", heard)
	}
	if !core.HubInboxRetryForTest(inbox, clock, "events", events) {
		t.Fatal("a read that fails after its retry ran must have another")
	}
}

// TestASlowViewDelaysNoOther holds one view's read open for five seconds. Meanwhile the issue of
// each of four other views changes once, and each view shows its change within a second of the
// commit. Each view covers a day of its own, whose one pull request a deploy of that day ships, so
// it names one issue that no other view names.
func TestASlowViewDelaysNoOther(t *testing.T) {
	t.Parallel()
	const heldFor = 5 * time.Second
	var slow string
	var armed, released atomic.Bool
	reading := make(chan struct{})
	rig := testserver.NewHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe, lifetime := *core.DeliveryHubObserveForTest(hub), core.DeliveryHubLifetimeForTest(hub)
		*core.DeliveryHubObserveForTest(hub) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute position" && core.DeliveryHubNoteViewForTest(&note) == slow && armed.CompareAndSwap(true, false) {
				close(reading)
				select {
				case <-time.After(heldFor):
				case <-lifetime.Done():
				}
				released.Store(true)
			}
		}
	})
	apitest.SeedHubSettings(t, rig.Database)
	type page struct {
		issue string
		conn  *testserver.FakeLiveConn
		body  json.RawMessage
	}
	pages := make([]page, 5)
	views := make([]core.DeliveryLiveView, len(pages))
	for n := range pages {
		day := rig.Clock.Now().Add(-time.Duration(n+2) * 24 * time.Hour)
		pages[n] = page{issue: testserver.CreateHubIssue(t, rig.Handler, map[string]any{"title": "Issue " + strconv.Itoa(n)}), conn: testserver.NewFakeLiveConn()}
		apitest.UpsertPR(t, rig.Database, prNaming(n+1, day.Add(time.Hour), pages[n].issue))
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			with shipping as (
				insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by)
				values ('acme/widgets', 'delivery', $2, $3, 'route', '{"kind":"user","id":"alice"}') returning id
			)
			insert into pull_request_deploys (repo, number, merge_sha, deploy_id) select 'acme/widgets', $1, $2, id from shipping`,
			n+1, fmt.Sprintf("%040x", n+1), day.Add(3*time.Hour)); err != nil {
			t.Fatalf("ship the pull request of day %d on that day: %v", n, err)
		}
		views[n] = testserver.TimelineRange(day, day.Add(4*time.Hour), "")
	}
	spec, refusal := core.ParseDeliveryLiveViewForTest(views[0])
	if refusal != nil {
		t.Fatalf("read the slow view: %+v", refusal)
	}
	slow = core.DeliveryLiveSpecKeyForTest(&spec)
	for n := range pages {
		rig.Hub.Subscribe(pages[n].conn, testserver.SubscribeFrame("t", views[n]))
		pages[n].body = pages[n].conn.Snapshot(t, "t").Body
		if n > 0 {
			pages[n].conn.Freshness(t, "the verdict after the snapshot")
		}
		var named struct {
			Titles map[string]string `json:"issue_titles"`
		}
		if err := json.Unmarshal(pages[n].body, &named); err != nil || len(named.Titles) != 1 || named.Titles[pages[n].issue] == "" {
			t.Fatalf("view %d names the issues %v (%v), want %s alone", n, named.Titles, err, pages[n].issue)
		}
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
	deltas := make([]core.DeliveryLiveDelta, len(pages))
	for n := 1; n < len(pages); n++ {
		deltas[n] = pages[n].conn.Delta(t, "t")
		testwait.OnTimeWithin(t, meter, "the change of view "+strconv.Itoa(n)+" beside a view whose read is held", committed[n], hubActsWithin, 0)
	}
	if released.Load() {
		t.Fatal("the slow view's read ended before the other views had shown their changes")
	}
	for n := 1; n < len(pages); n++ {
		if got := liveMapValues(t, deltas[n], "issue_titles"); got[pages[n].issue] != "Changed" {
			t.Fatalf("view %d's delta has issue_titles %v, want %s retitled", n, got, pages[n].issue)
		}
		testserver.RequireLandsOnRead(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, pages[n].body, deltas[n], "")
	}
	delta := pages[0].conn.Delta(t, "t")
	if got := liveMapValues(t, delta, "issue_titles"); got[pages[0].issue] != "Slow" {
		t.Fatalf("the slow view's delta has issue_titles %v, want %s retitled", got, pages[0].issue)
	}
}
