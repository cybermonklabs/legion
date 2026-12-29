package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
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
