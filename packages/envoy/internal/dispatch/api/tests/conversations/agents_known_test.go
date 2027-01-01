//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	knownTitled         = "s-known-titled"
	knownUntitled       = "s-known-untitled"
	knownActivity       = "s-ended-activity"
	knownConversation   = "s-ended-conversation"
	knownDelivery       = "s-ended-delivery"
	knownMention        = "s-ended-mention"
	knownFile           = "s-ended-file"
	knownFollower       = "s-ended-follower"
	knownPendingMention = "s-pending-mention"
	knownGivenUp        = "s-given-up-mention"
	knownPersonOnly     = "s-person-only"
	knownNever          = "s-never-held"
)

func knownSessionsFixture(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	for _, write := range []struct {
		what      string
		statement string
		args      []any
	}{
		{"the project", `insert into projects (key, name, default_assignee) values ('KNOWN', 'Known', 'alice')`, nil},
		{"the issue", `insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('KNOWN-1', 'KNOWN', 1, 'Known sessions', 'todo', '{"kind":"user","id":"alice"}', 'U')`, nil},
		{"the registry copy", `insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, $1::jsonb, now(), now() + interval '5 seconds')
			on conflict (id) do update
			set answered = excluded.answered, sessions = excluded.sessions,
			    sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
			[]any{fmt.Sprintf(`[{"session_id":%q,"title":"Planner","state":"live"},{"session_id":%q,"title":"","state":"unresponsive"}]`,
				knownTitled, knownUntitled)}},
		{"a session's event and a person's", `insert into events (issue_key, seq, type, actor, payload, notify) values
			('KNOWN-1', 1, 'message.created', jsonb_build_object('kind', 'session', 'id', $1::text), '{}', false),
			('KNOWN-1', 2, 'message.created', jsonb_build_object('kind', 'user', 'id', $2::text), '{}', false)`,
			[]any{knownActivity, knownPersonOnly}},
		{"a direct message to a session", `insert into messages (issue_key, author, body, target)
			values (null, '{"kind":"user","id":"alice"}', 'Are you still there?', 'session:' || $1::text)`,
			[]any{knownConversation}},
		{"a delivery of a role's message to a session", `with message as (
				insert into messages (issue_key, author, body, target)
				values ('KNOWN-1', '{"kind":"user","id":"alice"}', 'For the planner.', 'role:planner')
				returning id
			)
			insert into message_deliveries (message_id, attempt, delivery, session_id, state, requested_by)
			select id, 1, 'aside', $1, 'failed', '{"kind":"user","id":"alice"}' from message`,
			[]any{knownDelivery}},
		{"a mention delivered to a session", `with comment as (
				insert into comments (issue_key, author, body)
				values ('KNOWN-1', '{"kind":"user","id":"alice"}', 'Over to the reviewer.')
				returning id
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select id, 'role:reviewer', 1, 'aside', $1, 'failed' from comment`,
			[]any{knownMention}},
		{"a file of a session's conversation", `insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'photo-png', 'photo.png', 'image', '{"kind":"user","id":"alice"}')`,
			[]any{knownFile}},
		{"an ask a session follows", `with ask as (
				insert into asks (issue_key, author, question, state)
				values ('KNOWN-1', '{"kind":"user","id":"alice"}', 'Which option?', 'open')
				returning id
			)
			insert into ask_followers (ask_id, session_id) select id, $1 from ask`,
			[]any{knownFollower}},
		{"a pending mention of a session and one given up with no answer", `with comment as (
				insert into comments (issue_key, author, body)
				values ('KNOWN-1', '{"kind":"user","id":"alice"}', 'Over to the two sessions.')
				returning id
			)
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			select id, 'session:' || $1::text, 1, 'aside', null, 'pending' from comment
			union all
			select id, 'session:' || $2::text, 1, 'aside', null, 'failed' from comment`,
			[]any{knownPendingMention, knownGivenUp}},
	} {
		if _, err := database.Pool.Exec(ctx, write.statement, write.args...); err != nil {
			t.Fatalf("write %s: %v", write.what, err)
		}
	}
}

func knownSessionsPath(ids ...string) string {
	return "/api/v1/agents/known?" + url.Values{"id": ids}.Encode()
}

func askKnownSessions(t *testing.T, handler http.Handler, ids ...string) []access.KnownSessionForTest {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, knownSessionsPath(ids...), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("ask about %v: status=%d body=%s", ids, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[access.KnownSessionsForTest](t, response).Sessions
}

// One request carries every id a page holds, and the answer lists exactly those Dispatch holds a
// record of, in the order asked and each once: the registry copy's two sessions with the title
// it holds (null where it holds none), and each ended session by the one record it left, while an
// id no agent ever held and a person's login are absent.
func TestKnownSessionsAnswersTheAskedSessionsWithARecordInTheOrderAsked(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	knownSessionsFixture(t, database)

	got := askKnownSessions(t, handler,
		knownNever, knownFollower, knownTitled, knownActivity, knownUntitled, knownPersonOnly,
		knownConversation, knownDelivery, knownMention, knownFile, knownTitled, knownFollower)
	want := []access.KnownSessionForTest{
		{SessionID: knownFollower},
		{SessionID: knownTitled, Title: new("Planner")},
		{SessionID: knownActivity},
		{SessionID: knownUntitled},
		{SessionID: knownConversation},
		{SessionID: knownDelivery},
		{SessionID: knownMention},
		{SessionID: knownFile},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("known sessions = %s, want %s", knownSessionsText(got), knownSessionsText(want))
	}
}

// Each kind of record makes a session known on its own, so an ended session that left only that
// record is answered, and an id with none is answered an empty list rather than refused.
func TestKnownSessionsCountsEachKindOfRecordOnItsOwn(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	knownSessionsFixture(t, database)

	for record, id := range map[string]string{
		"the registry copy, with a title":      knownTitled,
		"the registry copy, with none":         knownUntitled,
		"an event the session wrote":           knownActivity,
		"a message targeted at the session":    knownConversation,
		"a message delivery to the session":    knownDelivery,
		"a comment delivery to the session":    knownMention,
		"a file of the session's conversation": knownFile,
		"an ask the session follows":           knownFollower,
	} {
		t.Run(record, func(t *testing.T) {
			got := askKnownSessions(t, handler, id)
			if len(got) != 1 || got[0].SessionID != id {
				t.Fatalf("known sessions = %s, want %s alone", knownSessionsText(got), id)
			}
			if wantTitle := id == knownTitled; (got[0].Title != nil) != wantTitle {
				t.Fatalf("%s's title = %v, want one only where the registry copy holds one", id, got[0].Title)
			}
		})
	}
	for what, id := range map[string]string{
		"an id no agent ever held":                 knownNever,
		"a person's login that reads as a session": knownPersonOnly,
		"a mention still on its way":               knownPendingMention,
		"a mention given up with no answer":        knownGivenUp,
	} {
		t.Run(what, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, knownSessionsPath(id), nil, "alice")
			if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != `{"sessions":[]}` {
				t.Fatalf("ask about %s: status=%d body=%s, want 200 and no session", id, response.Code, response.Body.String())
			}
		})
	}
}

// The whole batch is one statement, however many ids it names: the identity is read on the
// untraced pool, and the sight gate's resolve of the caller's viewer is left out
// (withoutViewerResolve), so what is counted is the route's own work.
// If this test fails because it is brittle, delete it.
func TestKnownSessionsReadsTheWholeBatchInOneStatement(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	knownSessionsFixture(t, database)
	counter := &testserver.RoundTrips{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: traced, Identity: apitest.HeaderIdentity(database)})

	ids := make([]string, 0, contracts.KnownSessionsMax)
	ids = append(ids, knownTitled, knownActivity, knownFile, knownFollower)
	for len(ids) < contracts.KnownSessionsMax {
		ids = append(ids, fmt.Sprintf("s-unheld-%d", len(ids)))
	}
	counter.Take()
	ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, knownSessionsPath(ids...), nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	counted := apitest.WithoutViewerResolve(t, counter.Take())
	if response.Code != http.StatusOK {
		t.Fatalf("ask about %d sessions: status=%d body=%s", len(ids), response.Code, response.Body.String())
	}
	if got := apitest.DecodeBody[access.KnownSessionsForTest](t, response).Sessions; len(got) != 4 {
		t.Fatalf("known sessions = %s, want the four with a record", knownSessionsText(got))
	}
	if len(counted) != 1 {
		t.Fatalf("asking about %d sessions made %d round trips, want one:\n%s",
			len(ids), len(counted), strings.Join(apitest.RoundTripLines(counted), "\n"))
	}
}

// id is held to its rule before anything is read, each refusal 400 INVALID_QUERY naming it: a
// value that is no session id, one byte longer than any reference in text names, no id at all,
// and one more than the bound. Each bound itself is admitted, and so is the whole API's session
// parameter.
func TestKnownSessionsRefusesAQueryOutsideItsRule(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	knownSessionsFixture(t, database)

	overBound := make([]string, contracts.KnownSessionsMax+1)
	for index := range overBound {
		overBound[index] = fmt.Sprintf("s-%d", index)
	}
	longest := strings.Repeat("s", core.KnownSessionIDMaxForTest)
	for name, path := range map[string]string{
		"a value holding whitespace":           knownSessionsPath("s one"),
		"a value holding a slash":              knownSessionsPath("agent/s1"),
		"an empty value":                       knownSessionsPath(""),
		"a value one byte past the longest id": knownSessionsPath(knownTitled, longest+"s"),
		"no id at all":                         "/api/v1/agents/known",
		"only the acting session":              "/api/v1/agents/known?session=" + knownTitled,
		"one id more than the bound":           knownSessionsPath(overBound...),
	} {
		t.Run(name, func(t *testing.T) {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			body := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || body.Code != "INVALID_QUERY" {
				t.Fatalf("status=%d body=%.400s, want 400 INVALID_QUERY", response.Code, response.Body.String())
			}
			if !strings.HasPrefix(body.Error, "id ") {
				t.Fatalf("refusal %.400q does not lead with the parameter id", body.Error)
			}
		})
	}
	if got := askKnownSessions(t, handler, overBound[:contracts.KnownSessionsMax]...); len(got) != 0 {
		t.Fatalf("known sessions = %s, want none of the unheld ids", knownSessionsText(got))
	}
	if got := askKnownSessions(t, handler, longest); len(got) != 0 {
		t.Fatalf("known sessions = %.400s, want none for an unheld id at the longest", knownSessionsText(got))
	}
	acting := apitest.DispatchRequest(t, handler, http.MethodGet, knownSessionsPath(knownTitled)+"&session=s-acting", nil, "alice")
	if acting.Code != http.StatusOK || len(apitest.DecodeBody[access.KnownSessionsForTest](t, acting).Sessions) != 1 {
		t.Fatalf("ask with the acting session named: status=%d body=%s, want 200 and the one session", acting.Code, acting.Body.String())
	}
}

// The longest id the route answers for is the longest a dispatch://agent/<session id> reference
// in text names: at it the text is a reference to that session, and one byte past it is none.
func TestKnownSessionsLongestIDIsTheLongestAReferenceNames(t *testing.T) {
	t.Parallel()
	const server = "https://dispatch.test"
	longest := strings.Repeat("s", core.KnownSessionIDMaxForTest)
	got := text.Extract("dispatch://agent/"+longest, text.NewOrigins(server))
	if len(got) != 1 || got[0].Kind != "session" || got[0].ID != longest {
		t.Fatalf("the reference to a session id of %d bytes cites %.200v, want that session", len(longest), got)
	}
	if got := text.Extract("dispatch://agent/"+longest+"s", text.NewOrigins(server)); len(got) != 0 {
		t.Fatalf("the reference to a session id of %d bytes cites %.200v, want nothing", len(longest)+1, got)
	}
}

// A session's record belongs to no project, so every credential answers the known-sessions read on
// both versions as the person's browser does: the deployment's shared token, a person's token with
// and without the person scope, and the broker's tokens for a person, for one project and for a
// service with no person. A `session` parameter is read by nothing, so the person's broker token
// naming another session answers the same. A request with no credential is 401, and so is the
// broker's token for a machine login, which names no session and so authenticates no caller
// (BROKER_TOKEN_NOT_A_SESSION).
func TestKnownSessionsAnswersEveryCredential(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	knownSessionsFixture(t, rig.Database)
	caller := testserver.NewBrokerCaller(t)
	broker := func(name string, says ciphertoken.Introspection) string {
		token := "a-broker-token-" + name
		rig.Broker.Says(token, says)
		return token
	}
	personScoped := apitest.LiveNamedToken(caller.Jkt)
	personScoped.ProjectScope, personScoped.Projects = cipheroauth.ProjectScopePerson, nil
	brokerTokens := map[string]string{
		"a broker token for a person":    broker("person", personScoped),
		"a broker token for one project": broker("project", apitest.LiveNamedToken(caller.Jkt)),
		"a broker token for a service":   broker("service", apitest.ServiceOnlyToken(caller.Jkt)),
	}
	machineLogin := broker("machine", apitest.MachineLoginToken(caller.Jkt))
	bearers := map[string]string{
		"the deployment's shared token":             "agent-token",
		"a person's token holding the person scope": testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson),
		"a person's token holding no scope":         testserver.PersonalTokenHolding(t, rig.Database),
	}

	for _, route := range []string{
		knownSessionsPath(knownActivity),
		"/api/v2/known-sessions?" + url.Values{"id": {knownActivity}}.Encode(),
	} {
		read := func(path string, set func(*http.Request)) *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, path, nil)
			set(request)
			return rig.Serve(request)
		}
		if anonymous := read(route, func(*http.Request) {}); anonymous.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s with no credential: status=%d body=%s, want 401", route, anonymous.Code, anonymous.Body.String())
		}
		if machine := rig.Serve(caller.Presenting(t, http.MethodGet, route, machineLogin, nil)); machine.Code != http.StatusUnauthorized {
			t.Fatalf("GET %s under a broker token for a machine login: status=%d body=%s, want 401", route, machine.Code, machine.Body.String())
		}
		browser := read(route, func(request *http.Request) { request.Header.Set("X-Dispatch-User", "alice") })
		if browser.Code != http.StatusOK || !strings.Contains(browser.Body.String(), knownActivity) {
			t.Fatalf("GET %s in the person's browser: status=%d body=%s, want 200 naming %s",
				route, browser.Code, browser.Body.String(), knownActivity)
		}
		answers := map[string]*httptest.ResponseRecorder{}
		for name, token := range bearers {
			answers[name] = read(route, func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) })
		}
		for name, token := range brokerTokens {
			answers[name] = rig.Serve(caller.Presenting(t, http.MethodGet, route, token, nil))
		}
		answers["a broker token for a person, naming another session"] = rig.Serve(caller.Presenting(t, http.MethodGet,
			route+"&session=s-another", brokerTokens["a broker token for a person"], nil))
		for name, answer := range answers {
			if answer.Code != http.StatusOK || answer.Body.String() != browser.Body.String() {
				t.Errorf("GET %s under %s: status=%d body=%s, want 200 with the browser's answer %s",
					route, name, answer.Code, answer.Body.String(), browser.Body.String())
			}
		}
	}
}

// TestKnownSessionsLeavesOutASessionItsCallerCannotSee holds both versions to the roster's rule: once
// the project of a session's work is private, a full member off its list gets for that session what
// they get for one with no record, a member of the project still gets its row, their agent for another
// project does not, and a session of a public project keeps its row and its title.
func TestKnownSessionsLeavesOutASessionItsCallerCannotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	handler, database, deps := rig.Handler, rig.Database, rig.Deps
	knownSessionsFixture(t, database)
	apitest.CreateTestProject(t, handler, "TALLY")
	apitest.SeedExec(t, database, "the sessions' projects", `insert into session_projects (session_id, project_key)
		values ($1, 'TALLY'), ($2, 'KNOWN') on conflict do nothing`, knownTitled, knownActivity)
	apitest.SeedExec(t, database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	const hiddenTitle = "The cobaltlantern watch"
	apitest.SeedExec(t, database, "a title of each session", `update route_roster set sessions = sessions || jsonb_build_array(
		jsonb_build_object('session_id', $1::text, 'title', $2::text, 'state', 'live'))`, knownActivity, hiddenTitle)
	testserver.SeedMember(t, database, deps, "bob@example.com", "full", "")
	routes := []string{"/api/v1/agents/known?", "/api/v2/known-sessions?"}
	read := func(route, login string, ids ...string) string {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, route+url.Values{"id": ids}.Encode(), nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s of %v for %s: %d %s", route, ids, login, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	for _, route := range routes {
		if both := read(route, "bob@example.com", knownTitled, knownActivity); !strings.Contains(both, knownTitled) || !strings.Contains(both, knownActivity) {
			t.Fatalf("GET %s while no project is private: %s, want both sessions", route, both)
		} else if !strings.Contains(both, hiddenTitle) {
			t.Fatalf("GET %s while no project is private: %s, want the title %q", route, both, hiddenTitle)
		}
	}
	testserver.MakeProjectPrivate(t, database, deps, "KNOWN")
	agent := rig.AgentOf(t, "alice", "TALLY")
	for _, route := range routes {
		asAgent := func(id string) string {
			t.Helper()
			response := agent(http.MethodGet, route+url.Values{"id": {id}}.Encode(), nil)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s of %s for the owner's agent: %d %s", route, id, response.Code, response.Body.String())
			}
			return response.Body.String()
		}
		if got, want := asAgent(knownActivity), asAgent(knownNever); got != want {
			t.Errorf("GET %s of a session of the private project for the owner's agent for TALLY: %s, want an unknown session's answer %s", route, got, want)
		}
		if got := asAgent(knownTitled); !strings.Contains(got, "Planner") {
			t.Errorf("GET %s of a public session for the owner's agent for TALLY: %s, want its title", route, got)
		}
		if got, want := read(route, "bob@example.com", knownActivity), read(route, "bob@example.com", knownNever); got != want {
			t.Errorf("GET %s of a session of the private project: %s, want an unknown session's answer %s", route, got, want)
		}
		if got, want := read(route, "bob@example.com", knownActivity, knownTitled), read(route, "bob@example.com", knownNever, knownTitled); got != want || !strings.Contains(got, "Planner") {
			t.Errorf("GET %s of a hidden and a public session: %s, want %s with the public one's title", route, got, want)
		}
		if owner := read(route, "alice", knownActivity); !strings.Contains(owner, knownActivity) || !strings.Contains(owner, hiddenTitle) {
			t.Errorf("GET %s for the private project's owner: %s, want %s with its title %q", route, owner, knownActivity, hiddenTitle)
		}
	}
}

func knownSessionsText(sessions []access.KnownSessionForTest) string {
	parts := make([]string, len(sessions))
	for index, session := range sessions {
		title := "-"
		if session.Title != nil {
			title = *session.Title
		}
		parts[index] = session.SessionID + "(" + title + ")"
	}
	return "[" + strings.Join(parts, " ") + "]"
}
