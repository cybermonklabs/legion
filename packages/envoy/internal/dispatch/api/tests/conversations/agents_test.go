//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/presence"
)

func TestAgentsListsLiveSessionsNewestFirstForHumans(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"older","title":"worker","last_seen":100,"port":1,"topics":["t"]},{"session_id":"b","title":"planner","last_seen":200},{"session_id":"a","title":"reviewer","last_seen":200}]`))
	}))
	defer listener.Close()

	response := apitest.DispatchRequest(t, testserver.AgentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]map[string]any](t, response)
	if got := []any{rows[0]["session_id"], rows[1]["session_id"], rows[2]["session_id"]}; !reflect.DeepEqual(got, []any{"a", "b", "older"}) {
		t.Fatalf("order = %v", got)
	}
	if _, leaked := rows[2]["port"]; leaked {
		t.Fatal("port must not be exposed")
	}
	if _, leaked := rows[2]["topics"]; leaked {
		t.Fatal("topics must not be exposed")
	}
	if rows[0]["capabilities"] == nil || rows[0]["roles"] == nil {
		t.Fatalf("missing slices must encode as []: %v", rows[0])
	}
}

// GET /api/v1/agents carries the machine label the listener answered for a session, beside its
// host, which stays where its process runs, and leaves the key out for a session with none, which
// the Agents page lists under its host.
func TestAgentsCarryTheListenersMachineLabelWhereItNamesOne(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[` +
			`{"session_id":"pod","title":"planner","machine_id":"example-listener","host":"example-pod-a","machine_label":"example-devpods","last_seen":200},` +
			`{"session_id":"box","title":"reviewer","machine_id":"example-hub","host":"example-box","last_seen":100}]`))
	}))
	defer listener.Close()

	response := apitest.DispatchRequest(t, testserver.AgentsHandler(t, listener.URL), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]map[string]any](t, response)
	if len(rows) != 2 {
		t.Fatalf("rows = %v, want the two sessions", rows)
	}
	if rows[0]["session_id"] != "pod" || rows[0]["machine_label"] != "example-devpods" || rows[0]["host"] != "example-pod-a" {
		t.Fatalf("labelled row = %v, want machine_label example-devpods beside host example-pod-a", rows[0])
	}
	if label, named := rows[1]["machine_label"]; named {
		t.Fatalf("unlabelled row carries machine_label %v, want the key left out", label)
	}
}

// Each agents list says which sessions the listener knows by their records alone, both the list whose
// read fetched the listener's answer and a later one that reads the stored copy of it.
func TestAgentsSayWhichSessionsTheListenerKnowsByTheirRecordsAlone(t *testing.T) {
	t.Parallel()
	listenerURL, calls := apitest.SessionsListener(t, `[
		{"session_id":"recorded","title":"planner","machine_id":"box-a","state":"unresponsive","capabilities":[],"from_record":true,"last_seen":200},
		{"session_id":"registered","title":"reviewer","machine_id":"box-b","state":"unresponsive","capabilities":[],"last_seen":100}
	]`)
	var database *store.Store
	for _, reader := range []string{"the server that fetched the list", "a server that reads the stored list"} {
		handler, opened, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: database, EnvoyURL: listenerURL, Clock: clocktest.Held(),
		})
		database = opened
		(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s: status %d: %s", reader, response.Code, response.Body.String())
		}
		rows := apitest.DecodeBody[[]map[string]any](t, response)
		if len(rows) != 2 || rows[0]["session_id"] != "recorded" || rows[0]["from_record"] != true {
			t.Fatalf("%s: rows = %v, want the recorded session first with from_record true", reader, rows)
		}
		if told, named := rows[1]["from_record"]; named {
			t.Fatalf("%s: the registered row carries from_record %v, want the key left out", reader, told)
		}
	}
	if asked := calls.Load(); asked != 1 {
		t.Fatalf("the two servers asked the listener %d times, want 1", asked)
	}
}

