//go:build testhooks

package delivery_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openBoard(t *testing.T, rig *testserver.HubRig) (*testserver.FakeLiveConn, core.DeliveryLiveSnapshot) {
	t.Helper()
	conn := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("b", testserver.LegionView("HUB"))
	frame.ReaderEpoch = rig.Hub.Server.SocketAccess.Epoch()
	rig.Hub.Subscribe(conn, frame)
	return conn, conn.Snapshot(t, "b")
}

func landsOnBoard(t *testing.T, rig *testserver.HubRig, held json.RawMessage, delta core.DeliveryLiveDelta) json.RawMessage {
	t.Helper()
	return testserver.RequireLandsOnRead(t, rig.Handler, core.LegionBoardViewForTest, held, delta)
}

func patchHubIssue(t *testing.T, handler http.Handler, key string, patch map[string]any) {
	t.Helper()
	apitest.ChangeIssue(t, handler, key, patch, "alice")
}

// passAnnouncedQuiet announces new Legion state of project, as the Legion intake does, and moves the
// clock a quiet past the mark that the announcement leaves on the project's board.
func passAnnouncedQuiet(t *testing.T, rig *testserver.HubRig, project string) {
	t.Helper()
	due := rig.Clock.Now().Add(core.ViewQuietForTest)
	apitest.NotifyChannel(t, rig.Database, legion.StateChannel, project)
	rig.Clock.AwaitArmedAt(t, "the hub's timer for the board's recompute, due a quiet after the notification's mark", due)
	rig.Clock.Advance(core.ViewQuietForTest)
}

func TestResumeWithRevsGetsOnlyWhatChanged(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	clock := testserver.NewStillHubClock()
	apitest.SeedLegionBoards(t, handler, database, clock.Now(), "HUB")
	first := testserver.HubOn(t, handler, database, deps, clock, nil)
	_, snapshot := openBoard(t, first)
	first.Stop()
	patchHubIssue(t, handler, "HUB-4", map[string]any{"title": "A title the page has not seen"})

	second := testserver.HubOn(t, handler, database, deps, clock, nil)
	resumed := testserver.NewFakeLiveConn()
	frame := testserver.SubscribeFrame("b", testserver.LegionView("HUB"))
	frame.Resume = &core.DeliveryLiveResume{Seq: snapshot.Seq, Revs: snapshot.Revs}
	second.Hub.Subscribe(resumed, frame)
	delta := resumed.Delta(t, "b")
	if set := slices.Sorted(maps.Keys(delta.Set)); !slices.Equal(set, []string{"columns"}) {
		t.Fatalf("the resume's delta sets %v, want the columns alone, which hold the one title that changed", set)
	}
	landsOnBoard(t, second, snapshot.Body, delta)

	current := testserver.NewFakeLiveConn()
	frame.Sub, frame.Resume = "u", &core.DeliveryLiveResume{Seq: delta.Seq, Revs: snapshot.Revs}
	maps.Copy(frame.Resume.Revs.Fields, delta.Revs.Fields)
	second.Hub.Subscribe(current, frame)
	second.RequireNothingSentPastQuiet(t, current, "a resume whose revisions are all the board's")
}

func TestAReconnectCatchesUpWhatTheListenerMissed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openBoard(t, rig)
	rig.Notices.StopWaker()
	rig.SettlePastQuiet(t)

	reconnect := rig.Notices.Drop(t)
	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "What the listener missed"})
	missed := apitest.EventHead(t, rig.Database)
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
	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the reconnection", delta.Set["columns"], map[string]string{"HUB-4": "What the listener missed"})
	landsOnBoard(t, rig, snapshot.Body, delta)
}

