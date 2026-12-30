package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestSessionTransportLegacySessionReplayIsNotSoleUserContent(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	storetest.CompleteSessionHistory(t, database)
	seedPeople(t, database, "alice", "bob@example.com")
	source := agentstream.NewMemory()
	const hidden = `{"v":1,"kind":"replay","text":"the legacy session's history"}`
	const public = `{"v":1,"kind":"replay","text":"the viewer's sole-user session"}`
	source.SetReplay(plannerSessionID, agentstream.Frame(hidden))
	source.SetReplay(reviewerSessionID, agentstream.Frame(public))
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	storeSessionBeforeUseRecording(t, database, issue, plannerSessionID, "OPEN")
	var person *string
	var projects []string
	if err := database.Pool.QueryRow(t.Context(), `select person, target_project_keys from agent_sessions where id = $1`, plannerSessionID).Scan(&person, &projects); err != nil {
		t.Fatal(err)
	}
	if person != nil || !slices.Contains(projects, "OPEN") {
		t.Fatalf("legacy metadata person=%v projects=%v, want unknown sole person and OPEN from stored actor", person, projects)
	}
	seedMember(t, database, rig.served.deps, "bob@example.com", "restricted", "OPEN")
	for _, session := range []string{plannerSessionID, reviewerSessionID} {
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
			Session: session, Person: "bob@example.com", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	client.subscribeAgent(t, "legacy", plannerSessionID)
	if got := client.agentFrame(t, "legacy", "responder"); got != `{"v":1,"responding":false}` {
		t.Fatalf("legacy session visibility = %s, want no responder", got)
	}
	client.subscribeAgent(t, "public", reviewerSessionID)
	client.agentFrame(t, "public", "responder")
	if got := client.agentFrame(t, "public", "replay"); got != public {
		t.Fatalf("permitted session replay = %s, want %s", got, public)
	}
	source.SetHistory(plannerSessionID, "cursor", agentstream.Frame(`{"v":1,"kind":"history","session_id":"`+plannerSessionID+`","frames":[{"text":"legacy secret"}]}`))
	answer := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/agents/"+plannerSessionID+"/stream/history?before=cursor", nil, "bob@example.com")
	if answer.Code != http.StatusConflict {
		t.Fatalf("legacy session history = %d %s, want 409 as for a missing session", answer.Code, answer.Body.String())
	}
}

func storeSessionBeforeUseRecording(t *testing.T, database *store.Store, issue, session, project string) {
	t.Helper()
	seedExec(t, database, "a stored actor from before session-use metadata", `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select key, last_seq + 1, 'seeded', jsonb_build_object('kind','session','id',$2::text,'project',$3::text), '{}'::jsonb, false,
			(select min(applied_at) - interval '1 year' from schema_migrations)
		from issues where key = $1
	`, issue, session, project)
	seedExec(t, database, "restart the legacy session metadata fill", `delete from key_fills where table_name = 'agent_sessions'`)
	seedExec(t, database, "the legacy session has no new-format metadata", `delete from agent_sessions where id = $1`, session)
	if err := database.FillKeys(t.Context(), testServerLogger(t)); err != nil {
		t.Fatal(err)
	}
}

func TestSessionTransportPreservesPreexistingSessionProtection(t *testing.T) {
	t.Parallel()
	const protectedSession = "00000000-0000-4000-8000-000000000841"
	const permittedSession = "00000000-0000-4000-8000-000000000845"
	const permittedReplay = `{"v":1,"kind":"replay","text":"a limited member's own public session"}`
	const permittedFrame = `{"v":1,"kind":"turn","text":"the public session still streams"}`
	const earlierReplay = `{"v":1,"kind":"replay","text":"public turns from before the current holder's report"}`
	const protectedReplay = `{"v":1,"kind":"replay","text":"turns that a VAULT credential read"}`
	const protectedFrame = `{"v":1,"kind":"turn","text":"the next turn, which repeats what a VAULT credential read"}`
	database := storetest.Open(t)
	storetest.CompleteSessionHistory(t, database)
	seedPeople(t, database, "alice", "bob@example.com", "dave")
	source := agentstream.NewMemory()
	source.SetReplay(permittedSession, agentstream.Frame(permittedReplay))
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	openIssue := createPlainIssue(t, rig.handler, "OPEN")
	vaultIssue := createPlainIssue(t, rig.handler, "VAULT")
	storeSessionBeforeUseRecording(t, database, vaultIssue, protectedSession, "VAULT")
	for _, project := range []string{"OPEN", "VAULT"} {
		seedMember(t, database, rig.served.deps, "bob@example.com", "restricted", project)
	}
	hideSocketProject(t, rig)
	if settled, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
		Session: permittedSession, Person: "bob@example.com", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
	}); err != nil || !settled {
		t.Fatalf("record the permitted session: settled=%t error=%v", settled, err)
	}
	openView := func(t *testing.T, opened, person string) *protectedSessionView {
		t.Helper()
		view := &protectedSessionView{
			opened: opened,
			client: sessionUseTransportReplay(t, rig, person, permittedSession, permittedReplay, true),
		}
		view.client.subscribeAgent(t, "protected", protectedSession)
		view.responding = view.client.agentFrame(t, "protected", "responder") == `{"v":1,"responding":true}`
		if view.responding {
			view.replay = view.client.agentFrame(t, "protected", "replay")
		}
		return view
	}
	outsiders := []struct{ name, person string }{
		{"full member outside VAULT", "dave"},
		{"limited member who is not the sole user", "bob@example.com"},
	}
	source.SetReplay(protectedSession, agentstream.Frame(earlierReplay))
	before, after := make(map[string]*protectedSessionView), make(map[string]*protectedSessionView)
	for _, reader := range outsiders {
		before[reader.person] = openView(t, "before the holder's report", reader.person)
	}
	answer, err := listenerSessionAccess(t.Context(), database, nil, envoybus.SessionAccessRequest{
		Session:    protectedSession,
		Credential: &envoybus.SessionCredential{
			Person: "alice", Projects: []string{"OPEN"}, Broker: true, HeldTo: "OPEN",
			SessionUse: edgeFixtureSessionUse(protectedSession, envoybus.SessionCredential{Person: "alice", Projects: []string{"OPEN"}, Broker: true, HeldTo: "OPEN"}),
		},
	}, nil)
	if err != nil || !answer.Allowed || !answer.Settled {
		t.Fatalf("report the current holder: %+v, %v", answer, err)
	}
	if recorded := readSessionUse(t, database, protectedSession).projects; !slices.Equal(recorded, []string{"OPEN", "VAULT"}) {
		t.Errorf("the session's recorded held projects = %v, want OPEN and VAULT", recorded)
	}
	source.SetReplay(protectedSession, agentstream.Frame(protectedReplay))
	page := sessionUseTransportPage(source, protectedSession)
	for _, reader := range outsiders {
		after[reader.person] = openView(t, "after the holder's report", reader.person)
	}
	source.Publish(protectedSession, agentstream.Frame(protectedFrame))
	source.Publish(permittedSession, agentstream.Frame(permittedFrame))
	for _, reader := range outsiders {
		t.Run(reader.name, func(t *testing.T) {
			t.Run("replay", func(t *testing.T) {
				if view := after[reader.person]; view.responding {
					t.Errorf("%s received the replay %s, want the answer of a session that does not respond", reader.person, view.replay)
				}
			})
			t.Run("live frame", func(t *testing.T) {
				for _, view := range []*protectedSessionView{before[reader.person], after[reader.person]} {
					if frames := view.framesUntil(t, permittedFrame); len(frames) != 0 {
						t.Errorf("%s's view opened %s received %v, want no frame of the session", reader.person, view.opened, frames)
					}
				}
			})
			for _, version := range []string{"v1", "v2"} {
				t.Run(version+" history", func(t *testing.T) {
					target := "/api/" + version + "/agents/" + protectedSession + "/stream/history?before=cursor"
					requireHistoryRefusal(t, dispatchRequest(t, rig.handler, http.MethodGet, target, nil, reader.person), apicode.AgentHistoryNoAnswer)
				})
			}
		})
	}
	t.Run("authorized full member", func(t *testing.T) {
		client := sessionUseTransportReplay(t, rig, "alice", protectedSession, protectedReplay, true)
		source.Publish(protectedSession, agentstream.Frame(protectedFrame))
		if got := client.agentFrame(t, "agent", "frame"); got != protectedFrame {
			t.Errorf("authorized member's live frame = %s, want %s", got, protectedFrame)
		}
		sessionUseTransportHistory(t, rig, "alice", protectedSession, page, true)
	})
	t.Run("legacy use never becomes sole-person content", func(t *testing.T) {
		const legacy = "00000000-0000-4000-8000-000000000846"
		storeSessionBeforeUseRecording(t, database, openIssue, legacy, "OPEN")
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, store.SessionUse{
			Session: legacy, Person: "bob@example.com", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true,
		}); err != nil {
			t.Fatal(err)
		}
		if recorded := readSessionUse(t, database, legacy); recorded.person != nil {
			t.Fatalf("the legacy session became sole-person content: %+v", recorded)
		}
		source.SetReplay(legacy, agentstream.Frame(protectedReplay))
		page := sessionUseTransportPage(source, legacy)
		sessionUseTransportReplay(t, rig, "bob@example.com", legacy, protectedReplay, false)
		sessionUseTransportHistory(t, rig, "bob@example.com", legacy, page, false)
		sessionUseTransportReplay(t, rig, "alice", legacy, protectedReplay, true)
		sessionUseTransportHistory(t, rig, "alice", legacy, page, true)
	})
	t.Run("no recorded use grants no limited-reader content", func(t *testing.T) {
		const unrecorded = "00000000-0000-4000-8000-000000000847"
		source.SetReplay(unrecorded, agentstream.Frame(protectedReplay))
		page := sessionUseTransportPage(source, unrecorded)
		sessionUseTransportReplay(t, rig, "bob@example.com", unrecorded, protectedReplay, false)
		sessionUseTransportHistory(t, rig, "bob@example.com", unrecorded, page, false)
		sessionUseTransportReplay(t, rig, "bob@example.com", permittedSession, permittedReplay, true)
	})
}