func TestAgentsIncludeGroupedOpenAskCountsAndLastActivity(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[
			{"session_id":"planner","title":"Planner","dir":"/w/planner","machine_id":"host-a","roles":["planner"],"capabilities":["btw"],"last_seen":200},
			{"session_id":"reviewer","title":"Reviewer","dir":"/w/reviewer","machine_id":"host-b","roles":[],"capabilities":[],"last_seen":100},
			{"session_id":"worker","title":"Worker","dir":"/w/worker","machine_id":"host-b","roles":[],"capabilities":[],"last_seen":50}
		]`))
	}))
	defer listener.Close()

	database := storetest.Open(t)
	ctx := context.Background()
	for _, query := range []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank) values ('TEST-1', 'TEST', 1, 'Test issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank, closed_at) values ('TEST-2', 'TEST', 2, 'Closed issue', 'done', '{"kind":"user","id":"alice"}', 'V', '2026-09-13T11:00:00Z')`,
		`insert into asks (issue_key, author, question, state) values
			('TEST-1', '{"kind":"session","id":"planner"}', 'First open question', 'open'),
			('TEST-1', '{"kind":"session","id":"planner"}', 'Second open question', 'open'),
			('TEST-2', '{"kind":"session","id":"planner"}', 'Closed issue question', 'open')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at) values
			('TEST-1', 1, 'message.created', '{"kind":"session","id":"planner"}', '{}', false, '2026-09-13T13:00:00Z'),
			('TEST-1', 2, 'message.created', '{"kind":"session","id":"planner"}', '{}', false, '2026-09-13T12:00:00Z'),
			('TEST-1', 3, 'message.created', '{"kind":"session","id":"reviewer"}', '{}', false, '2026-09-13T12:30:00Z')`,
	} {
		if _, err := database.Pool.Exec(ctx, query); err != nil {
			t.Fatalf("seed agent enrichment data: %v", err)
		}
	}

	response := apitest.DispatchRequest(
		t,
		testserver.AgentsHandlerWithStore(t, listener.URL, database),
		http.MethodGet,
		"/api/v1/agents",
		nil,
		"alice",
	)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]struct {
		SessionID    string  `json:"session_id"`
		OpenAsks     int     `json:"open_asks"`
		LastActivity *string `json:"last_activity"`
	}](t, response)
	if len(rows) != 3 {
		t.Fatalf("rows = %#v, want three live sessions", rows)
	}
	if rows[0].SessionID != "planner" || rows[0].OpenAsks != 2 {
		t.Fatalf("planner row = %#v, want two open asks from the open issue", rows[0])
	}
	if rows[0].LastActivity == nil || *rows[0].LastActivity != "2026-09-13T13:00:00Z" {
		t.Fatalf("planner activity = %#v, want newest session event", rows[0].LastActivity)
	}
	if rows[1].SessionID != "reviewer" || rows[1].OpenAsks != 0 {
		t.Fatalf("reviewer row = %#v, want no open asks", rows[1])
	}
	if rows[1].LastActivity == nil || *rows[1].LastActivity != "2026-09-13T12:30:00Z" {
		t.Fatalf("reviewer activity = %#v, want its own event", rows[1].LastActivity)
	}
	if rows[2].SessionID != "worker" || rows[2].OpenAsks != 0 || rows[2].LastActivity != nil {
		t.Fatalf("worker row = %#v, want no open asks or activity", rows[2])
	}
}

