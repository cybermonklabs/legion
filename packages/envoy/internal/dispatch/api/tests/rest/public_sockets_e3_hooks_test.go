//go:build testhooks

package rest_test

import (
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/agentstream"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestSocketsSendWhatMainSendsWithNoPrivateProject(t *testing.T) {
	t.Parallel()
	t.Run("L7_all_public_frames_as_on_main_with_no_per_batch_read", publicEventsUseSharedRead)
	t.Run("D7_all_public_stays_open_with_no_room_read", publicRoomKeepsExistingReadPace)
	t.Run("A3_all_public_agent_view_as_on_main", publicAgentViewDoesNotReadSession)
	t.Run("V3_all_public_one_shared_view", publicDeliveryUsesOneView)
}

func publicAgentViewDoesNotReadSession(t *testing.T) {
	database, recorder := publicSocketStore(t)
	source := agentstream.NewMemory()
	const replay = `{"v":1,"kind":"replay","from":"the session's history"}`
	const live = `{"v":1,"kind":"turn","from":"the session's next batch"}`
	source.SetReplay(apitest.PlannerSessionID, agentstream.Frame(replay))
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Store: database, AgentStream: source, LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	client := rig.DialBuild(t, "dev", apitest.AsUser("bob@example.com"))
	before := len(recorder.Statements())
	client.SubscribeAgent(t, "agent", apitest.PlannerSessionID)
	if got := client.AgentFrame(t, "agent", "responder"); got != `{"v":1,"responding":true}` {
		t.Errorf("responder = %s, want responding", got)
	}
	if got := client.AgentFrame(t, "agent", "replay"); got != replay {
		t.Errorf("replay = %s, want %s", got, replay)
	}
	source.Publish(apitest.PlannerSessionID, agentstream.Frame(live))
	if got := client.AgentFrame(t, "agent", "frame"); got != live {
		t.Errorf("frame = %s, want %s", got, live)
	}
	statements := recorder.Statements()[before:]
	if n := countSocketStatements(statements, "session_owners") + countSocketStatements(statements, "agent_sessions") +
		countSocketStatements(statements, "session_content_visible"); n != 0 {
		t.Errorf("one public agent view made %d session reads, want none", n)
	}
}

func publicSocketStore(t *testing.T) (*store.Store, *storetest.StatementRecorder) {
	t.Helper()
	database := storetest.Open(t)
	apitest.SeedPeople(t, database, "alice@example.com", "bob@example.com")
	recorder := &storetest.StatementRecorder{}
	traced := apitest.TracePublicSocketStore(t, database, recorder)
	return traced, recorder
}

func countSocketStatements(statements []string, contains string) int {
	var count int
	for _, stmt := range statements {
		if strings.Contains(stmt, contains) {
			count++
		}
	}
	return count
}

func publicEventsUseSharedRead(t *testing.T) {
	database, recorder := publicSocketStore(t)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice@example.com"))
	bob := rig.DialBuild(t, "dev", apitest.AsUser("bob@example.com"))
	start := testserver.SubscribeEvents(t, alice, "events", nil)
	if got := testserver.SubscribeEvents(t, bob, "events", nil); got != start {
		t.Fatalf("second start = %d, want %d", got, start)
	}
	before := len(recorder.Statements())
	head := apitest.SeedEvents(t, database, issue, 6, 0)
	var frames []core.LiveEventFrame
	for id := head - 5; id <= head; id++ {
		a, event := testserver.NextEvent(t, alice, "events")
		b := testserver.EventFeedEvent(t, bob, "events")
		if event.ID != id || event.Type != "decision.kept" || event.IssueKey == nil || *event.IssueKey != issue {
			t.Fatalf("live event = %+v, want seeded event %d of %s", event, id, issue)
		}
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("two public subscribers saw different frames: alice = %+v, bob = %+v", a, b)
		}
		frames = append(frames, a)
	}
	if n := countSocketStatements(recorder.Statements()[before:], "select e.id, e.issue_key,"); n != 1 {
		t.Errorf("two subscribers to one batch read the log %d times, want one shared read", n)
	}
	if replay := testserver.SubscribeEventsStart(t, alice, "events", &start); !replay.ReplayComplete {
		t.Fatalf("six-event public replay was incomplete: %+v", replay)
	}
	for _, want := range frames {
		if got := testserver.EventFeedEvent(t, alice, "events"); !reflect.DeepEqual(got, want) {
			t.Fatalf("replay = %+v, want the live frame %+v", got, want)
		}
	}
	t.Logf("workload: %d live sockets, %d public events, one replay", len(rig.Sockets(t, 2)), len(frames))
}