// TestTheHubRecomputesAViewAgainAfterAnEventDuringItsRead: a view's first read finishes before an
// issue it shows is retitled, and the retitle's event reaches the hub while that recompute still
// holds no issue of the view's. The view is recomputed once more and its page gets the new title.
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
			if core.DeliveryHubNoteWhatForTest(&note) == "recompute read" && strings.HasPrefix(core.DeliveryHubNoteViewForTest(&note), core.LegionBoardViewForTest+"|HUB|HUB,OTHER") && held.CompareAndSwap(false, true) {
				close(reading)
				<-release
			}
		}
	})
	testcleanup.Add(t, releaseOnce)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB", "OTHER")
	warm := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(warm, testserver.SubscribeFrame("o", testserver.LegionView("OTHER")))
	warm.Snapshot(t, "o")
	rig.SettlePastQuiet(t)

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
	testwait.Receive(t, "the board's first recompute, held between its read and its answer", reading)

	start := rig.Mark()
	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Retitled during the read"})
	var newest int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) from events`).Scan(&newest); err != nil {
		t.Fatalf("read the newest event: %v", err)
	}
	rig.WaitForEvent(t, start, "the retitle on the hub's feed", testserver.EventIs(newest))
	releaseOnce()

	snapshot := conn.Snapshot(t, "b")
	var read struct {
		Columns json.RawMessage `json:"columns"`
	}
	if err := json.Unmarshal(snapshot.Body, &read); err != nil {
		t.Fatalf("decode the snapshot: %v", err)
	}
	testserver.RequireBoardTitles(t, "the snapshot, read before the retitle,", read.Columns, map[string]string{"HUB-4": "The implementer's child"})
	rig.PassQuiet(t)
	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the retitle", delta.Set["columns"], map[string]string{"HUB-4": "Retitled during the read"})
	landsOnBoard(t, rig, snapshot.Body, delta)
}

// TestAResetEventLogIsCaughtAndEveryViewRecomputed: an event log that was reset under the hub makes
// it recompute every view, which reads what changed beside the reset, and go on from the new log:
// an event whose id lies below where the hub stood in the old log then changes the view. A second
// reset is caught although the new log already holds more events than the hub had read.
func TestAResetEventLogIsCaughtAndEveryViewRecomputed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	const key = "HUB-4"
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	testserver.AppendHubEvents(t, rig, 299, core.OwnerEventForTest(issuekit.ProjectOwnerForTest("HUB"), "user_state.updated", model.Actor{Kind: "user", ID: "alice"}, model.UserStateEventPayload{}))
	conn, snapshot := openBoard(t, rig)
	held := snapshot.Body
	rig.SettlePastQuiet(t)

	old := apitest.EventHead(t, rig.Database)
	firstReset := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		update issues set title = 'Ship the widgets' where key = '`+key+`';
		select pg_notify('`+events.EventsChannel+`', '');
	`); err != nil {
		t.Fatalf("truncate events: %v", err)
	}
	rig.WaitForEvent(t, firstReset, "the hub's start in the reset log", testserver.NoteIs("events seeded"))
	rig.PassQuiet(t)
	delta := conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the event log's reset", delta.Set["columns"], map[string]string{key: "Ship the widgets"})
	held = landsOnBoard(t, rig, held, delta)

	retitled := rig.Mark()
	patchHubIssue(t, rig.Handler, key, map[string]any{"title": "Ship all widgets"})
	first := apitest.EventHead(t, rig.Database)
	if first >= old {
		t.Fatalf("the new log's first event has the id %d, want one below %d, where the hub stood in the old log", first, old)
	}
	rig.WaitForEvent(t, retitled, "the hub's take of the new log's first event", testserver.EventIs(first))
	rig.PassQuiet(t)
	delta = conn.EventDelta(t, rig.Database, "b")
	testserver.RequireBoardTitles(t, "the delta after the new log's first event", delta.Set["columns"], map[string]string{key: "Ship all widgets"})
	held = landsOnBoard(t, rig, held, delta)

	reset := rig.Mark()
	if _, err := rig.Database.Pool.Exec(t.Context(), `
		truncate events restart identity cascade;
		update issues set title = 'Ship every widget' where key = '`+key+`';
		insert into events (project_key, seq, type, actor, payload, notify, created_at)
		select 'HUB', n, 'user_state.updated', '{"kind":"user","id":"alice"}', '{}', false, now() - interval '1 hour'
		from generate_series(1, 5) n;
		update projects set last_seq = 5 where key = 'HUB';
	`); err != nil {
		t.Fatalf("reset and refill the event log: %v", err)
	}
	rig.WaitForEvent(t, reset, "the hub's start in the log that was reset and refilled", testserver.NoteIs("events seeded"))
	rig.PassQuiet(t)
	delta = conn.Delta(t, "b")
	testserver.RequireBoardTitles(t, "the delta after the second reset", delta.Set["columns"], map[string]string{key: "Ship every widget"})
	landsOnBoard(t, rig, held, delta)
}