func TestAPageOfAgentsReadsTheValuesOfItsOwnSessionsAlone(t *testing.T) {
	t.Parallel()
	listenerURL, _ := apitest.SessionsListener(t, `[
		{"session_id":"c","title":"c","last_seen":300},
		{"session_id":"a","title":"a","last_seen":500},
		{"session_id":"e","title":"e","last_seen":100},
		{"session_id":"b","title":"b","last_seen":200},
		{"session_id":"d","title":"d","last_seen":400}
	]`)
	sent := &storetest.SentStatements{}
	database := storetest.SentStore(t, storetest.Open(t), sent)
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TEST', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, status, created_by, rank)
			values ('TEST-1', 'TEST', 1, 'Test issue', 'todo', '{"kind":"user","id":"alice"}', 'U')`,
		`insert into asks (issue_key, author, question, state)
			select 'TEST-1', jsonb_build_object('kind', 'session', 'id', chr(96 + session)), 'A question', 'open'
			from generate_series(1, 5) session, generate_series(1, session) ask`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select 'TEST-1', session, 'message.created', jsonb_build_object('kind', 'session', 'id', chr(96 + session)), '{}', false,
				'2026-09-13T12:00:00Z'::timestamptz + session * interval '1 minute'
			from generate_series(1, 5) session`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the agents' asks and events: %v", err)
		}
	}
	handler := testserver.AgentsHandlerWithStore(t, listenerURL, database)

	type agent struct {
		SessionID    string `json:"session_id"`
		OpenAsks     int    `json:"open_asks"`
		LastActivity string `json:"last_activity"`
	}
	values := map[string]agent{}
	for number, id := range []string{"a", "b", "c", "d", "e"} {
		values[id] = agent{id, number + 1, fmt.Sprintf("2026-09-13T12:0%d:00Z", number+1)}
	}
	for _, read := range []struct {
		name, query string
		want        []string
	}{
		{"the first page", "sort=-last_seen&limit=2", []string{"a", "d"}},
		{"the second page", "sort=-last_seen&limit=2&offset=2", []string{"c", "b"}},
		{"the oldest heartbeats", "sort=last_seen&limit=2", []string{"e", "b"}},
		{"the page after b", "sort=session_id&limit=2&after=b", []string{"c", "d"}},
		{"the last ids", "sort=-session_id&limit=2", []string{"e", "d"}},
		{"the page after the last id", "sort=session_id&limit=2&after=e", nil},
		{"the first page, once the shared list was read in other orders", "sort=-last_seen&limit=2", []string{"a", "d"}},
		{"the first ids, once the shared list was read reversed and cut", "sort=session_id&limit=2", []string{"a", "b"}},
	} {
		before := sent.StatementCount()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?"+read.query, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s, GET /api/v2/agents?%s: status=%d body=%s", read.name, read.query, response.Code, response.Body.String())
		}
		want := make([]agent, 0, len(read.want))
		for _, id := range read.want {
			want = append(want, values[id])
		}
		if page := apitest.DecodeBody[core.PageForTest[agent]](t, response); !slices.Equal(page.Items, want) || page.Total != len(values) {
			t.Errorf("%s, GET /api/v2/agents?%s, holds %v of %d, want %v of %d", read.name, read.query, page.Items, page.Total, want, len(values))
		}
		var asked [][]string
		for _, statement := range sent.StatementsSince(before) {
			if statement.SQL == access.AgentOpenAsksQueryForTest || statement.SQL == access.AgentLastActivityQueryForTest {
				named, _ := statement.Strings(0)
				asked = append(asked, named)
			}
		}
		var wantAsked [][]string
		if len(read.want) > 0 {
			wantAsked = [][]string{read.want, read.want}
		}
		if !reflect.DeepEqual(asked, wantAsked) {
			t.Errorf("%s, GET /api/v2/agents?%s, read open asks and last activity of %v, want those of its page, %v", read.name, read.query, asked, wantAsked)
		}
	}
}

func TestARosterAnswersNoSessionForAnIDItDoesNotList(t *testing.T) {
	t.Parallel()
	roster := core.BuildRouteRosterForTest([]envoy.Session{{SessionID: "ses-first"}, {SessionID: "ses-second"}})
	var answered []string
	for _, session := range roster.SessionsOf([]string{"ses-second", "ses-unlisted", "ses-first"}) {
		answered = append(answered, session.SessionID)
	}
	if want := []string{"ses-second", "ses-first"}; !slices.Equal(answered, want) {
		t.Errorf("the roster answers the sessions %q, want %q and none for ses-unlisted", answered, want)
	}
}

