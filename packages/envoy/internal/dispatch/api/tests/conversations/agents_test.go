//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestAgentsListsLiveSessionsNewestFirstForHumans(t *testing.T) {
	t.Parallel()
	seen := time.Now().Add(-time.Minute)
	listener := envoytest.New(t, envoytest.Live("older", "worker").SeenAt(seen.Add(-time.Second)), envoytest.Live("b", "planner").SeenAt(seen), envoytest.Live("a", "reviewer").SeenAt(seen))
	listener.Follow("older", "t")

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

// GET /api/v1/agents carries the machine label of a session, beside its
// host, which stays where its process runs, and leaves the key out for a session with none, which
// the Agents page lists under its host.
func TestAgentsCarryTheListenersMachineLabelWhereItNamesOne(t *testing.T) {
	t.Parallel()
	pod, box := envoytest.Live("pod", "planner"), envoytest.Live("box", "reviewer").SeenAt(time.Now().Add(-time.Second))
	pod.MachineID, pod.Host, pod.MachineLabel = "example-listener", "example-pod-a", "example-devpods"
	box.MachineID, box.Host = "example-hub", "example-box"
	listener := envoytest.New(t, pod, box)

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

// Each agents list says which sessions Envoy knows by their records alone, both the list whose
// read fetched Envoy's answer and a later one that reads the stored copy of it.
func TestAgentsSayWhichSessionsTheListenerKnowsByTheirRecordsAlone(t *testing.T) {
	t.Parallel()
	registered := envoytest.Away("registered", "reviewer", time.Now().Add(-10*time.Minute))
	registered.MachineID = "box-b"
	listener := envoytest.New(t, envoytest.Unregistered("recorded", "planner", time.Now().Add(-time.Minute)), registered)
	var database *store.Store
	for _, reader := range []string{"the server that fetched the list", "a server that reads the stored list"} {
		handler, opened, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
			Store: database, EnvoyURL: listener.URL, Clock: clocktest.Held(),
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
	if asked := listener.Calls(envoytest.AskEverySession, ""); asked != 1 {
		t.Fatalf("the two servers asked Envoy for its sessions %d times, want 1", asked)
	}
}

func TestAgentsIncludeGroupedOpenAskCountsAndLastActivity(t *testing.T) {
	t.Parallel()
	seen := time.Now()
	planner := envoytest.Session{ID: "planner", Title: "Planner", Dir: "/w/planner", MachineID: "host-a", Roles: []string{"planner"}, Capabilities: []string{"btw"}, Probe: listenerwire.ResolvedLive}
	reviewer := envoytest.Session{ID: "reviewer", Title: "Reviewer", Dir: "/w/reviewer", MachineID: "host-b", Probe: listenerwire.ResolvedLive}
	worker := envoytest.Session{ID: "worker", Title: "Worker", Dir: "/w/worker", MachineID: "host-b", Probe: listenerwire.ResolvedLive}
	listener := envoytest.New(t, planner.SeenAt(seen), reviewer.SeenAt(seen.Add(-time.Second)), worker.SeenAt(seen.Add(-2*time.Second)))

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
	seen := time.Now().Add(-time.Minute)
	listener := envoytest.New(t)
	for oldest, id := range []string{"e", "b", "c", "d", "a"} {
		listener.Set(envoytest.Live(id, id).SeenAt(seen.Add(time.Duration(oldest) * time.Second)))
	}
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
	handler := testserver.AgentsHandlerWithStore(t, listener.URL, database)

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
	listener := envoytest.New(t, envoytest.Live("s1", "planner", "aside", "btw"))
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
		"no answer":    func(t *testing.T) string { return envoytest.Down(t).URL },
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
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{EnvoyURL: envoyURL, SessionsAtListener: true})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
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

// An Envoy that gives no list of sessions has every agents list answer 503
// ENVOY_UNAVAILABLE in Dispatch's own words, and is asked once within the silence window: the
// second list answers the kept failure without asking again. The error of the failed read carries
// words of its own; they reach neither the answer nor the API's own log, whose line of the
// conversion names the code, the operation and the error's structured fields. A list after the
// window asking Envoy again is the cache's own rule (issue_route_status_cache_test.go). The
// window is pastTheRun, so it never closes during the run however slow the machine's second list
// is.
func TestAgentsAnswer503ThroughTheSilenceWindow(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	listener := envoytest.New(t)
	listener.Before(func(context.Context, envoytest.Call) error { return envoytest.Unavailable(canary) })
	_, err := listener.Direct().Sessions(t.Context())
	apitest.RequireCarries(t, "the list of sessions from Envoy", err, canary)
	var logs logtest.Buffer
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Clock: clocktest.Held(),
		Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	(*core.RosterCacheTtlForTest(api.ServerRostersForTest(served))), (*core.RosterCacheSilenceTTLForTest(api.ServerRostersForTest(served))) = apitest.PastTheRun, apitest.PastTheRun
	before := listener.Calls(envoytest.AskEverySession, "")

	for read := 1; read <= 2; read++ {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents", nil, "alice")
		body := response.Body.String()
		if response.Code != http.StatusServiceUnavailable || strings.TrimSpace(body) != `{"code":"ENVOY_UNAVAILABLE","error":"the Envoy listener did not answer"}` {
			t.Fatalf("agents list %d with no answer from Envoy: status %d: %s, want 503 ENVOY_UNAVAILABLE in Dispatch's own words", read, response.Code, body)
		}
	}
	if calls := listener.Calls(envoytest.AskEverySession, "") - before; calls != 1 {
		t.Fatalf("two agents lists inside the silence window asked Envoy for its sessions %d times, want 1", calls)
	}
	apitest.RequireConversionLog(t, logs.String(), canary, "dispatch: the Envoy listener did not answer", "ENVOY_UNAVAILABLE", []string{"GET /api/v1/agents"})
}

// Every read the cache serves shares one session list and its two orders, so agents lists, their
// pages and issue reads running together leave them as they were: no list sorts or cuts one
// in place (the race detector catches the write itself), and each list still comes
// out newest first with the machine_id standing in for a missing host. The shared list is in the order of the ids, oldest
// first, so the sorted order is its reverse.
func TestConcurrentAgentsListsAndIssueReadsLeaveTheSharedListAsTheListenerSentIt(t *testing.T) {
	t.Parallel()
	seen := time.Now()
	oldest := envoytest.Session{ID: "a", Title: "oldest", MachineID: "box-a", Roles: []string{"sre"}, Probe: listenerwire.ResolvedLive}
	middle := envoytest.Session{ID: "b", Title: "middle", MachineID: "box-b", Host: "host-b", Probe: listenerwire.ResolvedLive}
	newest := envoytest.Session{ID: "c", Title: "newest", MachineID: "box-c", Probe: listenerwire.ResolvedLive}
	listener := envoytest.New(t, oldest.SeenAt(seen.Add(-2*time.Second)), middle.SeenAt(seen.Add(-time.Second)), newest.SeenAt(seen))
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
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
	if wantSent := []agentRow{{"a", "box-a"}, {"b", "host-b"}, {"c", "box-c"}}; !reflect.DeepEqual(sent, wantSent) {
		t.Fatalf("the cached session list is %v after the reads, want the list that Envoy gave %v", sent, wantSent)
	}
	if got := listener.Calls(envoytest.AskEverySession, ""); got != 1 {
		t.Fatalf("%d agents lists and %d issue reads inside the TTL asked Envoy for its sessions %d times, want 1", readers, readers, got)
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
	listener := envoytest.New(t, envoytest.Live("ses-live", "worker"))
	database := storetest.Open(t)
	mux := http.NewServeMux()
	lifetime, shutdown := context.WithCancel(context.Background())
	shutdown()
	api.RegisterForTest(mux, lifetime, core.Deps{Store: database, Identity: apitest.HeaderIdentity(database), Envoy: listener.Direct()})

	for read := 1; read <= 2; read++ {
		if got := agentIDs(t, mux); !reflect.DeepEqual(got, []string{"ses-live"}) {
			t.Fatalf("agents list %d during the drain = %v, want the listener's [ses-live]", read, got)
		}
	}
}

// An Envoy that is refilling its list says that the list will be back: the Agents read says so with its
// own code and the time that Envoy gave (1 where that is under a second), never an empty list. Any other
// failure is still Envoy being unavailable.
//
// Each case takes a database of its own, because Envoy's answer is stored for every
// server process to read (route_roster) and the cases run different ones: sharing one
// database would serve the second case the first one's stored silence, with its Retry-After.
func TestAgentsReportsARefillingListenerAsRefilling(t *testing.T) {
	t.Parallel()
	failing := func(failure error) string {
		listener := envoytest.New(t)
		listener.Before(func(context.Context, envoytest.Call) error { return failure })
		return listener.URL
	}
	for after, want := range map[time.Duration]string{7 * time.Second: "7", 0: "1"} {
		handler := testserver.AgentsHandler(t, failing(envoytest.Refilling(after)))
		for _, path := range []string{"/api/v1/agents", "/api/v2/agents"} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			testserver.RequireEnvoyRefilling(t, apptest.ReadOnlyTable(), path, response, want)
		}
	}

	response := apitest.DispatchRequest(t, testserver.AgentsHandler(t, failing(envoytest.Unavailable("service starting"))), http.MethodGet, "/api/v1/agents", nil, "alice")
	if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
		t.Fatalf("an outage that is no refill: status %d: %s, want ENVOY_UNAVAILABLE", response.Code, response.Body.String())
	}
}