// TestEventsNoViewReadsRecomputeNothing: 500 events of a type no view reads, written without the
// broker as another task's would be, reach the hub and mark no view.
func TestEventsNoViewReadsRecomputeNothing(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, _ := openBoard(t, rig)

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
	rig.Hub.Subscribe(testserver.NewFakeLiveConn(), testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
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
	apitest.SeedLegionBoards(t, handler, database, rig.Clock.Now(), "HUB")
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
		patchHubIssue(t, handler, "HUB-4", map[string]any{"title": "Retitled " + when})
		requireIdle(when + ", after the commits")
		if got := apitest.Acquires(deps.Store); got != before {
			t.Fatalf("the hub took %d connections %s, want none", got-before, when)
		}
	}
	idle("before any page subscribed")

	first, _ := openBoard(t, rig)
	rig.SettlePastQuiet(t)
	if relay := rig.Relay.StateForTest(); relay.Starting || relay.Running {
		t.Fatal("an open view started the event stream relay, which no view needs")
	}
	rig.Hub.Close(first)
	testwait.Returns(t, "every goroutine of the hub to return after the last view's drop", core.DeliveryHubRunningForTest(rig.Hub).Wait)
	idle("after the last view's drop")

	second, snapshot := openBoard(t, rig)
	patchHubIssue(t, handler, "HUB-4", map[string]any{"title": "Retitled in the new generation"})
	rig.PassQuiet(t)
	delta := second.EventDelta(t, database, "b")
	testserver.RequireBoardTitles(t, "the new generation's delta for the event", delta.Set["columns"], map[string]string{"HUB-4": "Retitled in the new generation"})
	landsOnBoard(t, rig, snapshot.Body, delta)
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
	subscriber, subscribed := subscribeOnItsOwn(t, rig.Hub, conn, testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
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
	point := pause.At(testserver.NoteIs("recompute marks"))
	testcleanup.Add(t, point.proceed)
	conn := testserver.NewFakeLiveConn()
	if !rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("HUB"))) {
		t.Fatal("the hub refused the view")
	}
	point.Wait(t, "recompute marks")
	rig.Hub.Close(conn)
	waited := apitest.WaitParkedIn(t, "the server's join", rig.Join, "api.(*server).waitBackground", "a view's read was still held")
	point.proceed()
	testwait.Receive(t, "the server's join to return once the view's read ended", waited)
}

func TestAnEventAnotherTaskCommittedReachesThisHub(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openBoard(t, rig)
	rig.SettlePastQuiet(t)

	other := events.NewBroker()
	documents := docs.New(docs.Deps{Store: rig.Database, Events: other, Origins: apitest.TestOrigins, Settle: 20 * time.Millisecond})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documents) })
	deps, err := api.NewDeps(api.DepsInput{
		Store: rig.Database, Identity: apitest.HeaderIdentity(rig.Database), AgentTokens: apitest.SharedAgentTokens(t, "agent-token"),
		ServerURL: "https://dispatch.example", Docs: documents, Events: other,
	})
	if err != nil {
		t.Fatalf("the other task's dependencies: %v", err)
	}
	otherTask := http.NewServeMux()
	background := api.Register(otherTask, t.Context(), deps)
	testcleanup.Add(t, func() {
		testwait.Returns(t, "the other task's background work to return once the test's context ended", background.Wait)
	})
	patchHubIssue(t, otherTask, "HUB-4", map[string]any{"title": "Ship the widgets"})
	rig.PassQuiet(t)
	delta := conn.EventDelta(t, rig.Database, "b")
	testserver.RequireBoardTitles(t, "the delta after the other task's retitle", delta.Set["columns"], map[string]string{"HUB-4": "Ship the widgets"})
	landsOnBoard(t, rig, snapshot.Body, delta)
}

