//go:build testhooks

package access_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAgentMarkEventsKeepHiddenAndMissingEqualForTheirMaker(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Lifetime: t.Context()})
	const hidden, missing, visible = "hidden-own-mark-session", "absent-own-mark-session", "visible-own-mark-session"
	apitest.SeedExec(t, rig.Database, "a hidden and a visible session", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice'), ($3, $4, true, 'alice')`, hidden, apitest.PrivateTestProject, visible, apitest.BrokerTestProject)
	rig.MakePrivate(t)
	server := httptest.NewServer(rig.Handler)
	testcleanup.Add(t, server.Close)
	bobAgent := testserver.PersonalTokenOwnedBy(t, rig.Database, "bob")
	bobPerson := testserver.PersonalTokenOwnedBy(t, rig.Database, "bob", model.ScopePerson)
	const bobSessionToken = "bob-session-token-with-person-scope"
	bobSession := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	bobSession.Person, bobSession.Session = "bob", "bob-person-scoped-session"
	rig.Broker.Says(bobSessionToken, bobSession)
	const projectAgent = "alice's agent of the public project"
	type markReader struct {
		name   string
		header func() http.Header
		send   func(path string) *httptest.ResponseRecorder
		want   []string
	}
	browser := func(person string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
		}
	}
	bearer := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
		}
	}
	broker := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, path, nil)
		}
	}
	every, seen := []string{missing, hidden, visible}, []string{missing, visible}
	readers := []markReader{
		{"bob", func() http.Header { return apitest.AsUser("bob") }, browser("bob"), every},
		{"bob's personal token with the person scope", func() http.Header { return apitest.WithBearer(bobPerson) }, bearer(bobPerson), every},
		{"bob's broker token with the person scope", func() http.Header {
			return rig.Caller.Presenting(t, http.MethodGet, "/ws/live", bobSessionToken, nil).Header
		}, broker(bobSessionToken), every},
		{"bob's agent without the person scope", func() http.Header { return apitest.WithBearer(bobAgent) }, bearer(bobAgent), seen},
		{"dave", func() http.Header { return apitest.AsUser("dave") }, browser("dave"), seen},
		{"alice", func() http.Header { return apitest.AsUser("alice") }, browser("alice"), every},
		{projectAgent, func() http.Header {
			return rig.Caller.Presenting(t, http.MethodGet, "/ws/live", apitest.ScopedToken, nil).Header
		}, broker(apitest.ScopedToken), seen},
	}
	dial := func(reader markReader) *testserver.SocketClient {
		t.Helper()
		return testserver.OpenLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live?web_build=agent-mark-test", reader.header()).ServedBy(rig.Database).Read()
	}
	after := apitest.EventHead(t, rig.Database)
	clients := make([]*testserver.SocketClient, len(readers))
	for index, reader := range readers {
		clients[index] = dial(reader)
		testserver.SubscribeEvents(t, clients[index], "events", nil)
	}
	var answers []string
	for _, session := range []string{hidden, missing, visible} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/me/agents/"+session+"/state", map[string]any{"pinned": true}, "bob")
		apitest.RequireTaken(t, "pin "+session, response, http.StatusOK)
		if apitest.DecodeBody[core.UserAgentStateForTest](t, response).PinnedAt == nil {
			t.Fatalf("the write lost its pin: %s", response.Body.String())
		}
		answers = append(answers, agentMarkWriteAnswer(t, rig.Database, response, session, "bob"))
	}
	for _, session := range []string{hidden, visible} {
		pinAgent(t, rig.Handler, "alice", session, true)
	}
	if answers[0] != answers[1] || answers[0] != answers[2] {
		t.Errorf("hidden, missing and visible writes differ: %s / %s / %s", answers[0], answers[1], answers[2])
	}
	states := apitest.DecodeBody[core.UserAgentStatesForTest](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/me/agents/state", nil, "bob"))
	if len(states) != 3 || states[hidden].PinnedAt == nil || states[missing].PinnedAt == nil || states[visible].PinnedAt == nil {
		t.Errorf("the maker's state list lost an authored pin: %+v", states)
	}
	left, right := states[hidden], states[missing]
	left.PinnedAt, right.PinnedAt = nil, nil
	if !reflect.DeepEqual(left, right) {
		t.Errorf("hidden and missing state differ: %+v / %+v", left, right)
	}
	listed := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/me/marks?kind=agent", nil, "bob")
	apitest.RequireTaken(t, "list the maker's agent marks", listed, http.StatusOK)
	marks := apitest.DecodeBody[core.PageForTest[core.MarkV2ForTest]](t, listed)
	if marks.Total != 3 || len(marks.Items) != 3 || marks.Offset != 0 {
		t.Fatalf("the maker's mark page lost an authored pin: %s", listed.Body.String())
	}
	for _, mark := range marks.Items {
		if mark.Kind != "agent" || !slices.Contains(every, mark.ID) || mark.Pinned == nil || !*mark.Pinned || mark.PinnedAt == nil {
			t.Errorf("unexpected own mark: %+v", mark)
		}
	}
	marker := rig.Issue(t, apitest.BrokerTestProject, "End of agent marks", nil)
	for index, reader := range readers {
		want := slices.Clone(reader.want)
		slices.Sort(want)
		live := readAgentMarkFrames(t, clients[index], marker)
		if got := agentMarkSessions(t, live, "bob"); !slices.Equal(got, want) {
			t.Errorf("live reader %s gets %v, want %v", reader.name, got, want)
		}
		requireAgentMarksAlike(t, "the live feed of "+reader.name, live, "bob")
		replay := dial(reader)
		if start := testserver.SubscribeEventsStart(t, replay, "events", &after); !start.ReplayComplete {
			t.Fatalf("the agent-mark replay is incomplete: %+v", start)
		}
		replayed := readAgentMarkFrames(t, replay, marker)
		if got := agentMarkSessions(t, replayed, "bob"); !slices.Equal(got, want) {
			t.Errorf("replay reader %s gets %v, want %v", reader.name, got, want)
		}
		requireAgentMarksAlike(t, "the replay of "+reader.name, replayed, "bob")
		if reader.name == projectAgent {
			for where, events := range map[string][]json.RawMessage{"live feed": live, "replay": replayed} {
				if got := agentMarkSessions(t, events, "alice"); !slices.Equal(got, []string{visible}) {
					t.Errorf("the %s gives %s her marks on %v, want %s alone", where, projectAgent, got, visible)
				}
			}
		}
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
			path := fmt.Sprintf("%s?after=%d", base, after)
			body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
				response := reader.send(path)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				return response.Body.String()
			}, func(body string) bool { return strings.Contains(body, "End of agent marks") }, func(body string) string { return body })
			var events []json.RawMessage
			if base == "/api/v2/events" {
				var page core.LogPageForTest[json.RawMessage]
				if err := json.Unmarshal([]byte(body), &page); err != nil {
					t.Fatal(err)
				}
				events = page.Items
			} else if err := json.Unmarshal([]byte(body), &events); err != nil {
				t.Fatal(err)
			}
			if got := agentMarkSessions(t, events, "bob"); !slices.Equal(got, want) {
				t.Errorf("%s reader %s gets %v, want %v", base, reader.name, got, want)
			}
			requireAgentMarksAlike(t, base+" read by "+reader.name, events, "bob")
			if got := agentMarkSessions(t, events, "alice"); reader.name == projectAgent && !slices.Equal(got, []string{visible}) {
				t.Errorf("%s gives %s her marks on %v, want %s alone", base, projectAgent, got, visible)
			}
		}
	}
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		cursor := after
		var paged []json.RawMessage
		for range 20 {
			response := bearer(bobAgent)(fmt.Sprintf("%s?after=%d&limit=1", base, cursor))
			apitest.RequireTaken(t, base+" limit=1", response, http.StatusOK)
			var items []json.RawMessage
			if base == "/api/v2/events" {
				items = apitest.DecodeBody[core.LogPageForTest[json.RawMessage]](t, response).Items
			} else {
				items = apitest.DecodeBody[[]json.RawMessage](t, response)
			}
			if len(items) == 0 {
				break
			}
			paged = append(paged, items...)
			var head struct {
				ID int64 `json:"id"`
			}
			if err := json.Unmarshal(items[len(items)-1], &head); err != nil {
				t.Fatal(err)
			}
			cursor = head.ID
		}
		if !strings.Contains(fmt.Sprintf("%s", paged), "End of agent marks") {
			t.Errorf("%s read one event at a time ends before the marker: %s", base, paged)
		}
		if got := agentMarkSessions(t, paged, "bob"); !slices.Equal(got, seen) {
			t.Errorf("%s read one event at a time gives bob's agent %v, want %v", base, got, seen)
		}
	}
	for _, session := range []string{hidden, missing} {
		refused := apitest.AgentRequest(t, rig.Handler, http.MethodPut, "/api/v1/me/agents/"+session+"/state", map[string]any{"pinned": true}, bobAgent)
		if refused.Code != http.StatusForbidden {
			t.Errorf("agent token without person scope marking %s: %d %s, want 403", session, refused.Code, refused.Body.String())
		}
	}
	noCredentialCtx := store.WithViewerSource(core.WithHeldViewerForTest(t.Context(), model.Viewer{Person: "bob", Open: true, Sees: []string{apitest.BrokerTestProject}, AnyPrivate: true}), core.ServerStoreViewerForTest(rig.Served.Server))
	if events, err := api.ServerReadEventsAfterIDForTest(rig.Served, noCredentialCtx, model.Actor{Kind: "user", ID: "bob"}, after, apitest.EventHead(t, rig.Database), core.MaxEventReplayForTest); !errors.Is(err, access.ErrUnresolvedActor) {
		t.Errorf("a person with no credential reads %d events (%v), want the read refused", len(events), err)
	}
	requireAgentMarkEventsReadBy(t, rig.Served, store.Viewer{Person: "bob", Open: true, Sees: []string{apitest.BrokerTestProject}}, hidden, 1)
	requireAgentMarkEventsReadBy(t, rig.Served, store.Viewer{Person: "dave", Open: true, Sees: []string{apitest.BrokerTestProject}}, hidden, 0)
}