// A bearer session needs to see who advertises which delivery modes before it targets a
// message; the issue-less POST /agents/{session}/messages needs the person scope, which the
// deployment's shared token does not hold.
func TestAgentsListsCapabilitiesForBearerCallers(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"session_id":"s1","title":"planner","last_seen":100,"capabilities":["aside","btw"]}]`))
	}))
	defer listener.Close()
	handler := testserver.AgentsHandler(t, listener.URL)

	request := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil)
	request.Header.Set("Authorization", "Bearer agent-token")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status %d: %s", response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]map[string]any](t, response)
	if len(rows) != 1 || !reflect.DeepEqual(rows[0]["capabilities"], []any{"aside", "btw"}) {
		t.Fatalf("rows = %v", rows)
	}

	response = apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/agents/s1/messages", map[string]any{
		"body": "hi", "delivery": "btw",
		"actor": map[string]string{"kind": "session", "id": "s2"},
	})
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"`+apicode.OAuthScopeRequired.Name()+`"`) {
		t.Fatalf("issue-less targeted message by the shared token: status %d: %s, want 403 %s", response.Code, response.Body.String(), apicode.OAuthScopeRequired.Name())
	}
}

func TestAgentsReportsListenerUnavailable(t *testing.T) {
	t.Parallel()
	for name, envoyURL := range map[string]func(t *testing.T) string{
		"refused":      func(t *testing.T) string { return "http://" + testport.Refused(t) },
		"unconfigured": func(*testing.T) string { return "" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			response := apitest.DispatchRequest(t, testserver.AgentsHandler(t, envoyURL(t)), http.MethodGet, "/api/v1/agents", nil, "alice")
			if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Fatalf("status %d: %s", response.Code, response.Body.String())
			}
		})
	}
}

// A listener URL holding a made-up token as its user name, with nothing listening: the agents
// list answers 503 ENVOY_UNAVAILABLE in Dispatch's own words, and that answer, which any API
// caller reads, holds no part of the token, though net/http's error quotes the request URL with
// only a password masked. Boot refuses such an ENVOY_URL; the answer names none of it all the same.
func TestAgentsListenerUnavailableAnswerHoldsNoTokenOfTheListenersURL(t *testing.T) {
	t.Parallel()
	const token = "madeUpEnvoyToken0123"
	envoyURL := "http://" + token + "@" + testport.Refused(t)
	response := apitest.DispatchRequest(t, testserver.AgentsHandler(t, envoyURL), http.MethodGet, "/api/v1/agents", nil, "alice")
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(body, `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("status %d: %s, want 503 ENVOY_UNAVAILABLE", response.Code, body)
	}
	if strings.Contains(body, token[:10]) {
		t.Errorf("the 503 answer %s holds part of the token", body)
	}
}

func agentIDs(t *testing.T, handler http.Handler) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list agents: status %d: %s", response.Code, response.Body.String())
	}
	rows := apitest.DecodeBody[[]struct {
		SessionID string `json:"session_id"`
	}](t, response)
	ids := make([]string, len(rows))
	for index, row := range rows {
		ids[index] = row.SessionID
	}
	return ids
}

// The agents list and issue reads share the process's one copy of the listener's sessions: an
// agents list, an issue read and a second agents list inside the TTL make one listener call, and
// the second list is the first answer even though the listener's own answer has changed since.
func TestAgentsListsAndIssueReadsWithinTheTTLShareOneListenerCall(t *testing.T) {
	t.Parallel()
	roster := &apitest.FakeRoster{}
	roster.Set("ses-sre", "sre")
	handler, _, served := testserver.CachedRouteStatusServer(t, roster)
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")
	before := roster.Lookups.Load()

	if got := agentIDs(t, handler); !reflect.DeepEqual(got, []string{"ses-sre"}) {
		t.Fatalf("first agents list = %v, want [ses-sre]", got)
	}
	if got := apitest.DetailReach(t, handler, key); got != "live ses-sre" {
		t.Fatalf("issue read after the agents list: %s, want live ses-sre", got)
	}
	roster.End("ses-sre")
	roster.Set("ses-new", "sre")
	if got := agentIDs(t, handler); !reflect.DeepEqual(got, []string{"ses-sre"}) {
		t.Fatalf("second agents list inside the TTL = %v, want the cached [ses-sre]", got)
	}
	if calls := roster.Lookups.Load() - before; calls != 1 {
		t.Fatalf("two agents lists and an issue read inside the TTL made %d listener calls, want 1", calls)
	}
}

// A listener that refuses its session list with words of its own answers every agents list 503
// ENVOY_UNAVAILABLE in Dispatch's own words, and is asked once within the silence window: the
// second list answers the kept failure without asking again. The listener client's error carries
// the listener's words; they reach neither the answer nor the API's own log, whose line of the
// conversion names the code, the operation and the error's structured fields. A list after the
// window asking the listener again is the cache's own rule (issue_route_status_cache_test.go). The
// window is pastTheRun, so it never closes during the run however slow the machine's second list
// is.
func TestAgentsAnswer503ThroughTheSilenceWindow(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	refusal, err := json.Marshal(map[string]string{"error": canary})
	if err != nil {
		t.Fatal(err)
	}
	var lookups atomic.Int32
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		lookups.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write(refusal)
	}))
	testcleanup.Add(t, listener.Close)
	_, _, err = envoy.New(listener.URL).Sessions(t.Context())
	apitest.RequireCarries(t, "the listener client's session list", err, canary)
	var logs logtest.Buffer
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(),
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
	before := lookups.Load()

	for read := 1; read <= 2; read++ {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || strings.TrimSpace(body) != `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not answer"}` {
			t.Fatalf("agents list %d with the listener down: status %d: %s, want 503 ENVOY_UNAVAILABLE in Dispatch's own words", read, response.Code, body)
		}
	}
	if calls := lookups.Load() - before; calls != 1 {
		t.Fatalf("two agents lists inside the silence window made %d listener calls, want 1", calls)
	}
	apitest.RequireConversionLog(t, logs.String(), canary, "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", []string{"GET /api/v1/agents"})
}