// TestACloseThatRetitlesReachesAnOpenLegionBoard: one write that closes an issue and changes its title
// logs issue.closed and no issue.updated, and the open board is sent the new title.
func TestACloseThatRetitlesReachesAnOpenLegionBoard(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, snapshot := openBoard(t, rig)
	rig.SettlePastQuiet(t)

	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Closed under a new title", "status": "done"})
	rig.PassQuiet(t)
	delta := conn.EventDelta(t, rig.Database, "b")
	testserver.RequireBoardTitles(t, "the delta after the close", delta.Set["columns"], map[string]string{"HUB-4": "Closed under a new title"})
	landsOnBoard(t, rig, snapshot.Body, delta)
}

func TestIdenticalViewsShareOneRecompute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	first, _ := openBoard(t, rig)
	rig.SettlePastQuiet(t)
	joined := rig.Mark()
	second, _ := openBoard(t, rig)
	if n := rig.Count(joined, testserver.RecomputeBegin("")); n != 0 {
		t.Fatalf("recomputes for a view identical to an open one = %d, want none", n)
	}

	changed := rig.Mark()
	patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Shown to both"})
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
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	conn, _ := openBoard(t, rig)

	rig.SettlePastQuiet(t)
	start := rig.Mark()
	for n := 1; n <= 50; n++ {
		patchHubIssue(t, rig.Handler, "HUB-4", map[string]any{"title": "Title " + strconv.Itoa(n)})
	}
	rig.RequireNothingSent(t, conn, "a burst the clock has not moved past")
	if n := rig.Count(start, testserver.RecomputeBegin(core.DeliveryCauseChangeForTest)); n != 0 {
		t.Fatalf("recomputes before the burst's quiet passed = %d, want 0", n)
	}

	rig.Clock.Advance(core.ViewQuietForTest)
	testserver.RequireBoardTitles(t, "the burst's delta", conn.Delta(t, "b").Set["columns"], map[string]string{"HUB-4": "Title 50"})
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
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), projects...)
	conn := testserver.NewFakeLiveConn()
	issues := make([]string, len(projects))
	for i, project := range projects {
		issues[i] = project + "-4"
		rig.Hub.Subscribe(conn, testserver.SubscribeFrame(project, testserver.LegionView(project)))
	}
	conn.FirstSnapshots(t, projects...)
	rig.SettlePastQuiet(t)

	holding.Store(true)
	for _, issue := range issues {
		patchHubIssue(t, rig.Handler, issue, map[string]any{"title": "On every board"})
	}
	rig.PassQuiet(t)
	for range 3 {
		testwait.Receive(t, "three of the change's recomputes, held open", begun)
	}
	testwait.Until(t, "the worker to rest with the change's other two views due, or a fourth recompute to begin (how many are due)", func() (int, bool) {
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

// TestAReaderWhoWaitsForAReadIsToldNothingOfTheReadBefore: a read finds no daemon of the project, and
// one is named before the hub answers it. A page whose reader's access was checked in another epoch
// joins meanwhile, so it waits for a read of its own. The page that asked is told that Legion is not
// configured. The one that joined gets the board.
func TestAReaderWhoWaitsForAReadIsToldNothingOfTheReadBefore(t *testing.T) {
	t.Parallel()
	var pause *notePause
	rig := testserver.NewStillHubRig(t, func(hub *core.DeliveryHubForTest) { pause = pauseNotes(hub) })
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	refused := pause.At(testserver.NoteIs("recompute read"))
	asked, joined := testserver.NewFakeLiveConn(), testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(asked, testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
	refused.Wait(t, "of the read without a daemon")
	apitest.NameLegionDaemon(t, rig.Handler, "HUB", "http://legion-hub.invalid:13370")
	joining := testserver.SubscribeFrame("b", testserver.LegionView("HUB"))
	joining.ReaderEpoch = make(chan struct{})
	rig.Hub.Subscribe(joined, joining)
	refused.proceed()

	asked.Refusal(t, "b", "LEGION_NOT_CONFIGURED")
	joined.Snapshot(t, "b")
}

// TestALegionBoardsSnapshotAndDeltasLandOnItsGET: the board holds the hub's own rule, that the
// snapshot plus every delta a page applies is the GET route's body, through a record of the daemon
// the Legion intake announces (legion.StateChannel) and through a write of one of the board's
// issues, the two things that move it. A page that resumes is sent a delta by the revisions that it
// holds, whatever seq it names and when it names none. Every frame's seq is "0" and its changed_at
// null, whatever the log of changes holds.
func TestALegionBoardsSnapshotAndDeltasLandOnItsGET(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
	apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.invalid:13370")
	apitest.SeedLegionBoard(t, rig.Database, "INFRA", rig.Clock.Now())
	if _, err := rig.Database.Pool.Exec(t.Context(), `insert into delivery_changes (kind, repo, ref, at) select 'issue_facts', 'INFRA', 'INFRA-4', now() from generate_series(1, 3)`); err != nil {
		t.Fatalf("log three changes: %v", err)
	}
	requireNoPosition := func(what, seq string, changedAt *time.Time) {
		t.Helper()
		if seq != "0" || changedAt != nil {
			t.Errorf("%s: seq %q and changed_at %v, want \"0\" and null", what, seq, changedAt)
		}
	}

	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("INFRA")))
	snapshot := conn.Snapshot(t, "b")
	requireNoPosition("the snapshot", snapshot.Seq, snapshot.ChangedAt)
	apitest.RequireSameBody(t, "the board's first snapshot", snapshot.Body,
		testserver.FreshViewBody(t, rig.Handler, core.LegionBoardViewForTest, snapshot.Body))
	rig.SettlePastQuiet(t)

	held := snapshot.Body
	now := rig.Clock.Now()
	apitest.SeedLegionObservation(t, rig.Database, "INFRA", "INFRA-4", legion.FieldPhase, `"reviewing"`, now)
	apitest.SeedLegionObservation(t, rig.Database, "INFRA", "INFRA-4", legion.ClaimFieldPrefix+"implementer", `"idle"`, now)
	apitest.SeedLegionRead(t, rig.Database, "INFRA", now, "")
	passAnnouncedQuiet(t, rig, "INFRA")
	held = testserver.RequireLandsOnRead(t, rig.Handler, core.LegionBoardViewForTest, held, conn.Delta(t, "b"))

	apitest.ChangeIssue(t, rig.Handler, "INFRA-4", map[string]any{"title": "The reviewer's child"}, "alice")
	rig.PassQuiet(t)
	held = testserver.RequireLandsOnRead(t, rig.Handler, core.LegionBoardViewForTest, held, conn.EventDelta(t, rig.Database, "b"))
	if !strings.Contains(string(held), "The reviewer's child") {
		t.Fatalf("the board a page holds after the deltas does not carry the new title: %s", held)
	}

	for _, seq := range []string{"", "0", "1", "9000", "-1"} {
		resumed, frame := testserver.NewFakeLiveConn(), testserver.SubscribeFrame("b", testserver.LegionView("INFRA"))
		frame.Resume = &core.DeliveryLiveResume{Seq: seq, Revs: snapshot.Revs}
		rig.Hub.Subscribe(resumed, frame)
		delta := resumed.Delta(t, "b")
		requireNoPosition("the delta of a resume with the seq "+strconv.Quote(seq), delta.Seq, delta.ChangedAt)
		testserver.RequireLandsOnRead(t, rig.Handler, core.LegionBoardViewForTest, snapshot.Body, delta)
	}
}

// TestAnOpenLegionBoardFollowsAParentWithNoCard: an issue above a card and two roots left the
// daemon's state, so none of them has a card, and the card's chain still climbs through that issue
// to the first root. The issue is the card's Dispatch parent, the tree that the daemon reports for
// a card with no Dispatch parent, or the parent of that tree. A person moves the issue under the
// second root. The card's priority is its own, or it inherits the parent's own, so the move changes
// no inherited priority. No event names the card's issue, the intake sends no notice and no facts
// row comes, and the open board is sent the card in its new tree all the same.
func TestAnOpenLegionBoardFollowsAParentWithNoCard(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                          string
		childPriority, parentPriority *int
		reportsTree, underMoved       bool
	}{
		{"the card's own priority", new(2), nil, false, false},
		{"a priority inherited from the moved parent", nil, new(2), false, false},
		{"a card with no parent that reports the moved issue as its tree", new(2), nil, true, false},
		{"a card with no parent that reports a child of the moved issue as its tree", new(2), nil, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewStillHubRig(t, nil)
			apitest.SeedLegionProjects(t, rig.Handler, "INFRA")
			apitest.NameLegionDaemon(t, rig.Handler, "INFRA", "http://legion-infra.invalid:13370")
			hourAgo := rig.Clock.Now().Add(-time.Hour)
			first := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 1, "The first root", "a", nil, "")
			second := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 2, "The second root", "b", nil, "")
			parent := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 3, "The parent with no card", "c", row.parentPriority, first)
			left := []string{first, second, parent}
			childParent, reported := parent, parent
			if row.reportsTree {
				childParent = ""
			}
			if row.underMoved {
				reported = apitest.SeedLegionIssue(t, rig.Database, "INFRA", 5, "The reported tree", "e", nil, parent)
				left = append(left, reported)
			}
			child := apitest.SeedLegionIssue(t, rig.Database, "INFRA", 4, "The child", "d", row.childPriority, childParent)
			if row.reportsTree {
				apitest.SeedLegionObservation(t, rig.Database, "INFRA", child, legion.FieldTree, strconv.Quote(reported), hourAgo)
			}
			for _, issue := range left {
				apitest.SeedLegionObservation(t, rig.Database, "INFRA", issue, legion.FieldPhase, `"planning"`, hourAgo.Add(-time.Hour))
				apitest.SeedLegionObservation(t, rig.Database, "INFRA", issue, legion.FieldPhase, `null`, hourAgo)
			}
			apitest.SeedLegionObservation(t, rig.Database, "INFRA", child, legion.FieldPhase, `"implementing"`, hourAgo)
			apitest.SeedLegionRead(t, rig.Database, "INFRA", hourAgo, "")
			treeOfChild := func(body json.RawMessage) string {
				t.Helper()
				var board core.LegionBoardResponseForTest
				if err := json.Unmarshal(body, &board); err != nil {
					t.Fatalf("decode the board: %v", err)
				}
				for _, issue := range left {
					if _, held := testserver.LegionCardHeld(board, issue); held {
						t.Fatalf("the board holds a card of %s, which left the daemon's state", issue)
					}
				}
				return testserver.LegionCard(t, board, child).Tree
			}

			conn := testserver.NewFakeLiveConn()
			rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("INFRA")))
			held := conn.Snapshot(t, "b").Body
			if tree := treeOfChild(held); tree != first {
				t.Fatalf("before the move the card of %s is in the tree of %s, want %s", child, tree, first)
			}
			rig.SettlePastQuiet(t)

			start := rig.Mark()
			patchHubIssue(t, rig.Handler, parent, map[string]any{"parent": second})
			rig.SettlePastQuiet(t)
			for _, delta := range conn.DeltasQueued(t)["b"] {
				held = testserver.ApplyLiveDelta(t, core.LegionBoardViewForTest, held, delta)
			}
			if tree := treeOfChild(held); tree != second {
				t.Errorf("after the move the open board holds the card of %s in the tree of %s, want %s", child, tree, second)
			}
			if n := rig.Count(start, func(note core.DeliveryHubNoteForTest) bool {
				return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
			}); n != 0 {
				t.Errorf("the hub heard %d notices of the Legion intake, want the event alone to move the board", n)
			}
			var events, facts int
			if err := rig.Database.Pool.QueryRow(t.Context(), `
				select (select count(*) from events where issue_key = $1), (select count(*) from issue_facts)`, child).Scan(&events, &facts); err != nil {
				t.Fatalf("count the events of %s and the facts rows: %v", child, err)
			}
			if events != 0 || facts != 0 {
				t.Errorf("the log holds %d events of %s and issue_facts %d rows, want none of either", events, child, facts)
			}
		})
	}
}