type protectedSessionView struct {
	opened     string
	client     *socketClient
	responding bool
	replay     string
}

func (view *protectedSessionView) framesUntil(t *testing.T, sentinel string) []string {
	t.Helper()
	var frames []string
	for pending, reached := view.responding, false; pending || !reached; {
		switch frame := view.client.next(t, "the public session's frame, and the frame or end of a view that answered").(type) {
		case LiveEnded:
			if frame.Sub != "protected" {
				t.Fatalf("the public session's view ended: %+v", frame)
			}
			pending = false
		case LiveAgentFrame:
			if frame.Sub == "protected" {
				frames = append(frames, string(frame.Data))
				pending = false
				continue
			}
			if string(frame.Data) != sentinel {
				t.Fatalf("the public session sent %s, want %s", frame.Data, sentinel)
			}
			reached = true
		default:
			t.Fatalf("unexpected frame %+v", frame)
		}
	}
	return frames
}

func TestSessionTransportLimitedViewerCannotReadAnotherSoleUsersSession(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	storetest.CompleteSessionHistory(t, database)
	seedPeople(t, database, "alice", "bob@example.com")
	source := agentstream.NewMemory()
	const replay = `{"v":1,"kind":"replay","text":"permitted positive session"}`
	const hidden = `{"v":1,"kind":"replay","text":"another person's session"}`
	source.SetReplay(plannerSessionID, agentstream.Frame(hidden))
	source.SetReplay(reviewerSessionID, agentstream.Frame(replay))
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	createPlainIssue(t, rig.handler, "OPEN")
	seedMember(t, database, rig.served.deps, "bob@example.com", "restricted", "OPEN")
	for _, use := range []store.SessionUse{
		{Session: plannerSessionID, Person: "alice", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true},
		{Session: reviewerSessionID, Person: "bob@example.com", Project: "OPEN", Projects: []string{"OPEN"}, Broker: true},
	} {
		if _, err := store.RecordSessionUse(t.Context(), database.Pool, use); err != nil {
			t.Fatal(err)
		}
	}
	viewer, err := access.Resolve(t.Context(), database.Pool, model.BrowserActor("bob@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	requests := storetest.Request(t, database)
	ctx := store.WithViewer(t.Context(), store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Open: viewer.Open})
	for _, test := range []struct {
		session string
		want    bool
	}{{plannerSessionID, false}, {reviewerSessionID, true}} {
		var allowed bool
		if err := requests.Pool.QueryRow(ctx, `select `+access.SessionContentClause("$1::text", "$2"), test.session, access.VisibilityArgument(viewer)).Scan(&allowed); err != nil {
			t.Fatal(err)
		}
		if allowed != test.want {
			t.Fatalf("canonical content predicate for %s = %t, want %t", test.session, allowed, test.want)
		}
	}
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	client.subscribeAgent(t, "hidden", plannerSessionID)
	if got := client.agentFrame(t, "hidden", "responder"); got != `{"v":1,"responding":false}` {
		t.Fatalf("another sole user's session answered %s, want no responder", got)
	}
	client.subscribeAgent(t, "own", reviewerSessionID)
	client.agentFrame(t, "own", "responder")
	if got := client.agentFrame(t, "own", "replay"); got != replay {
		t.Fatalf("own session replay = %s, want %s", got, replay)
	}
}