func agentMarkWriteAnswer(t *testing.T, database *store.Store, response *httptest.ResponseRecorder, session, person string) string {
	t.Helper()
	if response.Code != http.StatusOK {
		return fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), session, "<session>"))
	}
	answer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	var receipt struct {
		EventIDs []int64 `json:"event_ids"`
	}
	if err := json.Unmarshal(answer["write_recipients"], &receipt); err != nil || len(receipt.EventIDs) != 1 {
		t.Fatalf("the mark write does not name its one event: %v %s", err, response.Body.String())
	}
	var named bool
	if err := database.Pool.QueryRow(t.Context(), `select type='user_agent_state.updated'
		and payload = jsonb_build_object('session_id',$2::text,'login',$3::text) from events where id=$1`,
		receipt.EventIDs[0], session, person).Scan(&named); err != nil || !named {
		t.Fatalf("the own-mark read rule permits only the login and session ID the person supplied; the receipt names no such event: %v %s", err, response.Body.String())
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(answer["write_recipients"], &fields); err != nil {
		t.Fatal(err)
	}
	fields["event_ids"] = json.RawMessage(`[0]`)
	encoded, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	answer["write_recipients"] = encoded
	if at, present := answer["pinned_at"]; present {
		var stamp string
		if err := json.Unmarshal(at, &stamp); err != nil {
			t.Fatal(err)
		}
		if _, err := time.Parse(time.RFC3339Nano, stamp); err != nil {
			t.Fatal(err)
		}
		answer["pinned_at"] = json.RawMessage(`"<time>"`)
	}
	encoded, err = json.Marshal(answer)
	if err != nil {
		t.Fatal(err)
	}
	return strings.ReplaceAll(string(encoded), session, "<session>")
}

