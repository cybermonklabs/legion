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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const hubActsWithin = time.Second

// TestAHubActsOnACommittedEventWhileALowerWriteIsOpen: a write draws an event id and stays open, which
// holds the safe horizon below every later id. Another write's event reaches its view within a second all
// the same, in the hub that ran when the write began and in one that starts while it is open. Once the
// write commits, its event reaches the view too, though its id lies below the ones that the hub has taken.
// Until then each hub's position stays below that id.
func TestAHubActsOnACommittedEventWhileALowerWriteIsOpen(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	now := testserver.NoonToday()
	apitest.SeedLegionStates(t, handler, database, now, "HUB")
	meter := testwait.StartStallMeter(t)

	watch := func() (*testserver.HubRig, *testserver.FakeLiveConn, json.RawMessage) {
		t.Helper()
		rig := testserver.HubOn(t, handler, database, deps, testserver.NewNoonHubClock(), nil)
		conn, snapshot := openIssue(t, rig)
		rig.Settle(t)
		return rig, conn, snapshot.Body
	}

	first, conn, body := watch()
	open, low := beginReview(t, database, deps.Events, now)

	high := commitHubChange(t, database, deps.Events, "HUB", "Failed once")
	committed := time.Now()
	if high <= low {
		t.Fatalf("the event of the open write has the id %d and the committed one %d, want the open one below", low, high)
	}
	body = requireIssueWithin(t, handler, meter, conn, body, committed, "an event above an open write")
	requireReadFailure(t, "the issue after an event above an open write", body, "Failed once")
	requireBelowOpenWrite(t, first, high, low)
	first.Stop()

	restarted, conn, body := watch()
	high = commitHubChange(t, database, deps.Events, "HUB", "Failed twice")
	body = requireIssueWithin(t, handler, meter, conn, body, time.Now(), "an event above an open write, in a hub that started while it was open")
	requireReadFailure(t, "the issue in a hub that started while a write was open", body, "Failed twice")
	restarted.Settle(t)
	requireBelowOpenWrite(t, restarted, high, low)

	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit the write that stayed open: %v", err)
	}
	requireReviewing(t, requireIssueWithin(t, handler, meter, conn, body, time.Now(), "the event of the write that was open"))
	restarted.RequireNothingSent(t, conn, "the three changes")
}

// beginReview begins a write that moves the issue of the view to its review, and leaves it open.
func beginReview(t *testing.T, database *store.Store, broker *events.Broker, at time.Time) (open pgx.Tx, event int64) {
	t.Helper()
	return beginHubChange(t, database, broker, core.IssueOwnerForTest(hubIssue), "HUB", legionseed.One, "HUB", hubIssue, legion.FieldPhase, strconv.Quote(legion.PhaseReviewing), at)
}

func requireReviewing(t *testing.T, body json.RawMessage) {
	t.Helper()
	if phase := apitest.DecodeLegionIssue(t, body).State.Phase; phase != legion.PhaseReviewing {
		t.Fatalf("the issue after the write that was open is in %s, want %s", phase, legion.PhaseReviewing)
	}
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
			now := testserver.NoonToday()
			apitest.SeedLegionStates(t, handler, database, now, "HUB")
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
				rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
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
			open, low := beginReview(t, database, deps.Events, now)
			high := commitHubChange(t, database, deps.Events, "HUB", "Failed once")
			if safe := horizon.Proven(); low >= high || low > old || safe != old {
				t.Fatalf("before the hub goes on, the new log's open event is %d, its newest %d and the horizon %d, want the open one below the newest and a horizon still at the old log's %d, not below the open one", low, high, safe, old)
			}
			goOn()

			body := conn.Snapshot(t, "b").Body
			rig.Settle(t)
			high = commitHubChange(t, database, deps.Events, "HUB", "Failed twice")
			body = requireIssueWithin(t, handler, meter, conn, body, time.Now(), "an event above an open write of a reset log")
			requireReadFailure(t, "the issue after an event above an open write of a reset log", body, "Failed twice")
			rig.Settle(t)
			requireBelowOpenWrite(t, rig, high, low)

			if err := open.Commit(t.Context()); err != nil {
				t.Fatalf("commit the write that stayed open: %v", err)
			}
			requireReviewing(t, requireIssueWithin(t, handler, meter, conn, body, time.Now(), "the event of the reset log's write that was open"))
		})
	}
}