// Every read the cache serves shares one session list and its two orders, so agents lists, their
// pages and issue reads running together leave them as they were: no list sorts one, cuts one or
// fills in a host in place (the race detector catches the write itself), and each list still comes
// out newest first with the machine_id standing in for a missing host. The listener sends the sessions oldest first, so the
// sorted order is the reverse of the cached one.
func TestConcurrentAgentsListsAndIssueReadsLeaveTheSharedListAsTheListenerSentIt(t *testing.T) {
	t.Parallel()
	listenerURL, calls := apitest.SessionsListener(t, `[
		{"session_id":"a","title":"oldest","machine_id":"box-a","roles":["sre"],"last_seen":100},
		{"session_id":"b","title":"middle","machine_id":"box-b","host":"host-b","last_seen":200},
		{"session_id":"c","title":"newest","machine_id":"box-c","last_seen":300}
	]`)
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listenerURL})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun
	key := apitest.RoutedIssueKey(t, handler, "role:sre")

	const readers = 8
	agents := make([]*httptest.ResponseRecorder, readers)
	pages := make([]*httptest.ResponseRecorder, readers)
	issues := make([]*httptest.ResponseRecorder, readers)
	pageReads := []struct {
		query string
		want  []string
	}{
		{"sort=session_id&after=a", []string{"b", "c"}},
		{"sort=session_id&limit=2", []string{"a", "b"}},
		{"sort=-session_id&limit=1", []string{"c"}},
		{"sort=last_seen&limit=2", []string{"a", "b"}},
	}
	start := make(chan struct{})
	var done sync.WaitGroup
	for index := range readers {
		done.Add(3)
		go func() {
			defer done.Done()
			<-start
			pages[index] = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?"+pageReads[index%len(pageReads)].query, nil, "alice")
		}()
		go func() {
			defer done.Done()
			<-start
			agents[index] = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		}()
		go func() {
			defer done.Done()
			<-start
			issues[index] = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice")
		}()
	}
	close(start)
	testwait.Returns(t, "the concurrent agents lists and issue reads to return", done.Wait)

	type agentRow struct {
		SessionID string `json:"session_id"`
		Host      string `json:"host"`
	}
	want := []agentRow{{"c", "box-c"}, {"b", "host-b"}, {"a", "box-a"}}
	for index, response := range agents {
		if response.Code != http.StatusOK {
			t.Fatalf("agents list %d: status %d: %s", index, response.Code, response.Body.String())
		}
		if got := apitest.DecodeBody[[]agentRow](t, response); !reflect.DeepEqual(got, want) {
			t.Fatalf("agents list %d = %v, want %v", index, got, want)
		}
	}
	for index, response := range pages {
		read := pageReads[index%len(pageReads)]
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/agents?%s: status %d: %s", read.query, response.Code, response.Body.String())
		}
		var got []string
		for _, row := range apitest.DecodeBody[core.PageForTest[agentRow]](t, response).Items {
			got = append(got, row.SessionID)
		}
		if !slices.Equal(got, read.want) {
			t.Errorf("GET /api/v2/agents?%s holds %v, want %v", read.query, got, read.want)
		}
	}
	after := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/agents?sort=session_id", nil, "alice")
	if page := apitest.DecodeBody[core.PageForTest[agentRow]](t, after); !reflect.DeepEqual(page.Items, []agentRow{{"a", "box-a"}, {"b", "host-b"}, {"c", "box-c"}}) {
		t.Errorf("after the concurrent reads the list by session_id holds %v, want every session", page.Items)
	}
	for index, response := range issues {
		if response.Code != http.StatusOK {
			t.Fatalf("issue read %d: status %d: %s", index, response.Code, response.Body.String())
		}
		issue := apitest.DecodeBody[apitest.RoutedIssue](t, response)
		if got := apitest.ReachText(issue.RouteStatus, issue.RouteHolder); got != "live a" {
			t.Fatalf("issue read %d: %s, want live a", index, got)
		}
	}

	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Lock()
	cached := core.RouteRosterSessionsForTest(core.RosterCacheBuiltForTest(api.ServerRostersForTest(served)))
	core.RosterCacheMuForTest(api.ServerRostersForTest(served)).Unlock()
	sent := make([]agentRow, len(cached))
	for index, session := range cached {
		sent[index] = agentRow{session.SessionID, session.Host}
	}
	if wantSent := []agentRow{{"a", ""}, {"b", "host-b"}, {"c", ""}}; !reflect.DeepEqual(sent, wantSent) {
		t.Fatalf("the cached session list is %v after the reads, want the listener's own %v", sent, wantSent)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("%d agents lists and %d issue reads inside the TTL made %d listener calls, want 1", readers, readers, got)
	}
}