// TestALegionBoardOfAProjectWithNoDaemonIsRefusedOnceUntilOneIsNamed: a view of a project that names
// no daemon is told LEGION_NOT_CONFIGURED once and stays open. A change of the project reads it again
// and tells it nothing more, and the first read after a daemon is named sends it the board.
func TestALegionBoardOfAProjectWithNoDaemonIsRefusedOnceUntilOneIsNamed(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	apitest.SeedLegionProjects(t, rig.Handler, "HUB")
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("HUB")))
	conn.Refusal(t, "b", "LEGION_NOT_CONFIGURED")
	rig.SettlePastQuiet(t)

	start := rig.Mark()
	apitest.SeedLegionBoard(t, rig.Database, "HUB", rig.Clock.Now())
	passAnnouncedQuiet(t, rig, "HUB")
	rig.WaitFor(t, start, "a recompute of the change", testserver.RecomputeBegin(core.DeliveryCauseChangeForTest))
	rig.RequireNothingSentPastQuiet(t, conn, "a second recompute while the project names no daemon")

	// Naming the daemon announces itself. A second notice from here could land after the clock has moved,
	// and the recompute would then wait for a move that never comes.
	start = rig.Mark()
	apitest.NameLegionDaemon(t, rig.Handler, "HUB", "http://legion-hub.invalid:13370")
	rig.WaitFor(t, start, "the hub to hear that a daemon was named", func(note core.DeliveryHubNoteForTest) bool {
		return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
	})
	rig.PassQuiet(t)
	snapshot := conn.Snapshot(t, "b")
	apitest.RequireSameBody(t, "the first snapshot once configured", snapshot.Body, testserver.FreshViewBody(t, rig.Handler, core.LegionBoardViewForTest, snapshot.Body))
}