func publicRoomKeepsExistingReadPace(t *testing.T) {
	database, recorder := publicSocketStore(t)
	notices := apitest.NewNoticeHub(database)
	clock := clocktest.New(time.Now())
	first := clock.Now().Add(time.Second)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database, Notices: notices.Hub, DocumentSocket: true, Clock: clock, CredentialCheck: time.Second}, nil)
	delivered := make(chan struct{}, 1)
	notices.Hub.Handle(store.AccessChangedChannel, func(string) { delivered <- struct{}{} })
	notices.Run(t)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	document := testserver.CreateIssueDocument(t, rig.Handler, issue, "notes", "# Notes\n")
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	before := len(recorder.Statements())
	peer := apitest.OpenRigRoom(t, server, document.ID, apitest.AsUser("bob@example.com"), "the public room reader")
	apitest.NotifyChannel(t, database, store.AccessChangedChannel, "")
	testwait.Receive(t, "the public room access notice", delivered)
	testserver.CheckedThrough(t, rig.Served, clock, first, 2, time.Second, 1)
	apitest.RequireRoomOpen(t, "the public room after an access notice and two heartbeats", peer)
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("request the public document after an access notice: %v", err)
	}
	testwait.Receive(t, "the public room to answer a document request after the access notice", peer.Answers)
	if n := countSocketStatements(recorder.Statements()[before:], "coalesce(a.project_key, ''), coalesce(p.visibility"); n != 1 {
		t.Errorf("the public socket read the room's project %d times, want just the existing upgrade guard", n)
	}
}

func publicDeliveryUsesOneView(t *testing.T) {
	database, _ := publicSocketStore(t)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{Store: database}, nil)
	issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
	apitest.SeedHubSettings(t, database)
	now := time.Now().UTC()
	pr := apitest.HubPR(1, now.Add(-3*time.Hour))
	pr.IssueKey = &issue
	apitest.UpsertPR(t, database, pr)
	view := testserver.TimelineRange(now.Add(-48*time.Hour), now.Add(time.Hour), "")
	alice := rig.DialBuild(t, "dev", apitest.AsUser("alice@example.com"))
	bob := rig.DialBuild(t, "dev", apitest.AsUser("bob@example.com"))
	alice.Send(t, testserver.DeliverySubscribe("timeline", view))
	bob.Send(t, testserver.DeliverySubscribe("timeline", view))
	first, second := alice.Snapshot(t, "timeline"), bob.Snapshot(t, "timeline")
	for _, snapshot := range []core.DeliveryLiveSnapshot{first, second} {
		if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
			t.Fatalf("snapshot revisions %v omit the seeded pull request", snapshot.Revs.Items)
		}
	}
	hub := api.ServerDeliveryHubForTest(rig.Served)
	core.DeliveryHubMuForTest(hub).Lock()
	count := len(core.HubGenerationViewsForTest(core.DeliveryHubGenerationForTest(hub)))
	core.DeliveryHubMuForTest(hub).Unlock()
	if count != 1 {
		t.Errorf("two public subscribers to one timeline created %d delivery views, want one", count)
	}
	apitest.RequireSameBody(t, "two public subscribers to one timeline", first.Body, second.Body)
	apitest.RequireSameBody(t, "the shared timeline snapshot", second.Body, testserver.FreshViewBody(t, rig.Handler, rig.Database, core.DeliveryLiveTimelineForTest, second.Body, ""))
}