// An agents list whose request ends while it waits on the shared fetch answers 503
// ENVOY_UNAVAILABLE at once, in Dispatch's own words, and the API's log holds one debug line that
// the client closed the request, and no warning that the listener did not answer; the fetch runs
// on, and the next list is its answer.
func TestAnAgentsListWhoseRequestEndsWhileItWaitsOnTheFetchAnswers503(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	mux := http.NewServeMux()
	var logs logtest.Buffer
	_, calls, release := heldRosterMux(t, mux, core.Deps{Store: database, Identity: apitest.HeaderIdentity(database),
		Logger: slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/agents", nil).WithContext(ctx)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		mux.ServeHTTP(response, request)
	}()
	apitest.AwaitCalls(t, calls, 1)
	cancel()
	testwait.Receive(t, "the agents list to answer once its request ended", answered)
	body := response.Body.String()
	if response.Code != http.StatusServiceUnavailable || strings.TrimSpace(body) != `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not answer"}` {
		t.Fatalf("an agents list whose request ended: status %d: %s, want 503 ENVOY_UNAVAILABLE in Dispatch's own words", response.Code, body)
	}
	if closed := logs.Lines(apitest.ClosedByClientLine); strings.Count(closed, "msg=") != 1 || logs.Lines("the Envoy listener did not answer") != "" {
		t.Fatalf("the log of an agents list whose client closed it, want one line %s and no warning about the listener:\n%s", apitest.ClosedByClientLine, logs.String())
	}

	release()
	if got := agentIDs(t, mux); !reflect.DeepEqual(got, []string{"ses-sre"}) {
		t.Fatalf("the next agents list = %v, want the fetch's answer [ses-sre]", got)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("two agents lists made %d listener calls, want 1", got)
	}
}

// While the process drains after a shutdown, the shared fetch, which runs on the process's
// lifetime, cannot answer; an agents list the drain still serves asks a healthy listener on its
// own request and lists its sessions, whether the cache was cold or already holds the shutdown's
// failure.
func TestAnAgentsListDuringAShutdownDrainListsAHealthyListenersSessions(t *testing.T) {
	t.Parallel()
	listenerURL, _ := apitest.SessionsListener(t, `[{"session_id":"ses-live","title":"worker","last_seen":100}]`)
	database := storetest.Open(t)
	mux := http.NewServeMux()
	lifetime, shutdown := context.WithCancel(context.Background())
	shutdown()
	api.RegisterForTest(mux, lifetime, core.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Envoy: envoy.New(listenerURL)})

	for read := 1; read <= 2; read++ {
		if got := agentIDs(t, mux); !reflect.DeepEqual(got, []string{"ses-live"}) {
			t.Fatalf("agents list %d during the drain = %v, want the listener's [ses-live]", read, got)
		}
	}
}