func readAgentMarkFrames(t *testing.T, client *testserver.SocketClient, marker string) []json.RawMessage {
	t.Helper()
	var events []json.RawMessage
	for range api.MaxLiveReplayForTest {
		frame, event := testserver.NextEvent(t, client, "events")
		if event.IssueKey != nil && *event.IssueKey == marker {
			return events
		}
		events = append(events, frame.Event)
	}
	t.Fatal("the marker after the agent marks never arrived")
	return nil
}

func agentMarkSessions(t *testing.T, events []json.RawMessage, person string) []string {
	t.Helper()
	var sessions []string
	for _, raw := range events {
		var event struct {
			Type    string                           `json:"type"`
			Payload model.UserAgentStateEventPayload `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == "user_agent_state.updated" && event.Payload.Login == person {
			sessions = append(sessions, event.Payload.SessionID)
		}
	}
	slices.Sort(sessions)
	return sessions
}

func requireAgentMarksAlike(t *testing.T, where string, events []json.RawMessage, person string) {
	t.Helper()
	var first string
	for _, raw := range events {
		var event map[string]any
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		payload, _ := event["payload"].(map[string]any)
		if event["type"] != "user_agent_state.updated" || payload["login"] != person {
			continue
		}
		session, _ := payload["session_id"].(string)
		delete(event, "id")
		delete(event, "created_at")
		encoded, err := json.Marshal(event)
		if err != nil {
			t.Fatal(err)
		}
		alike := strings.ReplaceAll(string(encoded), session, "<session>")
		if first == "" {
			first = alike
		}
		if alike != first {
			t.Errorf("%s tells one of %s's marks from another: %s / %s", where, person, first, alike)
		}
	}
}

func requireAgentMarkEventsReadBy(t *testing.T, served *api.ServerForTest, viewer store.Viewer, session string, want int) {
	t.Helper()
	var role string
	var count int
	ctx, _ := storetest.WithOwnRequestStatements(store.WithViewer(t.Context(), viewer))
	err := served.Deps.Store.Pool.QueryRow(ctx, `
		select current_user::text, count(*) from events
		where type = 'user_agent_state.updated' and payload->>'session_id' = $1`, session).Scan(&role, &count)
	if err != nil || role != store.RequestRole || count != want {
		t.Errorf("viewer %+v reads %d mark events of %s as %q (%v), want %d as %s", viewer, count, session, role, err, want, store.RequestRole)
	}
}

func TestAnAgentsEventListsServeTheOwnMarksItsRosterShows(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const hidden, missing, unplaced, visible = "a-hidden-session", "b-missing-session", "c-unplaced-session", "d-visible-session"
	testserver.SeedMember(t, rig.Database, rig.Deps, "carol", "restricted", apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "the placed sessions", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice'), ($3, $4, true, 'alice')`, hidden, apitest.PrivateTestProject, visible, apitest.BrokerTestProject)
	apitest.SeedExec(t, rig.Database, "the unplaced session", `insert into agent_sessions (id, person) values ($1, 'carol')`, unplaced)
	rig.MakePrivate(t)
	sessions := []string{hidden, missing, unplaced, visible}
	for _, person := range []string{"alice", "bob", "carol"} {
		for _, session := range sessions {
			pinAgent(t, rig.Handler, person, session, true)
		}
	}
	rig.Issue(t, apitest.PrivateTestProject, "A private issue beside the marks", nil)
	const last = "The last event of the roster test"
	rig.Issue(t, apitest.BrokerTestProject, last, nil)
	var through int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select max(id) from events where type = 'issue.created'`).Scan(&through); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, person string
		projects     []string
		want         []string
	}{
		{"a full member's agent outside the private project", "bob", []string{}, []string{missing, unplaced, visible}},
		{"the private project owner's agent of the public project", "alice", []string{apitest.BrokerTestProject}, []string{missing, unplaced, visible}},
		{"the private project owner's agent of the private project", "alice", []string{apitest.PrivateTestProject}, sessions},
		{"a limited member's agent, whose own session has an incomplete history", "carol", []string{apitest.BrokerTestProject}, []string{visible}},
	} {
		t.Run(row.name, func(t *testing.T) {
			minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
				"name": row.name, "scopes": []string{}, "projects": row.projects,
			}, row.person)
			apitest.RequireTaken(t, "mint the agent's token", minted, http.StatusCreated)
			token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
			agent := model.Actor{Kind: "session", Owner: &row.person, Credential: &model.Credential{Projects: row.projects}}
			viewer, err := rig.Served.ViewerOf(t.Context(), agent)
			if err != nil {
				t.Fatal(err)
			}
			ctx := store.WithViewerSource(core.WithHeldViewerForTest(t.Context(), viewer), core.ServerStoreViewerForTest(rig.Served.Server))
			roster, err := rig.Served.SessionsInList(ctx, sessions, viewer)
			if err != nil {
				t.Fatal(err)
			}
			if got := slices.Sorted(maps.Keys(roster)); !slices.Equal(got, row.want) {
				t.Fatalf("the roster shows %v, want %v", got, row.want)
			}
			var others []int64
			if err := rig.Served.Deps.Store.Pool.QueryRow(ctx, `select array_agg(id order by id) from events
				where id <= $1 and type <> 'user_agent_state.updated'`, through).Scan(&others); err != nil || len(others) == 0 {
				t.Fatalf("row security shows %d other events (%v), want some", len(others), err)
			}
			for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
				body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
					response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
					apitest.RequireTaken(t, path, response, http.StatusOK)
					return response.Body.String()
				}, func(body string) bool { return strings.Contains(body, last) }, func(body string) string { return body })
				if path == "/api/v2/events" {
					var page struct {
						Items json.RawMessage `json:"items"`
					}
					if err := json.Unmarshal([]byte(body), &page); err != nil {
						t.Fatal(err)
					}
					body = string(page.Items)
				}
				var events []json.RawMessage
				var heads []struct {
					ID   int64  `json:"id"`
					Type string `json:"type"`
				}
				if err := errors.Join(json.Unmarshal([]byte(body), &events), json.Unmarshal([]byte(body), &heads)); err != nil {
					t.Fatal(err)
				}
				if got := agentMarkSessions(t, events, row.person); !slices.Equal(got, row.want) {
					t.Errorf("%s gives the agent its person's marks on %v, want the roster's %v", path, got, row.want)
				}
				var listed []int64
				for _, event := range heads {
					if event.ID <= through && event.Type != "user_agent_state.updated" {
						listed = append(listed, event.ID)
					}
				}
				if !slices.Equal(listed, others) {
					t.Errorf("%s lists the other events %v, want row security's %v", path, listed, others)
				}
			}
		})
	}
}

func TestALimitedMemberMarksTheirOwnUnplacedSession(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	const member, session = "carol", "limited-member-unplaced-session"
	apitest.SeedExec(t, rig.Database, "the member's unplaced session", `insert into agent_sessions (id, person) values ($1, $2)`, session, member)
	testserver.SeedMember(t, rig.Database, rig.Deps, member, "restricted", apitest.BrokerTestProject)
	rig.MakePrivate(t)
	const state = "/api/v1/me/agents/" + session + "/state"
	marks := []struct {
		name, method, path string
		body               func(root, answer, now string) map[string]any
	}{
		{"pin", http.MethodPut, state, func(_, _, _ string) map[string]any { return map[string]any{"pinned": true} }},
		{"read a reply by id", http.MethodPut, state, func(_, answer, _ string) map[string]any { return map[string]any{"read_replies": []string{answer}} }},
		{"read through", http.MethodPut, state, func(_, _, now string) map[string]any { return map[string]any{"read_through": now} }},
		{"unpin through the v2 mark", http.MethodPatch, "/api/v2/me/marks/agent/" + session, func(_, _, _ string) map[string]any { return map[string]any{"pinned": false} }},
		{"pin through the v2 items", http.MethodPatch, "/api/v2/me/marks", func(_, _, _ string) map[string]any {
			return map[string]any{"items": []map[string]any{{"kind": "agent", "id": session, "pinned": true}}}
		}},
		{"read through the v2 filter", http.MethodPatch, "/api/v2/me/marks", func(_, _, now string) map[string]any {
			return map[string]any{"filter": map[string]any{"kind": []string{"agent"}}, "set": map[string]any{"read_through": now}}
		}},
		{"read the Inbox", http.MethodPost, "/api/v1/me/inbox/read", func(_, _, now string) map[string]any {
			return map[string]any{"read_through": now, "kind": []string{"agent"}}
		}},
		{"read the Inbox by type", http.MethodPost, "/api/v1/me/inbox/read-by-type", func(_, _, now string) map[string]any {
			return map[string]any{"read_through": now, "type": []string{"agent"}}
		}},
		{"dismiss a row", http.MethodPost, "/api/v1/me/inbox/dismiss", func(root, _, _ string) map[string]any {
			return testserver.DismissBody(t, rig.Database, member, []string{api.InboxDismissAgentPrefixForTest + root})
		}},
		{"dismiss by type", http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", func(_, _, now string) map[string]any {
			return map[string]any{"dismiss_through": now, "type": []string{"agent"}}
		}},
	}
	for index, mark := range marks {
		var root, answer string
		if err := rig.Database.Pool.QueryRow(t.Context(), `with root as (
			insert into messages (author, body, target)
			values (jsonb_build_object('kind','user','id',$1::text,'project',$3::text), 'A question', 'session:' || $2::text)
			returning id, target
		), reply as (
			insert into messages (author, body, target, in_reply_to)
			select jsonb_build_object('kind','session','id',$2::text,'project',$3::text), 'An answer', target, id from root
			returning id
		) select root.id::text, reply.id::text from root cross join reply`, member, session, apitest.BrokerTestProject).Scan(&root, &answer); err != nil {
			t.Fatal(err)
		}
		now := testserver.DatabaseNow(t, rig.Database.Pool).UTC().Format(time.RFC3339Nano)
		written := apitest.DispatchRequest(t, rig.Handler, mark.method, mark.path, mark.body(root, answer, now), member)
		apitest.RequireTaken(t, mark.name, written, http.StatusOK)
		if got := agentMarkEvents(t, rig.Database, session, member, []string{}, true); got != index+1 {
			t.Fatalf("after %q the log holds %d protected mark events, want %d", mark.name, got, index+1)
		}
	}
	const last = "End of limited member marks"
	rig.Issue(t, apitest.BrokerTestProject, last, nil)
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
		body := apitest.AwaitHorizonRead(t, rig.Database, path, func() string {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, member)
			apitest.RequireTaken(t, path, response, http.StatusOK)
			return response.Body.String()
		}, func(body string) bool { return strings.Contains(body, last) }, func(body string) string { return body })
		var events []json.RawMessage
		if path == "/api/v2/events" {
			var page core.LogPageForTest[json.RawMessage]
			if err := json.Unmarshal([]byte(body), &page); err != nil {
				t.Fatal(err)
			}
			events = page.Items
		} else if err := json.Unmarshal([]byte(body), &events); err != nil {
			t.Fatal(err)
		}
		if got := agentMarkSessions(t, events, member); len(got) != len(marks) {
			t.Errorf("%s gives the limited maker %d of their marks, want %d", path, len(got), len(marks))
		}
	}
	requireAgentMarkEventsReadBy(t, rig.Served, store.Viewer{Person: member, Sees: []string{apitest.BrokerTestProject}}, session, len(marks))
	requireAgentMarkEventsReadBy(t, rig.Served, store.Viewer{Person: "dave", Sees: []string{apitest.BrokerTestProject}}, session, 0)
	requireAgentMarkEventsReadBy(t, rig.Served, store.Viewer{Person: "dave", Open: true, Sees: []string{apitest.BrokerTestProject}}, session, len(marks))
}

func agentMarkEvents(t *testing.T, database *store.Store, session, person string, targets []string, ownerRequired bool) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `
		select count(*) from events
		where type = 'user_agent_state.updated' and payload->>'session_id' = $1 and payload->>'login' = $2::text
		  and writer_person = $2::text and writer_project is null and writer_recorded and owner = 'person:' || $2::text
		  and target_project_keys = $3::text[] and target_owner_required = $4`,
		session, person, targets, ownerRequired).Scan(&count); err != nil {
		t.Fatalf("read %s's mark events of %s: %v", person, session, err)
	}
	return count
}

func TestAgentMarkRecoveryWithholdsRevokedFramesAndKeepsGaps(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, maker string
		agent       bool
		want        []string
	}{
		{"another person's marks", "alice", false, nil},
		{"the maker's marks read by their agent", "bob", true, nil},
		{"the maker's marks read by the maker", "bob", false, []string{"CLOSING-session", "SHUT-session"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			held := &testserver.HeldWrites{}
			rig := testserver.NewLiveSocketRig(t, testserver.TestServerOptions{LiveSocketPingClock: clocktest.Held(), LiveSocketClock: clocktest.Held()}, held.Listen)
			issue := testserver.CreatePlainIssue(t, rig.Handler, "OPEN")
			for _, project := range []string{"SHUT", "CLOSING"} {
				testserver.CreatePlainIssue(t, rig.Handler, project)
				apitest.SeedExec(t, rig.Database, "the session in "+project, `insert into agent_sessions (id, project_key, placed_by_broker)
					values ($1, $2, true)`, project+"-session", project)
			}
			closeProject := func(project string) {
				t.Helper()
				apitest.AccessWrite(t, rig.Database, "close "+project, func(tx pgx.Tx) error {
					by := model.Actor{Kind: "user", ID: "alice"}
					if _, _, err := access.SetOwner(t.Context(), tx, rig.Served.Deps.Events, project, "alice", by); err != nil {
						return err
					}
					_, _, err := access.SetVisibility(t.Context(), tx, rig.Served.Deps.Events, project, model.ProjectPrivate, by)
					return err
				})
				api.ServerSocketAccessForTest(rig.Served).Invalidate()
			}
			closeProject("SHUT")
			header := apitest.AsUser("bob")
			if row.agent {
				header = apitest.WithBearer(testserver.PersonalTokenOwnedBy(t, rig.Database, "bob"))
			}
			client := rig.DialBuild(t, "dev", header)
			testserver.SubscribeEvents(t, client, "events", nil)
			socket := rig.Sockets(t, 1)[0]
			held.Hold(t)
			first := apitest.SeedEvents(t, rig.Database, issue, 1, 0)
			apitest.WaitUntil(t, "the writer held in the first public frame", func() bool { return held.Waiting.Load() > 0 })
			pinAgent(t, rig.Handler, row.maker, "SHUT-session", true)
			pinAgent(t, rig.Handler, row.maker, "CLOSING-session", true)
			last := apitest.SeedEvents(t, rig.Database, issue, 1, 0)
			queued := 2
			if row.want != nil {
				queued = 3
			}
			apitest.WaitUntil(t, "the marks and the public frame queued behind the held write", func() bool { return len(socket.Stream) >= queued })
			closeProject("CLOSING")
			held.Release()
			end := apitest.SeedEvents(t, rig.Database, issue, 1, 0)
			var ids []int64
			var frames []json.RawMessage
			for range api.MaxLiveReplayForTest {
				frame, event := testserver.NextEvent(t, client, "events")
				ids, frames = append(ids, event.ID), append(frames, frame.Event)
				if event.ID == end {
					break
				}
			}
			if got := agentMarkSessions(t, frames, row.maker); !slices.Equal(got, row.want) {
				t.Errorf("the socket gets %s's marks on %v, want %v", row.maker, got, row.want)
			}
			for _, id := range []int64{first, last, end} {
				if !slices.Contains(ids, id) {
					t.Errorf("recovery lost public event %d from %v", id, ids)
				}
			}
		})
	}
}