func heardLegionState(note core.DeliveryHubNoteForTest) bool {
	return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel
}

// A page that is told LEGION_NOT_CONFIGURED shows that refusal in place of its board, so it is sent the
// board once the daemon is named again, also where the board is the one that the page held before.
func TestABoardRefusedWithoutItsDaemonIsSentWholeOnceTheSameDaemonIsBack(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		resume bool
	}{
		{"a page that stayed open", false},
		{"a page that resumes while no daemon is named", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			rig := testserver.NewStillHubRig(t, nil)
			apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
			conn, shown := openBoard(t, rig)
			rig.SettlePastQuiet(t)
			if row.resume {
				rig.Hub.Close(conn)
			}

			removing := rig.Mark()
			if removed := apitest.DispatchRequest(t, rig.Handler, http.MethodDelete, "/api/v2/projects/HUB/legion/daemon", nil, "alice"); removed.Code != http.StatusNoContent {
				t.Fatalf("remove the daemon: status=%d body=%s", removed.Code, removed.Body.String())
			}
			if row.resume {
				conn = testserver.NewFakeLiveConn()
				frame := testserver.SubscribeFrame("b", testserver.LegionView("HUB"))
				frame.Resume = &core.DeliveryLiveResume{Seq: shown.Seq, Revs: shown.Revs}
				rig.Hub.Subscribe(conn, frame)
			} else {
				rig.WaitFor(t, removing, "the notice of the daemon's removal", heardLegionState)
				rig.PassQuiet(t)
			}
			conn.Refusal(t, "b", "LEGION_NOT_CONFIGURED")
			rig.SettlePastQuiet(t)

			naming := rig.Mark()
			apitest.NameLegionDaemon(t, rig.Handler, "HUB", "http://legion-hub.invalid:13370")
			rig.WaitFor(t, naming, "the notice of the daemon's name", heardLegionState)
			rig.PassQuiet(t)
			apitest.RequireSameBody(t, "the board once its daemon is named again", conn.Snapshot(t, "b").Body, shown.Body)
			rig.RequireNothingSentPastQuiet(t, conn, "the board of the daemon that is back")
		})
	}
}

