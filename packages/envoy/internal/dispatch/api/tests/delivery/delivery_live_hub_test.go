//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const hubIssue = "HUB-4"

func openIssue(t *testing.T, rig *testserver.HubRig) (*testserver.FakeLiveConn, core.DeliveryLiveSnapshot) {
	t.Helper()
	conn := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
	frame.ReaderEpoch = rig.Hub.Server.SocketAccess.Epoch()
	rig.Hub.Subscribe(conn, frame)
	return conn, conn.Snapshot(t, "b")
}

func landsOnIssue(t *testing.T, rig *testserver.HubRig, held json.RawMessage, delta core.DeliveryLiveDelta) json.RawMessage {
	t.Helper()
	return testserver.RequireLandsOnRead(t, rig.Handler, core.LegionIssueViewForTest, held, delta)
}

func requireReadFailure(t *testing.T, what string, body json.RawMessage, failure string) {
	t.Helper()
	if read := apitest.DecodeLegionIssue(t, body).Read; read == nil || read.Error == nil || *read.Error != failure {
		t.Fatalf("%s holds the daemon's read %+v, want one that failed with %q", what, read, failure)
	}
}

func recordReadUnannounced(t *testing.T, database *store.Store, project, failure string) {
	t.Helper()
	apitest.SeedLegionRead(t, database, project, time.Now(), failure)
}

// beginHubChange begins a write that appends the event which marks each Legion view of project, and runs
// write in it. It leaves the write open. Until the write ends, no other event of owner can be appended.
func beginHubChange(t *testing.T, database *store.Store, broker *events.Broker, owner core.OwnerForTest, project, write string, args ...any) (open pgx.Tx, event int64) {
	t.Helper()
	open, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin a change of %s: %v", project, err)
	}
	testcleanup.Add(t, func() { _ = open.Rollback(context.Background()) })
	appended, err := broker.Append(t.Context(), open, core.OwnerEventForTest(owner, "project.access_changed",
		model.BrowserActor("alice"), model.ProjectAccessEventPayload{Project: project, Change: model.AccessVisibilityChanged, Visibility: "public"}))
	if err != nil {
		t.Fatalf("append the event of a change of %s: %v", project, err)
	}
	if _, err := open.Exec(t.Context(), write, args...); err != nil {
		t.Fatalf("write a change of %s: %v", project, err)
	}
	return open, appended.ID
}

func commitHubChange(t *testing.T, database *store.Store, broker *events.Broker, project, failure string) (event int64) {
	t.Helper()
	open, event := beginHubChange(t, database, broker, issuekit.ProjectOwnerForTest(project), project,
		`insert into legion_reads (project, read_at, ok, error, bytes) values ($1, $2, false, $3, 1024)`, project, time.Now(), failure)
	if err := open.Commit(t.Context()); err != nil {
		t.Fatalf("commit a change of %s: %v", project, err)
	}
	return event
}

func changeHub(t *testing.T, rig *testserver.HubRig, failure string) (event int64) {
	t.Helper()
	return commitHubChange(t, rig.Database, rig.Deps.Events, "HUB", failure)
}

func keyOfView(t *testing.T, frame core.DeliveryLiveView) string {
	t.Helper()
	spec, refusal := core.ParseDeliveryLiveViewForTest(frame)
	if refusal != nil {
		t.Fatalf("read the %s view: %+v", frame.Kind, refusal)
	}
	return core.DeliveryLiveSpecKeyForTest(&spec)
}

func TestResumeWithRevsGetsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	clock := testserver.NewStillHubClock()
	apitest.SeedLegionStates(t, handler, database, clock.Now(), "HUB")
	first := testserver.HubOn(t, handler, database, deps, clock, nil)
	_, snapshot := openIssue(t, first)
	first.Stop()
	recordReadUnannounced(t, database, "HUB", "A failure the page has not seen")

	second := testserver.HubOn(t, handler, database, deps, clock, nil)
	resumed := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
	frame.Resume = &core.DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs}
	second.Hub.Subscribe(resumed, frame)
	delta := resumed.Delta(t, "b")
	if set := slices.Sorted(maps.Keys(delta.Set)); !slices.Equal(set, []string{"read"}) {
		t.Fatalf("the resume's delta sets %v, want the daemon's read alone, which is all that changed", set)
	}
	landsOnIssue(t, second, snapshot.Body, delta)
}