// A listener refilling its list answered the read, and said the list will be back: the Agents
// read says so with its own code and the listener's Retry-After (5, the listener's own, when it
// sent none), never an empty list. Any other 503 is still the listener being unavailable.
//
// Each case takes a database of its own, because the listener's answer is stored for every
// server process to read (route_roster) and the two cases run different listeners: sharing one
// database would serve the second case the first one's stored silence, with its Retry-After.
func TestAgentsReportsARefillingListenerAsRefilling(t *testing.T) {
	t.Parallel()
	for retryAfter, want := range map[string]string{"7": "7", "": "5"} {
		database := storetest.Open(t)
		listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			testserver.AnswerListRefilling(w, retryAfter)
		}))
		testcleanup.Add(t, listener.Close)
		handler := testserver.AgentsHandlerWithStore(t, listener.URL, database)
		for _, path := range []string{"/api/v1/agents", "/api/v2/agents"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), path, response, want)
		}
	}

	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Retry-After", "1")
		core.WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "service starting", "code": "starting"})
	}))
	testcleanup.Add(t, plain.Close)
	response := apitest.DispatchRequest(t, testserver.AgentsHandlerWithStore(t, plain.URL, storetest.Open(t)), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("a 503 without the refilling code: status %d: %s, want ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
}

func TestTheAgentsAnswersSayWhileNoAbsenceIsKnown(t *testing.T) {
	t.Parallel()
	sessions := &apitest.NativeSessions{}
	handler := testserver.NativeServer(t, sessions)
	for _, path := range []string{"/api/v2/agents?limit=1", "/api/v1/agents/states?id=ses-native", "/api/v2/agents/states?id=ses-native"} {
		for _, stands := range []struct {
			name    string
			service presence.ServiceRecord
			want    any
		}{
			{"away", apitest.ReadServiceAway(), true},
			{"back", apitest.ReadServiceBack(), nil},
		} {
			sessions.Stand(stands.service, nil)
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			answer := apitest.DecodeBody[map[string]any](t, response)
			if items, listed := answer["items"].([]any); response.Code != http.StatusOK || !listed || len(items) != 0 || answer["absence_unknown"] != stands.want {
				t.Errorf("GET %s with the read service %s: status=%d body=%s, want no items and absence_unknown %v",
					path, stands.name, response.Code, response.Body.String(), stands.want)
			}
		}
	}
}