// TestALegionBoardOfAProjectThatDoesNotExistIsRefusedAsTheRouteRefusesIt: a view of a project
// that does not exist is told what GET /api/v1/projects/{key}/legion/board answers it,
// loadProject's PROJECT_NOT_FOUND with its words, once, rather than LEGION_NOT_CONFIGURED: what is
// missing is the project, not its daemon. The refusal ends the subscription, so a board on another
// connection keeps the hub running while the test looks for a second frame.
func TestALegionBoardOfAProjectThatDoesNotExistIsRefusedAsTheRouteRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewStillHubRig(t, nil)
	routed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/projects/NOPE/legion/board", nil, "alice")
	answer := apitest.DecodeBody[apitest.RefusalAnswer](t, routed)
	if routed.Code != http.StatusNotFound || answer.Code != "PROJECT_NOT_FOUND" {
		t.Fatalf("GET the board of NOPE: status=%d body=%s, want 404 PROJECT_NOT_FOUND", routed.Code, routed.Body.String())
	}
	apitest.SeedLegionBoards(t, rig.Handler, rig.Database, rig.Clock.Now(), "HUB")
	openBoard(t, rig)
	conn := testserver.NewFakeLiveConn()
	rig.Hub.Subscribe(conn, testserver.SubscribeFrame("b", testserver.LegionView("NOPE")))
	if refusal := conn.Refusal(t, "b", answer.Code); refusal.Message != answer.Error {
		t.Errorf("the refusal's message = %q, want the board route's %q", refusal.Message, answer.Error)
	}
	rig.RequireNothingSentPastQuiet(t, conn, "the refusal of a project that does not exist")
}