func TestAReconnectCatchesUpWhatTheListenerMissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openIssue(t, rig)
	rig.Notices.StopWaker()
	rig.SettlePastQuiet(t)

	reconnect := rig.Notices.Drop(t)
	missed := changeHub(t, rig, "What the listener missed")
	if taken, owes := rig.EventsThrough(), rig.IntakeOwes(); taken >= missed || owes != "" {
		t.Fatalf("while the listener has no connection: the hub's events through %d with the change at %d, the intake owes %q; want them below the change and nothing owed", taken, missed, owes)
	}
	conn.Empty(t, "a change the listener could not hear")
	reconnecting := rig.Mark()
	reconnect()
	rig.WaitFor(t, reconnecting, "the listener's reconnection", testserver.ListenerConnected)
	if taken := rig.EventsThrough(); taken < missed {
		t.Fatalf("the hub's events once the listener reconnected go through %d, want the change's %d, which the reconnection's catch-up reads", taken, missed)
	}
	rig.Clock.Advance(core.ViewQuietForTest)
	requireReadFailure(t, "the issue after the reconnection", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "What the listener missed")
}

// TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead: a view's first read finishes before a change,
// and the change's event reaches the hub before that recompute ends. The view is recomputed once more and
// its page gets the change.
func TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead(t *testing.T) {
	t.Parallel()
	reading := make(chan struct{})
	release := make(chan struct{})
	releaseOnce := sync.OnceFunc(func() { close(release) })
	var held atomic.Bool
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			observe(note)
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.LegionIssueViewForTest+"|"+hubIssue+"|") && held.CompareAndSwap(false, true) {
				close(reading)
				<-release
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB", "OTHER")
	warm := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(warm, testserver.SubscribeFrame("o", testserver.LegionIssueView("OTHER-4")))
	warm.Snapshot(t, "o")
	rig.SettlePastQuiet(t)

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	testwait.Receive(t, "the issue's first recompute, held between its read and its answer", reading)

	start := rig.Mark()
	rig.WaitForEvent(t, start, "the change on the hub's feed", testserver.EventIs(changeHub(t, rig, "Failed during the read")))
	releaseOnce()

	snapshot := conn.Snapshot(t, "b")
	if read := apitest.DecodeLegionIssue(t, snapshot.Body).Read; read == nil || read.Error != nil {
		t.Fatalf("the snapshot, read before the change, holds the daemon's read %+v, want one that did not fail", read)
	}
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the change", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "Failed during the read")
}

// TestAResetEventLogIsCaughtAndEveryViewRecomputed: an event log that was reset under the hub makes
// it recompute every view, which reads what changed beside the reset, and go on from the new log:
// an event whose id lies below where the hub stood in the old log then changes the view. A second
// reset is caught although the new log already holds more events than the hub had read.
func TestAResetEventLogIsCaughtAndEveryViewRecomputed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	testserver.AppendHubEvents(t, rig, 299, core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{}))
	conn, snapshot := openIssue(t, rig)
	held := snapshot.Body
	rig.SettlePastQuiet(t)

	old := apitest.EventHead(t, rig.Database)
	firstReset := rig.Mark()
	recordReadUnannounced(t, rig.Database, "HUB", "Failed beside the reset")
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		select pg_notify('`+events.EventsChannel+`', '');
	`); err != nil {
		t.Fatalf("truncate events: %v", err)
	}
	rig.WaitForEvent(t, firstReset, "the hub's start in the reset log", testserver.NoteIs("events seeded"))
	rig.PassQuiet(t)
	held = landsOnIssue(t, rig, held, conn.Delta(t, "b"))
	requireReadFailure(t, "the issue after the event log's reset", held, "Failed beside the reset")

	changed := rig.Mark()
	first := changeHub(t, rig, "Failed in the new log")
	if first >= old {
		t.Fatalf("the new log's first event has the id %d, want one below %d, where the hub stood in the old log", first, old)
	}
	rig.WaitForEvent(t, changed, "the hub's take of the new log's first event", testserver.EventIs(first))
	rig.PassQuiet(t)
	held = landsOnIssue(t, rig, held, conn.EventDelta(t, rig.Database, "b"))
	requireReadFailure(t, "the issue after the new log's first event", held, "Failed in the new log")

	reset := rig.Mark()
	recordReadUnannounced(t, rig.Database, "HUB", "Failed beside the second reset")
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		select 'HUB', n, 'user_state.updated', '{"kind":"user","id":"alice"}', '{}', false, now() - interval '1 hour'
		from generate_series(1, 5) n;
		update projects set last_seq = 5 where key = 'HUB';
	`); err != nil {
		t.Fatalf("reset and refill the event log: %v", err)
	}
	rig.WaitForEvent(t, reset, "the hub's start in the log that was reset and refilled", testserver.NoteIs("events seeded"))
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the second reset", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "Failed beside the second reset")
}