func requireIssueWithin(t *testing.T, handler http.Handler, meter *testwait.StallMeter, conn *testserver.FakeLiveConn, body json.RawMessage, committed time.Time, what string) json.RawMessage {
	t.Helper()
	delta, shown := conn.DeltaSent(t, "b")
	testwait.EndedOnTime(t, meter, what+" on the view", committed, shown, hubActsWithin, 0)
	return testserver.RequireLandsOnRead(t, handler, core.LegionIssueViewForTest, body, delta)
}

// TestAHubBehindTheLogGoesOnFromItsPosition: more events than one read takes commit while the hub's
// intake is held. The hub then takes each of them once, in the order of their ids, and recomputes
// only the view whose project one of them changed. It does not start again in the log.
func TestAHubBehindTheLogGoesOnFromItsPosition(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB", "OTHER")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("o", testserver.LegionIssueView("OTHER-4")))
	held := conn.FirstSnapshots(t, "b", "o")["b"].Body
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	point := pause.At(testserver.NoteIs("event"))
	testcleanup.Add(t, point.proceed)
	unread := core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{})
	first := testserver.AppendHubEvent(t, rig, unread)
	point.Wait(t, "event")
	changeHub(t, rig, "Failed while the intake was held")
	last := testserver.AppendHubEvents(t, rig, 1200, unread)
	var committed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where id >= $1`, first.ID).Scan(&committed); err != nil {
		t.Fatalf("count the events that the hub is behind: %v", err)
	}
	point.proceed()
	rig.WaitForEventCursor(t, last.ID, "the events that committed while the intake was held")
	rig.PassQuiet(t)

	requireReadFailure(t, "the issue after the change", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "Failed while the intake was held")
	rig.RequireNothingSentPastQuiet(t, conn, "the change's delta")
	applied := rig.EventsApplied(start)
	if len(applied) != committed || !slices.IsSorted(applied) || len(slices.Compact(slices.Clone(applied))) != committed {
		t.Fatalf("the hub applied %d events, want each of the %d from %d to %d once and in order", len(applied), committed, first.ID, last.ID)
	}
	if n := rig.RecomputesSince(start); n != 1 {
		t.Fatalf("the hub recomputed %d views, want the one of the changed project", n)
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
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	openIssue(t, rig)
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
	if !core.HubInboxRetryEventsForTest(inbox, clock) || core.HubInboxRetryEventsForTest(inbox, clock) {
		t.Fatal("two failed reads of the events must leave one retry waiting")
	}
	clock.Advance(time.Second)
	heard := core.HubInboxTakeForTest(inbox)
	if !core.HubHeardEventsForTest(&heard) {
		t.Fatalf("a second after the reads failed the inbox asks for %+v, want a read of the events", heard)
	}
	if !core.HubInboxRetryEventsForTest(inbox, clock) {
		t.Fatal("a read that fails after its retry ran must have another")
	}
}

// TestAHubWhoseReadOfTheEventsFailsReadsThemAgain: one read of the events fails in the hub alone, and
// the next event commits while nothing wakes the hub for it: its process no longer looks at the event
// log (events.LogWaker), and its listener is away. The hub reads again a second after the failure, and
// the open view shows the event.
func TestAHubWhoseReadOfTheEventsFailsReadsThemAgain(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	clock := testserver.NewStillHubClock()
	apitest.SeedLegionStates(t, handler, database, clock.Now(), "HUB")
	gate := storetest.NewStatementGate()
	rig := testserver.HubOnStore(t, handler, database, deps, storetest.TracedStore(t, database, gate), clock, nil)
	conn, snapshot := openIssue(t, rig)
	rig.Notices.StopWaker()
	rig.SettlePastQuiet(t)

	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "select id, created_at, type, case when")
	}, func(ctx context.Context, read *pgx.Conn) {
		_ = read.Close(ctx)
	})
	again := clock.Now().Add(time.Second)
	apitest.NotifyChannel(t, database, events.EventsChannel, "")
	clock.AwaitArmedAt(t, "the hub's next read of the events, a second after the one that failed", again)

	rig.Notices.Drop(t)
	unannounced := changeHub(t, rig, "What no notice announced")
	if taken, owes := rig.EventsThrough(), rig.IntakeOwes(); taken >= unannounced || owes != "" {
		t.Fatalf("before the second has passed, the hub's events go through %d with the change at %d, and the intake owes %q; want them below the change and nothing owed", taken, unannounced, owes)
	}
	clock.Advance(time.Second)
	rig.WaitForEventCursor(t, unannounced, "the change that no notice announced")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the second read", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "What no notice announced")
}

// TestAnIssuesViewWhoseReadFailedIsReadAgainFiveSecondsLater: an issue changes, and the read that the open view
// then owes loses its connection. The page is sent nothing, and the hub hears of no other change. It reads the view
// again five seconds after the failure, and the page is sent the change. Control: leave the view unmarked after the
// failed read and the hub arms no second read.
func TestAnIssuesViewWhoseReadFailedIsReadAgainFiveSecondsLater(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	clock := testserver.NewStillHubClock()
	apitest.SeedLegionStates(t, handler, database, clock.Now(), "HUB")
	gate := storetest.NewStatementGate()
	rig := testserver.HubOnStore(t, handler, database, deps, storetest.TracedStore(t, database, gate), clock, nil)
	conn, snapshot := openIssue(t, rig)
	rig.SettlePastQuiet(t)

	lost := make(chan struct{})
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "where whole.project = $1 and whole.kind = 'read'")
	}, func(ctx context.Context, read *pgx.Conn) {
		_ = read.Close(ctx)
		close(lost)
	})
	changed := changeHub(t, rig, "What the failed read did not show")
	rig.PassQuiet(t)
	testwait.Receive(t, "the view's read to lose its connection", lost)
	rig.RequireNothingSent(t, conn, "a read of the view that failed")

	failed := rig.Mark()
	clock.AwaitArmedAt(t, "the view's next read, five seconds after the one that failed", clock.Now().Add(5*time.Second))
	clock.Advance(5 * time.Second)
	delta := conn.Delta(t, "b")
	if heard, through := rig.Count(failed, testserver.NoteIs("notified")), rig.EventsThrough(); heard != 0 || through != changed {
		t.Fatalf("after the failed read the hub heard %d notices and its events go through %d, want none and %d, the change before it", heard, through, changed)
	}
	requireReadFailure(t, "the issue after the second read", landsOnIssue(t, rig, snapshot.Body, delta), "What the failed read did not show")
}

// TestASlowViewDelaysNoOther holds one view's read open until the other views have shown their
// changes, or for five seconds after the last of them committed. Meanwhile the project of each of four
// other views changes once, and each view shows its change within a second of the commit. Each view is of
// an issue of a project of its own, so no change marks two views.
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
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), projects...)
	slow = keyOfView(t, testserver.LegionIssueView(projects[0]+"-4"))
	type page struct {
		project string
		conn    *testserver.FakeLiveConn
		body    json.RawMessage
	}
	pages := make([]page, len(projects))
	for n, project := range projects {
		conn := testserver.NewFakeLiveConn()
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(project+"-4")))
		pages[n] = page{project: project, conn: conn, body: conn.Snapshot(t, "b").Body}
	}
	rig.Settle(t)
	meter := testwait.StartStallMeter(t)

	armed.Store(true)
	commitHubChange(t, rig.Database, rig.Deps.Events, pages[0].project, "Slow")
	testwait.Receive(t, "the slow view's read", reading)
	committed := make([]time.Time, len(pages))
	for n := 1; n < len(pages); n++ {
		commitHubChange(t, rig.Database, rig.Deps.Events, pages[n].project, "Changed")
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
		requireReadFailure(t, "view "+strconv.Itoa(n), landsOnIssue(t, rig, pages[n].body, deltas[n]), "Changed")
	}
	requireReadFailure(t, "the slow view", landsOnIssue(t, rig, pages[0].body, pages[0].conn.Delta(t, "b")), "Slow")
}