// TestALegionViewNamesItsProjectAndNothingElse: the kind's shape is held where every other kind's
// is, so a frame of another kind's shape is refused before anything is subscribed. A badly spelled
// project is refused as GET /api/v1/projects/{key}/legion/board refuses it, INVALID_PROJECT and its
// words alike, so the two doors to one board name one refusal.
func TestALegionViewNamesItsProjectAndNothingElse(t *testing.T) {
	t.Parallel()
	if _, refusal := core.ParseDeliveryLiveViewForTest(core.DeliveryLiveView{Kind: core.LegionBoardViewForTest}); refusal == nil || refusal.Code != "INVALID_FRAME" {
		t.Errorf("a legion view with no project: refusal = %+v, want INVALID_FRAME", refusal)
	}
	notAKey := "infra"
	routed := apitest.DispatchRequest(t, testserver.NewTestHandler(t), http.MethodGet, "/api/v1/projects/"+notAKey+"/legion/board", nil, "alice")
	answer := apitest.DecodeBody[apitest.RefusalAnswer](t, routed)
	if routed.Code != http.StatusBadRequest || answer.Code != "INVALID_PROJECT" {
		t.Fatalf("GET the board of %q: status=%d body=%s, want 400 INVALID_PROJECT", notAKey, routed.Code, routed.Body.String())
	}
	_, refusal := core.ParseDeliveryLiveViewForTest(core.DeliveryLiveView{Kind: core.LegionBoardViewForTest, Project: &notAKey})
	if refusal == nil || refusal.Code != answer.Code || refusal.Message != answer.Error {
		t.Errorf("a legion view of %q: refusal = %+v, want the board route's %+v", notAKey, refusal, answer)
	}
	spec, refusal := core.ParseDeliveryLiveViewForTest(testserver.LegionView("INFRA"))
	if refusal != nil {
		t.Fatalf("a legion view of INFRA: %+v", refusal)
	}
	if core.DeliveryLiveSpecProjectForTest(&spec) != "INFRA" || core.DeliveryLiveSpecKeyForTest(&spec) != "legion|INFRA|" {
		t.Fatalf("the spec = %+v, want the project it names and a key of its own", spec)
	}
}