// TestEventsNoViewReadsRecomputeNothing: 500 events of a type no view reads, written without the
// broker as another task's would be, reach the hub and mark no view.
func TestEventsNoViewReadsRecomputeNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, _ := openIssue(t, rig)

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		insert into events (project_key, seq, type, actor, payload, notify)
		select 'HUB', (select last_seq from projects where key = 'HUB') + n, 'artifact.version', '{"kind":"user","id":"alice"}', '{}', false
		from generate_series(1, 500) n
	`); err != nil {
		t.Fatalf("append 500 events: %v", err)
	}
	var newest int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	rig.WaitForEvent(t, start, "the newest event on the hub's feed", testserver.EventIs(newest))
	if n := rig.Count(start, func(note core.DeliveryHubNoteForTest) bool { return core.DeliveryHubNoteWhatForTest(&note) == "event" }); n != 500 {
		t.Fatalf("the hub received %d events, want each of the 500 once", n)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "500 events no view reads")
	if n := rig.Count(start, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("500 events no view reads recomputed %d views, want none", n)
	}
}

// An event write of Dispatch's database that stays open keeps every safe horizon of the event log
// from being proven past it, and a migration or a stalled request can hold one open for as long as
// it likes. A fresh hub serves its pages meanwhile: what the daemon reports has nothing to do with that
// horizon, and the hub's start in the event log does not wait for it. So the hub is ready at once,
// answers a page its snapshot, and carries a change of Legion's state to it while the write is open.
func TestAFreshHubServesLegionChangesWhileATransactionHoldsTheEventHorizon(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")

	apitest.HoldEventWrite(t, rig.Database)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	ready := core.HubGenerationReadyForTest(core.DeliveryHubGenerationForTest(rig.Hub))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	testwait.Receive(t, "the hub's ready, while a transaction holds the event horizon", ready)
	held := conn.Snapshot(t, "b").Body

	start := rig.Mark()
	apitest.RecordLegionRead(t, rig.Database, "HUB", "Failed while a write is open")
	rig.WaitFor(t, start, "the hub hearing of the daemon's read", testserver.NoteIs("notified"))
	rig.Clock.Advance(core.ViewQuietForTest)
	requireReadFailure(t, "the issue after the change", landsOnIssue(t, rig, held, conn.Delta(t, "b")), "Failed while a write is open")
}

// TestAHubWhoseEventLogReadFailsReadsAgainOnThePollClock: a generation's read of where the event log
// stands, which its ready waits for (intake), is read again after the listener's redial backoff when
// it fails (pglisten.RedialBackoff), and that wait runs on the server's poll clock (Deps.PollClock).
// The events table has another name from before the page's subscribe until the retry is armed, so the
// generation's first read fails: the intake arms its retry on the fake, ready stays open while the
// fake stands still, and closes once the test moves the fake to the retry and the second read
// answers.
func TestAHubWhoseEventLogReadFailsReadsAgainOnThePollClock(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.SeedLegionProjects(t, handler, "HUB")
	polls := clocktest.New(time.Now())
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), func(hub *core.DeliveryHubForTest) {
		api.ServerDepsForTest(api.DeliveryHubServerForTest(hub)).PollClock = polls
	})
	rename := func(from, to string) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `alter table `+from+` rename to `+to); err != nil {
			t.Fatalf("rename %s to %s: %v", from, to, err)
		}
	}
	rename("events", "events_away")
	rig.Hub.Subscribe(testserver.NewFakeLiveConn(), testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	ready := core.HubGenerationReadyForTest(core.DeliveryHubGenerationForTest(rig.Hub))
	core.DeliveryHubMuForTest(rig.Hub).Unlock()

	start := polls.Now()
	armed := polls.AwaitArmed(t, "the intake's retry of the event log read that found no table", 1)
	rename("events_away", "events")
	if retry := armed[0].Sub(start); len(armed) != 1 || retry < time.Second || retry > 1500*time.Millisecond {
		t.Fatalf("the fake has %v armed from %v, want the one retry of the listener's first redial backoff, 1 s to 1.5 s on", armed, start)
	}
	select {
	case <-ready:
		t.Fatal("the generation was ready while its read's retry was armed and the fake stood still, want ready only once the second read answers")
	default:
	}
	polls.Set(armed[0])
	testwait.Receive(t, "the generation's ready, once the fake reached the read's retry", ready)
}

// TestAHubWithNoViewReadsNothingAndAViewStartsNoRelay: the hub runs only while a page holds a view.
// Before the first subscribe and after the last view's drop, commits to the event log cost the hub
// no read, although each wakes it. A view that is open starts no generation of the event stream
// relay. The subscribe after the drop starts a generation that follows the log again.
//
// That a commit costs an idle hub nothing is proven from the state it leaves the hub in, read before
// and after the commits: it runs no generation, and every goroutine of it has returned. Every
// goroutine of the hub is a generation's, and only a subscribe starts a generation
// (deliveryHub.Subscribe), so from that state no read can come, however long the test went on
// watching.
func TestAHubWithNoViewReadsNothingAndAViewStartsNoRelay(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	deps.Store = storetest.SecondProcess(t, database)
	rig := testserver.HubOn(t, handler, database, deps, testserver.NewStillHubClock(), nil)
	apitest.SeedLegionStates(t, handler, database, rig.Clock.Now(), "HUB")
	requireIdle := func(when string) {
		t.Helper()
		core.DeliveryHubMuForTest(rig.Hub).Lock()
		running := core.DeliveryHubGenerationForTest(rig.Hub) != nil
		core.DeliveryHubMuForTest(rig.Hub).Unlock()
		if running {
			t.Fatalf("the hub runs a generation %s, want none", when)
		}
		testwait.Returns(t, "every goroutine of the hub to have returned "+when, core.DeliveryHubRunningForTest(rig.Hub).Wait)
	}
	idle := func(when string) {
		t.Helper()
		requireIdle(when + ", before the commits")
		before := apitest.Acquires(deps.Store)
		commitHubChange(t, database, deps.Events, "HUB", "Failed "+when)
		requireIdle(when + ", after the commits")
		if got := apitest.Acquires(deps.Store); got != before {
			t.Fatalf("the hub took %d connections %s, want none", got-before, when)
		}
	}
	idle("before any page subscribed")

	first, _ := openIssue(t, rig)
	rig.SettlePastQuiet(t)
	if relay := rig.Relay.StateForTest(); relay.Starting || relay.Running {
		t.Fatal("an open view started the event stream relay, which no view needs")
	}
	rig.Hub.Close(first)
	testwait.Returns(t, "every goroutine of the hub to return after the last view's drop", core.DeliveryHubRunningForTest(rig.Hub).Wait)
	idle("after the last view's drop")

	second, snapshot := openIssue(t, rig)
	commitHubChange(t, database, deps.Events, "HUB", "Failed in the new generation")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the new generation's event", landsOnIssue(t, rig, snapshot.Body, second.EventDelta(t, database, "b")), "Failed in the new generation")
}

func subscribeOnItsOwn(t *testing.T, hub *core.DeliveryHubForTest, conn core.DeliveryLiveConnForTest, frame core.DeliverySubscriptionForTest) (uint64, bool) {
	t.Helper()
	ids, subscribed := make(chan uint64, 1), make(chan bool, 1)
	go func() {
		ids <- goroutinetest.ID()
		subscribed <- hub.Subscribe(conn, frame)
	}()
	id := testwait.Receive(t, "the subscribe's goroutine to start", ids)
	return id, testwait.Receive(t, "the subscribe's answer", subscribed)
}

// A hub whose server stopped admission answers a subscribe that would start a generation with
// nothing, though the server's lifetime has not ended, and starts no goroutine for it: shutdown
// waits for the hub's goroutines before the pool closes (server.waitBackground), and a generation
// started once that wait has returned would read the database while the pool closes.
// If this test fails because it is brittle, delete it.
func TestASubscribeAfterTheHubClosedStartsNoGeneration(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	testwait.Returns(t, "the server's stop and join, with no generation running", rig.Join)

	conn := testserver.NewFakeLiveConn()
	subscriber, subscribed := subscribeOnItsOwn(t, rig.Hub, conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	if subscribed {
		t.Fatal("the hub took a subscribe after its wait began; want it refused")
	}
	core.DeliveryHubMuForTest(rig.Hub).Lock()
	started := core.DeliveryHubGenerationForTest(rig.Hub) != nil
	core.DeliveryHubMuForTest(rig.Hub).Unlock()
	if started {
		t.Fatal("the refused subscribe started a generation of the hub; want none")
	}
	if workers := apitest.GoroutinesStartedBy(subscriber); len(workers) != 0 {
		t.Fatalf("the refused subscribe started %d goroutines; want none:\n%s", len(workers), strings.Join(workers, "\n\n"))
	}
	if sent := len(conn.Frames); sent != 0 {
		t.Fatalf("the refused subscribe was sent %d frames; want none, as its socket closes with 1012", sent)
	}
}

// The server's join holds for a view's read that still runs after its generation has ended: shutdown
// waits for the hub before the pool closes (server.waitBackground), and that read uses the pool. The
// test holds a view's first read, closes the view, and lets the read go once the join is parked.
// If this test fails because it is brittle, delete it.
func TestTheHubsCloseWaitsForARunningViewRead(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	point := pause.At(testserver.NoteIs("recompute position"))
	testcleanup.Add(t, point.proceed)
	conn := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))) {
		t.Fatal("the hub refused the view")
	}
	point.Wait(t, "recompute position")
	rig.Hub.Close(conn)
	waited := apitest.WaitParkedIn(t, "the server's join", rig.Join, "api.(*server).waitBackground", "a view's read was still held")
	point.proceed()
	testwait.Receive(t, "the server's join to return once the view's read ended", waited)
}

func TestAnEventAnotherTaskCommittedReachesThisHub(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openIssue(t, rig)
	rig.SettlePastQuiet(t)

	commitHubChange(t, storetest.SecondProcess(t, rig.Database), events.NewBroker(), "HUB", "Failed in another task")
	rig.PassQuiet(t)
	requireReadFailure(t, "the issue after the other task's event", landsOnIssue(t, rig, snapshot.Body, conn.EventDelta(t, rig.Database, "b")), "Failed in another task")
}

func TestIdenticalViewsShareOneRecompute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	first, _ := openIssue(t, rig)
	rig.SettlePastQuiet(t)
	joined := rig.Mark()
	second, _ := openIssue(t, rig)
	if n := rig.Count(joined, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("recomputes for a view identical to an open one = %d, want none", n)
	}

	changed := rig.Mark()
	changeHub(t, rig, "Shown to both")
	rig.PassQuiet(t)
	first.Delta(t, "b")
	second.Delta(t, "b")
	if n := rig.Count(changed, testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)); n != 1 {
		t.Fatalf("recomputes for one change both views show = %d, want 1", n)
	}
}

// TestABurstCoalescesIntoOneRecompute writes 50 changes on a clock that stands still, so the burst
// is one instant to the hub however long the writes take: nothing is due until the clock moves
// viewQuiet past the last mark, and then one recompute sends them all in one delta.
func TestABurstCoalescesIntoOneRecompute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openIssue(t, rig)

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	for n := 1; n <= 50; n++ {
		changeHub(t, rig, "Failure "+strconv.Itoa(n))
	}
	rig.RequireNothingSent(t, conn, "a burst the clock has not moved past")
	if n := rig.Count(start, testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)); n != 0 {
		t.Fatalf("recomputes before the burst's quiet passed = %d, want 0", n)
	}

	rig.Clock.Advance(core.ViewQuietForTest)
	requireReadFailure(t, "the issue after the burst", landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b")), "Failure 50")
	rig.RequireNothingSentPastQuiet(t, conn, "the burst's one delta")
	if n := rig.Count(start, testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)); n != 1 {
		t.Fatalf("recomputes for a burst of 50 changes = %d, want 1", n)
	}
}

func TestAtMostThreeViewsAreReadAtOnce(t *testing.T) {
	t.Parallel()
	var inFlight, most atomic.Int32
	var holding atomic.Bool
	begun, held := make(chan struct{}, 5), make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) {
		observe := (*core.DeliveryHubObserveForTest(hub))
		(*core.DeliveryHubObserveForTest(hub)) = func(note core.DeliveryHubNoteForTest) {
			switch core.DeliveryHubNoteWhatForTest(&note) {
			case "recompute begin":
				n := inFlight.Add(1)
				for {
					seen := most.Load()
					if n <= seen || most.CompareAndSwap(seen, n) {
						break
					}
				}
				if holding.Load() {
					begun <- struct{}{}
					<-held
				}
			case "recompute end":
				inFlight.Add(-1)
			}
			observe(note)
		}
	})
	testcleanup.Add(t, release)
	projects := []string{"HUBA", "HUBB", "HUBC", "HUBD", "HUBE"}
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), projects...)
	conn := testserver.NewFakeLiveConn()
	for _, project := range projects {
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame(project, testserver.LegionIssueView(project+"-4")))
	}
	conn.FirstSnapshots(t, projects...)
	rig.SettlePastQuiet(t)

	holding.Store(true)
	for _, project := range projects {
		commitHubChange(t, rig.Database, rig.Deps.Events, project, "Failed in every project")
	}
	rig.PassQuiet(t)
	for range 3 {
		testwait.Receive(t, "three of the recomputes, held open", begun)
	}
	testwait.Until(t, "the worker to rest with the other two views due, or a fourth recompute to begin (how many are due)", func() (int, bool) {
		now := rig.Clock.Now()
		core.DeliveryHubMuForTest(rig.Hub).Lock()
		defer core.DeliveryHubMuForTest(rig.Hub).Unlock()
		due := 0
		for _, view := range core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(rig.Hub)) {
			if at, _, ok := core.DeliveryViewDueAtForTest(view); ok && core.DeliveryViewDirtyForTest(view) && !at.After(now) {
				due++
			}
		}
		return due, due == len(projects)-3 && len(core.HubGenerationWakeWorkForTest(core.DeliveryHubGenerationForTest(rig.Hub))) == 0 || most.Load() > 3
	})
	release()
	for range projects {
		if _, ok := conn.Next(t, "every view's delta").(core.DeliveryLiveDelta); !ok {
			t.Fatal("want a delta for every view")
		}
	}
	if n := most.Load(); n != 3 {
		t.Fatalf("the most views read at once = %d, want 3", n)
	}
}

// TestAReaderWhoWaitsForAReadIsToldNothingOfTheReadBefore: a read finds no issue, and the issue is filed
// before the hub answers it. A page whose reader's access was checked in another epoch joins meanwhile,
// so it waits for a read of its own. The page that asked is told that the issue is not found. The one
// that joined gets the issue.
func TestAReaderWhoWaitsForAReadIsToldNothingOfTheReadBefore(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	refused := pause.At(testserver.NoteIs("recompute read"))
	asked, joined := testserver.NewFakeLiveConn(), testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(asked, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	refused.Wait(t, "of the read without an issue")
	apitest.SeedLegionIssue(t, rig.Database, "HUB", 4, "Filed during the read", "a", nil, "")
	joining := testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
	joining.ReaderEpoch = make(chan struct{})
	rig.Hub.Subscribe(joined, joining)
	refused.proceed()

	asked.Refusal(t, "b", "NOT_FOUND")
	joined.Snapshot(t, "b")
}

// TestALegionIssuesSnapshotAndDeltasLandOnItsGET holds the Legion view of an issue to the hub's own rule:
// the snapshot, with each delta that a page applies, is the body of the GET route. A page that resumes is
// sent a delta by the revisions that it holds, whatever seq it names and when it names none. Every frame's
// seq is "0" and its changed_at null, whatever the log of changes holds.
func TestALegionIssuesSnapshotAndDeltasLandOnItsGET(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionStates(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into delivery_changes (kind, repo, ref, at) select 'issue_facts', 'HUB', 'HUB-4', now() from generate_series(1, 3)`); err != nil {
		t.Fatalf("log three changes: %v", err)
	}
	requireNoPosition := func(what, seq string, changedAt *time.Time) {
		t.Helper()
		if seq != "0" || changedAt != nil {
			t.Errorf("%s: seq %q and changed_at %v, want \"0\" and null", what, seq, changedAt)
		}
	}

	conn, snapshot := openIssue(t, rig)
	requireNoPosition("the snapshot", snapshot.Seq, snapshot.ChangedAt)
	apitest.RequireSameBody(t, "the issue's first snapshot", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body))
	rig.SettlePastQuiet(t)

	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "HUB", hubIssue, legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionObservation(t, rig.Database, "HUB", hubIssue, legion.ClaimFieldPrefix+"implementer", `"idle"`, now)
	apitest.SeedLegionRead(t, rig.Database, "HUB", now, "")
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, "HUB")
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the view's recompute, due a quiet after the notification's mark", now.Add(core.ViewQuietForTest))
	rig.Clock.Advance(core.ViewQuietForTest)
	held := landsOnIssue(t, rig, snapshot.Body, conn.Delta(t, "b"))
	if phase := apitest.DecodeLegionIssue(t, held).State.Phase; phase != legion.PhaseReviewing {
		t.Fatalf("the issue that a page holds after the delta is in %s, want %s", phase, legion.PhaseReviewing)
	}

	for _, seq := range []string{"", "0", "1", "9000", "-1"} {
		resumed, frame := testserver.NewFakeLiveConn(), testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue))
		frame.Resume = &core.DeliveryLiveResume{Seq: seq, Revs: snapshot.Revs}
		rig.Hub.Subscribe(resumed, frame)
		delta := resumed.Delta(t, "b")
		requireNoPosition("the delta of a resume with the seq "+strconv.Quote(seq), delta.Seq, delta.ChangedAt)
		landsOnIssue(t, rig, snapshot.Body, delta)
	}
}

// TestAViewOfAnIssueThatDoesNotExistIsRefusedOnceUntilItIsFiled: the view is told NOT_FOUND once and stays
// open. A change of the project reads it again and tells it nothing more, and the first read after the
// issue is filed sends it the issue.
func TestAViewOfAnIssueThatDoesNotExistIsRefusedOnceUntilItIsFiled(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionIssueView(hubIssue)))
	conn.Refusal(t, "b", "NOT_FOUND")
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	changeHub(t, rig, "Failed before the issue was filed")
	rig.PassQuiet(t)
	rig.WaitFor(t, start, "a recompute of the change", testserver.RecomputeBegin(core.DeliveryCauseChangeForTest))
	rig.RequireNothingSentPastQuiet(t, conn, "a second recompute while the issue does not exist")

	apitest.SeedLegionIssue(t, rig.Database, "HUB", 4, "Filed at last", "a", nil, "")
	changeHub(t, rig, "Failed once the issue was filed")
	rig.PassQuiet(t)
	snapshot := conn.Snapshot(t, "b")
	apitest.RequireSameBody(t, "the first snapshot once the issue is filed", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, core.LegionIssueViewForTest, snapshot.Body))
}
