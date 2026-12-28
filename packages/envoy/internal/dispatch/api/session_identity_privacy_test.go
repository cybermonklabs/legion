package api

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestASessionOfNoProjectIsReadAfterItWritesInAPrivateProject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	const session = "unplaced-session-with-private-work"
	seedExec(t, rig.database, "an unplaced session", `insert into agent_sessions (id, person) values ($1, 'alice')`, session)
	seedExec(t, rig.database, "the listed session", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'title', 'An older listener title')), now(), now() + interval '1 hour')
		on conflict (id) do update set sessions = excluded.sessions, answered = excluded.answered, sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session)
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "private-session-writer", "projects": []string{privateTestProject},
	}, "alice")
	requireTaken(t, "mint the private session writer", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted).Token
	issue := rig.issue(t, privateTestProject, "Private work by an unplaced session", nil)
	written := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body":  "These words belong to the private writer.",
		"actor": model.Actor{Kind: "session", ID: session},
	}, token)
	requireTaken(t, "write in the private project's session", written, http.StatusCreated)
	rig.makePrivate(t)
	wantSessionUse(t, rig.database, session, "", "", "alice", privateTestProject)
	for _, path := range []string{knownSessionsPath(session), "/api/v2/known-sessions?id=" + session} {
		outside := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
		if outside.Code != http.StatusOK || !strings.Contains(outside.Body.String(), session) {
			t.Fatalf("unplaced identity at %s: %d %s; want the session", path, outside.Code, outside.Body.String())
		}
		if strings.Contains(outside.Body.String(), "An older listener title") {
			t.Errorf("unplaced identity at %s disclosed a stale title: %s", path, outside.Body.String())
		}
	}
	ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "bob", Sees: []string{brokerTestProject}})
	var role string
	var identity, words bool
	if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text,
		exists (select from agent_sessions where id = $1),
		exists (select from comments where author->>'id' = $1)`, session).Scan(&role, &identity, &words); err != nil {
		t.Fatal(err)
	}
	if role != store.RequestRole || !identity || words {
		t.Errorf("raw reader role=%s identity=%t private words=%t; want dispatch_app, true, false", role, identity, words)
	}
}

func TestASessionTitleFollowsTheCredentialThatWroteItLast(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	const session = "session-whose-title-changes-writer"
	seedExec(t, rig.database, "a session with no initial project", `insert into agent_sessions (id, person) values ($1, 'alice')`, session)
	seedExec(t, rig.database, "the listener's stale title", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'title', 'Stale visible title')), now(), now() + interval '1 hour')
		on conflict (id) do update set sessions = excluded.sessions, answered = excluded.answered, sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session)
	issue := rig.issue(t, brokerTestProject, "Title writers", nil)
	write := func(login, title string) {
		t.Helper()
		token := mintPersonalToken(t, rig.handler, login, "title-writer-"+login+title, nil).Token
		response := agentRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": "A titled note.", "actor": model.Actor{Kind: "session", ID: session, Origin: &model.ActorOrigin{SessionTitle: title}},
		}, token)
		requireTaken(t, "stamp "+title, response, http.StatusCreated)
	}
	write("alice", "Alice's title")
	write("bob", "Bob's replacement")
	rig.makePrivate(t)
	for _, read := range []struct{ person, title string }{{"bob", ""}, {"alice", "Bob's replacement"}} {
		response := dispatchRequest(t, rig.handler, http.MethodGet, knownSessionsPath(session), nil, read.person)
		requireTaken(t, "read the latest stored title", response, http.StatusOK)
		listed := decodeBody[knownSessions](t, response).Sessions
		if len(listed) != 1 || deref(listed[0].Title) != read.title {
			t.Fatalf("known session for %s: %s; want the title %q: alice, who sees the hidden project, used the session without a list", read.person, response.Body.String(), read.title)
		}
	}
	seedMember(t, rig.database, rig.deps, "alice", "restricted", "")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	for _, reader := range []struct{ person, want string }{{"alice", ""}, {"bob", "Bob's replacement"}} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: reader.person})
		titles, err := delivery.ResolveSessionTitles(ctx, rig.served.deps.Store.Pool, []string{session})
		if err != nil {
			t.Fatal(err)
		}
		if got := titles[session]; got != reader.want {
			t.Errorf("%s reads title %q; want %q", reader.person, got, reader.want)
		}
	}
}

func TestAHiddenSessionAnswersExactlyAsAMissingOneDoesOnItsOwnedState(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	seedExec(t, rig.database, "a hidden session identity", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ('hidden-state-session', $1, true, 'alice')`, privateTestProject)
	rig.makePrivate(t)
	for _, route := range []struct{ method, prefix, suffix string }{
		{http.MethodPut, "/api/v1/me/agents/", "/state"},
		{http.MethodPatch, "/api/v2/me/marks/agent/", ""},
	} {
		for index, body := range []string{`{"pinned":false}`, `{`, `{"pinned":"yes"}`} {
			var answers []string
			for _, session := range []string{"hidden-state-session", "session-nobody-has-ever-used"} {
				request := httptest.NewRequest(route.method, route.prefix+session+route.suffix, bytes.NewBufferString(body))
				request.Header.Set("Content-Type", "application/json")
				request.Header.Set("X-Dispatch-User", "bob")
				if route.method == http.MethodPatch {
					request.Header.Set(contracts.IdempotencyKeyHeader, fmt.Sprintf("state-%d-%s", index, session))
				}
				response := rig.serve(request)
				answer := fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), session, "<session>"))
				if index == 0 {
					requireTaken(t, "unpin "+session, response, http.StatusOK)
					answer = agentMarkWriteAnswer(t, rig.database, response, session, "bob")
				}
				answers = append(answers, answer)
			}
			if answers[0] != answers[1] {
				t.Errorf("%s body %q: hidden answered %q and missing answered %q; want one answer", route.method, body, answers[0], answers[1])
			}
		}
	}
	pinned := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/me/agents/hidden-state-session/state", map[string]any{"pinned": true}, "bob")
	requireTaken(t, "an outsider pins a session they cannot see", pinned, http.StatusOK)
	if decodeBody[userAgentState](t, pinned).PinnedAt == nil {
		t.Errorf("the outsider's own pin did not read back: %s", pinned.Body.String())
	}
	if got := agentMarkEvents(t, rig.database, "hidden-state-session", "bob", []string{privateTestProject}, false); got != 3 {
		t.Errorf("the log holds %d of the outsider's mark events under the hidden session's project, want 3", got)
	}
	outsider := store.Viewer{Open: true, Person: "bob", Sees: []string{brokerTestProject}}
	requireAgentMarkEventsReadBy(t, rig.served, outsider, "hidden-state-session", 3)
	requireAgentMarkEventsReadBy(t, rig.served, store.Viewer{Open: true, Person: "dave", Sees: []string{brokerTestProject}}, "hidden-state-session", 0)
	requireAgentMarkEventsReadBy(t, rig.served, store.Viewer{Open: true, Person: "alice", Sees: []string{brokerTestProject, privateTestProject}}, "hidden-state-session", 3)
	ctx := store.WithViewer(t.Context(), outsider)
	rows, err := rig.served.deps.Store.Pool.Query(ctx, `select id from agent_sessions where id = 'hidden-state-session'`)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(ids) != 0 {
		t.Fatalf("raw hidden sessions = %v, error %v; want none", ids, err)
	}
	states := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/me/agents/state", nil, "bob")
	if states.Code != http.StatusOK || !strings.Contains(states.Body.String(), "hidden-state-session") {
		t.Errorf("state list for the mark's maker: %d %s; want their own hidden-session pin", states.Code, states.Body.String())
	}
}
