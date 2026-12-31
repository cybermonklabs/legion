//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	apiMoveAccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
)

const (
	liveReaderOfAlpha = "bob@example.com"
	liveReaderOfBoth  = "carol@example.com"

	liveAgentOfBravo = "01a1058e-f14f-7684-87eb-3dc885955b01"
	liveAgentOfBoth  = "01a1058e-f14f-7684-87eb-3dc885955b02"
)

type liveVisibilityWorld struct {
	*testserver.LiveSocketRig
	hub  *testserver.HubRig
	file string
}

func newLiveVisibilityWorld(t *testing.T, stream agentstream.Source) *liveVisibilityWorld {
	t.Helper()
	database := storetest.Open(t)
	notices := apitest.NewNoticeHub(database)
	rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{
		Register: apptest.RegisterModules, Store: database, Notices: notices.Hub, AgentStream: stream,
		LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held(),
	}, nil)
	world := &liveVisibilityWorld{LiveSocketRig: rig, hub: rig.HubOnClock(clocktest.New(time.Now().UTC()))}
	for _, project := range []string{"ALPHA", "BRAVO"} {
		testserver.CreatePlainIssue(t, rig.Handler, project)
	}
	apitest.NameLegionDaemon(t, rig.Handler, "BRAVO", "http://legion-bravo.invalid:13370")
	now := world.hub.Clock.Now()
	apitest.SeedLegionObservation(t, database, "BRAVO", "BRAVO-1", legion.FieldPhase, `"planning"`, now.Add(-time.Hour))
	apitest.SeedLegionRead(t, database, "BRAVO", now, "")
	for _, project := range []string{"ALPHA", "BRAVO"} {
		testserver.MakeProjectPrivate(t, database, world.hub.Deps, project)
		testserver.SeedMember(t, database, world.hub.Deps, liveReaderOfBoth, "full", project)
		apitest.SeedSession(t, database, liveAgentOfBoth, project)
	}
	testserver.SeedMember(t, database, world.hub.Deps, liveReaderOfAlpha, "full", "ALPHA")
	apitest.SeedSession(t, database, liveAgentOfBravo, "BRAVO")
	if err := database.Pool.QueryRow(t.Context(), `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'shared-png', 'shared.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, liveAgentOfBoth).Scan(&world.file); err != nil {
		t.Fatalf("store the file of the agent of both projects: %v", err)
	}
	notices.Run(t)
	return world
}

func (world *liveVisibilityWorld) comment(t *testing.T, issue, body string) {
	t.Helper()
	apitest.RequireTaken(t, "comment on "+issue, apitest.DispatchRequest(t, world.Handler, http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice"), http.StatusCreated)
}

func (world *liveVisibilityWorld) askOnFile(t *testing.T, question string) {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, world.Database, "an ask on the file", `
		insert into asks (id, artifact_id, author, question) values ($1::uuid, $2::uuid, $3::jsonb, $4)
	`, id, world.file, apitest.IdPrefixAuthor, question)
	world.storeEvent(t, "", world.file, "ask.opened", map[string]any{"id": id, "kind": "question", "question": question})
}

func (world *liveVisibilityWorld) storeEvent(t *testing.T, issue, file, kind string, payload map[string]any) {
	t.Helper()
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("encode the payload of %s: %v", kind, err)
	}
	apitest.SeedExec(t, world.Database, "a "+kind+" event", `
		insert into events (issue_key, artifact_id, seq, type, actor, payload, notify)
		values (nullif($1::text, ''), nullif($2::text, '')::uuid,
			(select coalesce(max(seq), 0) + 1000 from events where issue_key = $1::text or artifact_id::text = $2::text),
			$3, $4::text::jsonb, $5::text::jsonb, false)
	`, issue, file, kind, apitest.IdPrefixAuthor, string(encoded))
}

func (world *liveVisibilityWorld) feed(t *testing.T, login string, since *int64) *testserver.SocketClient {
	t.Helper()
	client := world.DialBuild(t, "dev", apitest.AsUser(login))
	testserver.SubscribeEvents(t, client, "events", since)
	return client
}

func (world *liveVisibilityWorld) feeds(t *testing.T) map[string]*testserver.SocketClient {
	t.Helper()
	return map[string]*testserver.SocketClient{
		liveReaderOfAlpha: world.feed(t, liveReaderOfAlpha, nil),
		liveReaderOfBoth:  world.feed(t, liveReaderOfBoth, nil),
	}
}

func (world *liveVisibilityWorld) eventsSent(t *testing.T, login string, live *testserver.SocketClient, last string) map[string]string {
	t.Helper()
	through := func(client *testserver.SocketClient) string {
		return string(accessCaseFeedThrough(t, client, "events", last, func(frame []byte) bool {
			return strings.Contains(string(frame), last)
		}))
	}
	sent := map[string]string{"the live socket": through(live)}
	sent["a replay from position 0"] = through(world.feed(t, login, new(int64(0))))
	testserver.SettleServed(t, world.Served)
	for way, path := range map[string]string{
		"event log v1": "/api/v1/events/log?after=0",
		"event log v2": "/api/v2/events?after=0&limit=200",
	} {
		response := apitest.DispatchRequest(t, world.Handler, http.MethodGet, path, nil, login)
		apitest.RequireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
		sent[way] = response.Body.String()
	}
	return sent
}

type liveBravoView struct {
	sub, refusal string
	view         core.DeliveryLiveView
}

func liveBravoViews() []liveBravoView {
	return []liveBravoView{
		{"board", "PROJECT_NOT_FOUND", testserver.LegionView("BRAVO")},
		{"issue", "NOT_FOUND", core.DeliveryLiveView{Kind: core.LegionIssueViewForTest, Issue: apitest.IssueMember("BRAVO-1")}},
	}
}

func (world *liveVisibilityWorld) open(t *testing.T, credential http.Header, view liveBravoView) *testserver.SocketClient {
	t.Helper()
	client := world.DialBuild(t, "dev", credential)
	client.Send(t, testserver.DeliverySubscribe(view.sub, view.view))
	return client
}

func (world *liveVisibilityWorld) openSeen(t *testing.T, credential http.Header, view liveBravoView) *testserver.SocketClient {
	t.Helper()
	client := world.open(t, credential, view)
	if body := string(client.Snapshot(t, view.sub).Body); !strings.Contains(body, "BRAVO-1") {
		t.Fatalf("the snapshot of BRAVO's %s is %s, want BRAVO-1 in it", view.sub, body)
	}
	return client
}

func (world *liveVisibilityWorld) recordPhase(t *testing.T, phase string) {
	t.Helper()
	mark, now := world.hub.Mark(), world.hub.Clock.Now()
	apitest.SeedLegionObservation(t, world.Database, "BRAVO", "BRAVO-1", legion.FieldPhase, `"`+phase+`"`, now)
	apitest.SeedLegionRead(t, world.Database, "BRAVO", now, "")
	apitest.NotifyChannel(t, world.Database, legion.StateChannel, "BRAVO")
	world.hub.WaitFor(t, mark, "the hub to route the notification of BRAVO's state", func(note core.DeliveryHubNoteForTest) bool {
		return testserver.NoteIs("notified")(note) && core.DeliveryHubNoteChannelForTest(&note) == legion.StateChannel &&
			core.DeliveryHubNotePayloadForTest(&note) == "BRAVO"
	})
	world.hub.PassQuiet(t)
}

func requireDeltaHolds(t *testing.T, client *testserver.SocketClient, sub, text string) {
	t.Helper()
	for {
		delta, err := json.Marshal(client.Delta(t, sub))
		if err != nil {
			t.Fatalf("encode a delta of %s: %v", sub, err)
		}
		if strings.Contains(string(delta), text) {
			return
		}
	}
}

func requireSentNothingMore(t *testing.T, client *testserver.SocketClient) {
	t.Helper()
	client.Send(t, apiMoveAccess.LiveUnsubscribe{Type: "unsubscribe"})
	client.Refusal(t, "", "INVALID_FRAME")
}

func standInForLiveAgent(t *testing.T, url, session, replay string) (publish func(t *testing.T, frame string)) {
	t.Helper()
	conn := testnats.Connect(t, url)
	testcleanup.Add(t, conn.Close)
	control, err := conn.SubscribeSync(contracts.AgentStreamControlSubject(session))
	if err != nil {
		t.Fatalf("subscribe the agent's stand-in to its control subject: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the agent's stand-in: %v", err)
	}
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			request, err := control.NextMsgWithContext(t.Context())
			if err != nil {
				return
			}
			if request.Reply != "" {
				_ = request.Respond([]byte(replay))
			}
		}
	}()
	testcleanup.Add(t, func() { <-stopped })
	return func(t *testing.T, frame string) {
		t.Helper()
		if err := conn.Publish(contracts.AgentStreamFramesSubject(session), []byte(frame)); err != nil {
			t.Fatalf("publish the agent's frame: %v", err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatalf("flush the agent's frame: %v", err)
		}
	}
}

// TestAReaderGetsTheLiveEventsItMayReadAndNoOther: ALPHA and BRAVO are private. Bob is a member of ALPHA
// and carol of both. A marked comment is written on ALPHA's issue, one on BRAVO's, a marked question on a
// file of an agent that acted in both projects, and a last comment on ALPHA's issue. Each reader takes the
// events from both versions of the event log, from a socket that was open before the writes, and from a
// replay from position 0, up to that last comment. Bob gets both marks of ALPHA and nothing of BRAVO or of
// the file. He is told that BRAVO's agent does not answer, he is sent none of its frames, and BRAVO's
// Legion board and the view of its issue are refused to him. Carol gets every mark, the agent's frames and
// both Legion views.
// Controls: have eventLogRecordVisibility judge no viewer and bob reads both hidden marks in the two logs;
// have hiddenEvents take each viewer for one who sees every row and he is sent them on the socket and in
// the replay; have readsSessionContent do so and he is sent the agent's replay; drop the refusals of seenBy
// and holdSubsLocked and he is sent both Legion views.
func TestAReaderGetsTheLiveEventsItMayReadAndNoOther(t *testing.T) {
	t.Parallel()
	const (
		first, last     = "The first mark in the shared project", "The last mark in the shared project"
		inBravo, onFile = "A mark in the hidden project", "A question on the file of the agent of both"
		replayed, said  = "What the agent said before", "What the agent says now"
	)
	_, url := testnats.Start(t)
	relay := testnats.Connect(t, url)
	testcleanup.Add(t, relay.Close)
	publish := standInForLiveAgent(t, url, liveAgentOfBravo, `{"v":1,"kind":"replay","text":"`+replayed+`"}`)
	world := newLiveVisibilityWorld(t, agentstream.NewNATS(relay))

	live := world.feeds(t)
	world.comment(t, "ALPHA-1", first)
	world.comment(t, "BRAVO-1", inBravo)
	world.askOnFile(t, onFile)
	world.comment(t, "ALPHA-1", last)
	for login, both := range map[string]bool{liveReaderOfAlpha: false, liveReaderOfBoth: true} {
		for way, sent := range world.eventsSent(t, login, live[login], last) {
			t.Run(login+" reads "+way, func(t *testing.T) {
				for _, mark := range []string{first, last} {
					if !strings.Contains(sent, mark) {
						t.Errorf("%s does not bring %s %q: %s", way, login, mark, sent)
					}
				}
				for _, mark := range []string{inBravo, onFile} {
					if strings.Contains(sent, mark) != both {
						t.Errorf("%s brings %s %q: %t, want %t: %s", way, login, mark, !both, both, sent)
					}
				}
				for _, name := range []string{"BRAVO", world.file} {
					if !both && strings.Contains(sent, name) {
						t.Errorf("%s names %s to %s: %s", way, name, login, sent)
					}
				}
			})
		}
	}

	t.Run("the view of BRAVO's agent", func(t *testing.T) {
		open := func(login, responder string) *testserver.SocketClient {
			client := world.DialBuild(t, "dev", apitest.AsUser(login))
			client.SubscribeAgent(t, "agent", liveAgentOfBravo)
			if got := client.AgentFrame(t, "agent", apiMoveAccess.AgentEventResponderForTest); got != responder {
				t.Fatalf("the view of BRAVO's agent begins for %s with %s, want %s", login, got, responder)
			}
			return client
		}
		refused := open(liveReaderOfAlpha, `{"v":1,"responding":false}`)
		seen := open(liveReaderOfBoth, `{"v":1,"responding":true}`)
		if got := seen.AgentFrame(t, "agent", apiMoveAccess.AgentEventReplayForTest); !strings.Contains(got, replayed) {
			t.Fatalf("the agent's replay is %s, want %q in it", got, replayed)
		}
		publish(t, `{"kind":"message","text":"`+said+`"}`)
		if got := seen.AgentFrame(t, "agent", apiMoveAccess.AgentEventFrameForTest); !strings.Contains(got, said) {
			t.Fatalf("the agent's frame is %s, want %q in it", got, said)
		}
		requireSentNothingMore(t, refused)
	})

	for _, view := range liveBravoViews() {
		t.Run("the Legion view of BRAVO's "+view.sub, func(t *testing.T) {
			world.open(t, apitest.AsUser(liveReaderOfAlpha), view).Refusal(t, view.sub, view.refusal)
			world.openSeen(t, apitest.AsUser(liveReaderOfBoth), view)
		})
	}
}

// TestAReaderTakenOutOfAProjectIsRefusedItsOpenLegionViews: alice, who owns the private BRAVO, and carol,
// whom its access list names, each hold open the live view of BRAVO's Legion board and the one of BRAVO-1.
// Carol is taken off the list, and both her views are refused. BRAVO-1 then changes its phase: alice is
// sent it in both views, and carol's next frame on each socket is the refusal of a malformed frame of her
// own. Control: drop holdSubsLocked's case of a project that its subscriber no longer sees and carol is
// refused neither view.
func TestAReaderTakenOutOfAProjectIsRefusedItsOpenLegionViews(t *testing.T) {
	t.Parallel()
	world := newLiveVisibilityWorld(t, nil)
	kept, lost := map[string]*testserver.SocketClient{}, map[string]*testserver.SocketClient{}
	for _, view := range liveBravoViews() {
		kept[view.sub] = world.openSeen(t, apitest.AsUser("alice"), view)
		lost[view.sub] = world.openSeen(t, apitest.AsUser(liveReaderOfBoth), view)
	}
	world.hub.SettlePastQuiet(t)

	apitest.AccessWrite(t, world.Database, "take carol off BRAVO's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, world.hub.Deps.Events, "BRAVO", access.PrincipalPerson, liveReaderOfBoth,
			model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	for _, view := range liveBravoViews() {
		lost[view.sub].Refusal(t, view.sub, view.refusal)
	}

	world.hub.SettlePastQuiet(t)
	world.recordPhase(t, "reviewing")
	for _, view := range liveBravoViews() {
		requireDeltaHolds(t, kept[view.sub], view.sub, "reviewing")
	}
	world.hub.Settle(t)
	for _, view := range liveBravoViews() {
		requireSentNothingMore(t, lost[view.sub])
	}
}

// TestALegionViewIsJudgedForEachCredentialOfOnePerson: carol sees the private BRAVO in her browser, and her
// personal token lists ALPHA alone. Each opens the live view of BRAVO's Legion board and the one of BRAVO-1,
// in both orders, and the first keeps its sockets open while the second opens. The browser is sent both
// views and the token is refused both. BRAVO-1 then changes its phase: the browser is sent it in both views,
// and the token nothing. Control: drop the reader from the key that forReader makes, and the token that
// opens second is sent the browser's view of BRAVO-1.
func TestALegionViewIsJudgedForEachCredentialOfOnePerson(t *testing.T) {
	t.Parallel()
	for _, order := range [][]string{{"browser", "token"}, {"token", "browser"}} {
		t.Run("the "+order[0]+" opens first", func(t *testing.T) {
			t.Parallel()
			world := newLiveVisibilityWorld(t, nil)
			token := apitest.MintListingToken(t, world.Handler, liveReaderOfBoth, "lists ALPHA alone", []string{"ALPHA"})
			browser, refused := map[string]*testserver.SocketClient{}, map[string]*testserver.SocketClient{}
			for _, who := range order {
				for _, view := range liveBravoViews() {
					if who == "browser" {
						browser[view.sub] = world.openSeen(t, apitest.AsUser(liveReaderOfBoth), view)
						continue
					}
					refused[view.sub] = world.open(t, apitest.WithBearer(token), view)
					refused[view.sub].Refusal(t, view.sub, view.refusal)
				}
				if who == "browser" {
					world.hub.SettlePastQuiet(t)
				}
			}

			world.recordPhase(t, "reviewing")
			for _, view := range liveBravoViews() {
				requireDeltaHolds(t, browser[view.sub], view.sub, "reviewing")
			}
			world.hub.Settle(t)
			for _, view := range liveBravoViews() {
				requireSentNothingMore(t, refused[view.sub])
			}
		})
	}
}
