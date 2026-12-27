package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type eventPagesTestPage struct {
	IssueKey string                       `json:"issue_key"`
	Events   []map[string]json.RawMessage `json:"events"`
	Error    *errorBody                   `json:"error"`
}

type eventPagesTestAnswer struct {
	Pages       []eventPagesTestPage `json:"pages"`
	EventsLimit int                  `json:"events_limit"`
}

func newEventPagesTestServer(t *testing.T, options testServerOptions) *routeTour {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, options)
	return &routeTour{handler: handler, database: database, served: served}
}

func eventPagesTestGet(t *testing.T, tour *routeTour, login string) func(string) *httptest.ResponseRecorder {
	t.Helper()
	return func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := newDispatchRequest(t, http.MethodGet, target, nil, login)
		request.Header.Set(displayTreesHeader, "1")
		response := httptest.NewRecorder()
		tour.handler.ServeHTTP(response, request)
		return response
	}
}

func eventPagesTestQuery(keys []string, before map[string]string, limit int) url.Values {
	query := url.Values{"issue": keys, "events_limit": {strconv.Itoa(limit)}}
	for _, key := range keys {
		if cursor, held := before[key]; held {
			query.Add("issue_before", key+":"+cursor)
		}
	}
	return query
}

func readEventPagesTestAnswer(t *testing.T, response *httptest.ResponseRecorder) eventPagesTestAnswer {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read event pages: %d %s, want 200", response.Code, response.Body.String())
	}
	answer := decodeBody[eventPagesTestAnswer](t, response)
	outer := decodeBody[map[string]json.RawMessage](t, response)
	if len(outer) != 2 || outer["pages"] == nil || outer["events_limit"] == nil {
		t.Fatalf("event pages carry fields outside pages and events_limit: %s", response.Body.String())
	}
	var pages []map[string]json.RawMessage
	if err := json.Unmarshal(outer["pages"], &pages); err != nil {
		t.Fatal(err)
	}
	for index, page := range pages {
		if len(page) != 3 || page["issue_key"] == nil || page["events"] == nil || page["error"] == nil {
			t.Fatalf("page %d carries fields outside issue_key, events and error: %s", index, outer["pages"])
		}
		if answer.Pages[index].Events == nil {
			t.Fatalf("page %d has null events, want an array", index)
		}
		for _, event := range answer.Pages[index].Events {
			if len(event) != 4 || event["seq"] == nil || event["type"] == nil || event["created_at"] == nil || event["actor"] == nil {
				t.Fatalf("event carries fields outside seq, type, created_at and actor: %v", event)
			}
		}
	}
	return answer
}

func equalEventPagesToIssueRoute(t *testing.T, get func(string) *httptest.ResponseRecorder, keys []string, before map[string]string, limit int, response *httptest.ResponseRecorder) eventPagesTestAnswer {
	t.Helper()
	answer := readEventPagesTestAnswer(t, response)
	if answer.EventsLimit != limit || len(answer.Pages) != len(keys) {
		t.Fatalf("event pages: limit %d, %d pages; want %d, %d", answer.EventsLimit, len(answer.Pages), limit, len(keys))
	}
	for index, key := range keys {
		got := answer.Pages[index]
		if got.IssueKey != key || got.Error != nil {
			t.Fatalf("page %d: key %q, error %+v; want %s and no error", index, got.IssueKey, got.Error, key)
		}
		query := url.Values{"sort": {"-seq"}, "limit": {strconv.Itoa(limit)}}
		if cursor, held := before[key]; held {
			query.Set("before", cursor)
		}
		old := get("/api/v2/issues/" + url.PathEscape(key) + "/events?" + query.Encode())
		if old.Code != http.StatusOK {
			t.Fatalf("read %s through the issue route: %d %s", key, old.Code, old.Body.String())
		}
		want := decodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, old).Items
		if len(got.Events) != len(want) {
			t.Fatalf("%s before %q: %d events, want the issue route's %d", key, before[key], len(got.Events), len(want))
		}
		previous := maxIntegerColumn + 1
		for at, event := range got.Events {
			for _, field := range []string{"seq", "type", "created_at", "actor"} {
				if !jsonEqual(t, event[field], string(want[at][field])) {
					t.Fatalf("%s before %q event %d %s: %s, want %s", key, before[key], at, field, event[field], want[at][field])
				}
			}
			var seq int
			if err := json.Unmarshal(event["seq"], &seq); err != nil {
				t.Fatal(err)
			}
			if seq >= previous {
				t.Fatalf("%s events are not descending: seq %d follows %d", key, seq, previous)
			}
			previous = seq
		}
	}
	return answer
}

func TestV2EventPagesEqualTheIssueEventsRoute(t *testing.T) {
	t.Parallel()
	tour := newEventPagesTestServer(t, testServerOptions{})
	keys := []string{tour.issueOfEvents(t, 437), tour.issueOfEvents(t, 263)}
	const actors = `[{"kind":"user","id":"alice","proven":true,"unused":"drop"},` +
		`{"kind":"session","id":"session-event-pages","owner":"bob","proven":true,"origin":{"host":"agent.example","cwd":"/work"},"service":"example-service","project":"EXAMPLE"},` +
		`{"kind":"user","id":"bob","act":{"session":"session-event-pages","session_proven":true},"proven":true},` +
		`{"kind":"session","id":"claimed-session","proven":false,"unused":"drop"}]`
	seedExec(t, tour.database, "varied event actors and unused payloads", `
		update events set actor = ($2::jsonb)->(seq % 4),
			payload = jsonb_build_object('unused', repeat('payload ', 128))
		where issue_key = any($1::text[]) and type = 'tour.marker'
	`, keys, actors)
	get := eventPagesTestGet(t, tour, "alice")
	for _, limit := range []int{200, 73} {
		t.Run(strconv.Itoa(limit)+" events per issue", func(t *testing.T) {
			before := map[string]string{}
			active := append([]string(nil), keys...)
			seen := map[string]int{}
			for len(active) > 0 {
				query := eventPagesTestQuery(active, before, limit)
				response := get("/api/v2/events/pages?" + query.Encode())
				answer := equalEventPagesToIssueRoute(t, get, active, before, limit, response)
				next := []string{}
				for _, page := range answer.Pages {
					seen[page.IssueKey] += len(page.Events)
					if len(page.Events) == limit {
						before[page.IssueKey] = string(page.Events[len(page.Events)-1]["seq"])
						next = append(next, page.IssueKey)
					} else if len(page.Events) == 0 {
						t.Fatalf("%s ended on an empty page; fixture should end on a nonempty short page", page.IssueKey)
					}
				}
				active = next
			}
			if seen[keys[0]] != 437 || seen[keys[1]] != 263 {
				t.Fatalf("walked events %v, want all 437 and 263", seen)
			}
		})
	}
	for _, before := range []map[string]string{
		{keys[0]: "401", keys[1]: "80"},
		{keys[0]: "0", keys[1]: strconv.Itoa(maxIntegerColumn)},
	} {
		query := eventPagesTestQuery(keys, before, 1)
		equalEventPagesToIssueRoute(t, get, keys, before, 1, get("/api/v2/events/pages?"+query.Encode()))
	}
	query := eventPagesTestQuery(keys, nil, 200)
	query.Del("events_limit")
	equalEventPagesToIssueRoute(t, get, keys, nil, 200, get("/api/v2/events/pages?"+query.Encode()))
}

func TestV2EventPagesRefuseOverTheirCaps(t *testing.T) {
	t.Parallel()
	tour := newEventPagesTestServer(t, testServerOptions{})
	key := tour.issueOfEvents(t, 7)
	many := make([]string, 51)
	many[0] = key
	for index := 1; index < len(many); index++ {
		many[index] = fmt.Sprintf("MISSING-%d", index)
	}
	cases := []struct {
		name  string
		query url.Values
		code  string
	}{
		{"51 issues", url.Values{"issue": many}, "INVALID_QUERY"},
		{"duplicate issue", url.Values{"issue": {key, key}}, "INVALID_QUERY"},
		{"no issue", url.Values{}, "INVALID_QUERY"},
		{"empty issue", url.Values{"issue": {key, ""}}, "INVALID_QUERY"},
		{"zero limit", url.Values{"issue": {key}, "events_limit": {"0"}}, "INVALID_QUERY"},
		{"201 limit", url.Values{"issue": {key}, "events_limit": {"201"}}, "INVALID_QUERY"},
		{"noninteger limit", url.Values{"issue": {key}, "events_limit": {"many"}}, "INVALID_QUERY"},
		{"repeated limit", url.Values{"issue": {key}, "events_limit": {"1", "2"}}, "INVALID_QUERY"},
		{"cursor without key", url.Values{"issue": {key}, "issue_before": {"8"}}, "POSITION_INVALID"},
		{"cursor for unrequested issue", url.Values{"issue": {key}, "issue_before": {"MISSING-1:8"}}, "INVALID_QUERY"},
		{"two cursors for one issue", url.Values{"issue": {key}, "issue_before": {key + ":8", key + ":7"}}, "INVALID_QUERY"},
	}
	for _, cursor := range []string{"", "x", "-1", "2147483648", "9223372036854775808", "1:2"} {
		cases = append(cases, struct {
			name  string
			query url.Values
			code  string
		}{"invalid seq " + strconv.Quote(cursor), url.Values{"issue": {key, "MISSING-1"}, "issue_before": {"MISSING-1:" + cursor}}, "POSITION_INVALID"})
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			tour.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+row.query.Encode(), nil, "alice"))
			refusal := decodeBody[errorBody](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != row.code {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), row.code)
			}
		})
	}
	response := httptest.NewRecorder()
	tour.handler.ServeHTTP(response, newDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+eventPagesTestQuery(many[:50], nil, 1).Encode(), nil, "alice"))
	if answer := readEventPagesTestAnswer(t, response); len(answer.Pages) != 50 || len(answer.Pages[0].Events) != 1 {
		t.Fatalf("the 50-issue cap did not answer all pages: %+v", answer)
	}
}

func TestV2EventPagesReportAMissingIssueAlone(t *testing.T) {
	t.Parallel()
	tour := newEventPagesTestServer(t, testServerOptions{})
	keys := []string{tour.issueOfEvents(t, 11), "MISSING-404", tour.issueOfEvents(t, 17)}
	get := eventPagesTestGet(t, tour, "alice")
	answer := readEventPagesTestAnswer(t, get("/api/v2/events/pages?"+eventPagesTestQuery(keys, nil, 5).Encode()))
	if len(answer.Pages) != 3 || answer.Pages[1].IssueKey != keys[1] || answer.Pages[1].Error == nil || len(answer.Pages[1].Events) != 0 {
		t.Fatalf("missing issue has no independent empty error page: %+v", answer)
	}
	missing := get("/api/v2/issues/" + keys[1] + "/events?sort=-seq&limit=5")
	want := decodeBody[errorBody](t, missing)
	if missing.Code != http.StatusNotFound || !reflect.DeepEqual(*answer.Pages[1].Error, want) {
		t.Fatalf("missing issue error %+v, want the issue route's %d %+v", answer.Pages[1].Error, missing.Code, want)
	}
	peers := []string{keys[0], keys[2]}
	peerResponse := get("/api/v2/events/pages?" + eventPagesTestQuery(peers, nil, 5).Encode())
	valid := equalEventPagesToIssueRoute(t, get, peers, nil, 5, peerResponse)
	if !reflect.DeepEqual(answer.Pages[0], valid.Pages[0]) || !reflect.DeepEqual(answer.Pages[2], valid.Pages[1]) {
		t.Fatal("the missing issue changed a valid peer's page")
	}
}

// If this test fails because it is brittle, delete it.
func TestV2EventPagesNeedACredential(t *testing.T) {
	t.Parallel()
	tour := newEventPagesTestServer(t, testServerOptions{})
	key := tour.issueOfEvents(t, 9)
	for _, authorization := range []string{"", "Bearer not-a-token"} {
		var answers []*httptest.ResponseRecorder
		for _, target := range []string{"/api/v2/issues/" + key + "/events?sort=-seq", "/api/v2/events/pages?issue=" + key} {
			request := newDispatchRequest(t, http.MethodGet, target, nil, "")
			if authorization != "" {
				request.Header.Set("Authorization", authorization)
			}
			response := httptest.NewRecorder()
			tour.handler.ServeHTTP(response, request)
			answers = append(answers, response)
		}
		old, got := decodeBody[errorBody](t, answers[0]), decodeBody[errorBody](t, answers[1])
		if answers[0].Code != http.StatusUnauthorized || answers[1].Code != http.StatusUnauthorized || old.Code != got.Code {
			t.Fatalf("credential %q: issue route %d %+v, pages %d %+v; want equal 401 refusals", authorization, answers[0].Code, old, answers[1].Code, got)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestV2EventPagesAdmitAReadOnlyTokenAsTheIssueRoute(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	caller := newBrokerCaller(t)
	const token = "event-pages-read-only-token"
	rig.broker.Says(token, readOnlyToken(caller.jkt))
	actor, _, err := rig.served.brokerTokenActor(caller.presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if err != nil || actor.Credential == nil || !actor.Credential.ReadOnly {
		t.Fatalf("fixture token is not an authenticated read-only credential: %+v (%v)", actor, err)
	}
	tour := &routeTour{handler: rig.handler, database: rig.database, served: rig.served}
	keys := []string{tour.issueOfEvents(t, 29), tour.issueOfEvents(t, 37)}
	get := func(target string) *httptest.ResponseRecorder {
		request := caller.presenting(t, http.MethodGet, target, token, nil)
		request.Header.Set(displayTreesHeader, "1")
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		return response
	}
	before := map[string]string{keys[0]: "17"}
	equalEventPagesToIssueRoute(t, get, keys, before, 7, get("/api/v2/events/pages?"+eventPagesTestQuery(keys, before, 7).Encode()))
}

func TestV2EventPagesAnswerACutAsTheIssueRoute(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRig(t)
	tour := &routeTour{handler: rig.handler, database: rig.database, served: rig.served}
	key := tour.issueOfEvents(t, 13)
	get := eventPagesTestGet(t, tour, "alice")
	paths := []string{"/api/v2/issues/" + key + "/events", "/api/v2/events/pages?issue=" + key}
	for _, value := range []string{databaseClock(t, rig.database).Add(-time.Hour).UTC().Format(time.RFC3339Nano), "yesterday"} {
		for _, path := range paths {
			separator := "?"
			if strings.Contains(path, "?") {
				separator = "&"
			}
			response := get(path + separator + url.Values{"as_of": {value}}.Encode())
			refusal := decodeBody[queryKeyUnknownBody](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != apicode.QueryKeyUnknown.Name() || refusal.Key != "as_of" {
				t.Fatalf("%s as_of=%s: %d %s, want the issue route's 400 QUERY_KEY_UNKNOWN for as_of", path, value, response.Code, response.Body.String())
			}
			if response.Header().Get(contracts.DispatchAsOfHeader) != "" {
				t.Fatal("a refused cut carries Dispatch-As-Of")
			}
		}
	}
	caller := newBrokerCaller(t)
	cut := asof.CutAt(databaseClock(t, rig.database).Add(-time.Hour))
	const token = "event-pages-token-with-a-cut"
	sayCutToken(t, rig, caller, token, cut)
	for index, path := range paths {
		pattern := "GET /api/v2/issues/{key}/events"
		if index == 1 {
			pattern = "GET /api/v2/events/pages"
		}
		for _, extra := range []string{"", "as_of=yesterday"} {
			target := path
			if extra != "" {
				separator := "?"
				if strings.Contains(path, "?") {
					separator = "&"
				}
				target += separator + extra
			}
			response := httptest.NewRecorder()
			rig.handler.ServeHTTP(response, caller.presenting(t, http.MethodGet, target, token, nil))
			if problem := cutTokenRefusalDifference(response, cut, pattern); problem != "" {
				t.Fatalf("%s: %s", target, problem)
			}
			if response.Header().Get(contracts.DispatchAsOfHeader) != "" {
				t.Fatal("a refused cut token carries Dispatch-As-Of")
			}
		}
	}
}

func TestV2EventPagesHidePrivateIssuesWithoutChangingVisiblePeers(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	parent := rig.issue(t, brokerTestProject, "Visible event page", nil)
	child := rig.issue(t, privateTestProject, "Hidden child event", nil)
	requireTaken(t, "link the child", rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": parent}), http.StatusOK)
	seedMember(t, rig.database, rig.deps, "restricted-event-reader@example.com", "restricted", brokerTestProject)
	rig.makePrivate(t)
	readers := []struct {
		name   string
		closed bool
		get    func(string) *httptest.ResponseRecorder
	}{
		{"full member", false, func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		}},
		{"project credential", false, func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}},
		{"restricted member", true, func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "restricted-event-reader@example.com")
		}},
	}
	for _, reader := range readers {
		t.Run(reader.name, func(t *testing.T) {
			visible := reader.get("/api/v2/issues/" + parent + "/events?sort=-seq&limit=1")
			requireTaken(t, "read the visible issue's filtered event total", visible, http.StatusOK)
			counted := decodeBody[page[projectedIssueEventV2]](t, visible)
			if counted.Total != 1 || len(counted.Items) != 1 || counted.Items[0].Type != "issue.created" {
				t.Fatalf("hidden child affected visible event count or limit: %s", visible.Body)
			}
			for _, keys := range [][]string{{parent, child, missingIssue}, {missingIssue, child, parent}} {
				path := "/api/v2/events/pages?" + eventPagesTestQuery(keys, nil, 1).Encode()
				if reader.closed {
					wantAccess(t, path+" as the "+reader.name, reader.get(path), http.StatusForbidden, apicode.RestrictedMember)
					continue
				}
				answer := readEventPagesTestAnswer(t, reader.get(path))
				if len(answer.Pages) != len(keys) {
					t.Fatalf("got %d event pages, want %d", len(answer.Pages), len(keys))
				}
				for index, key := range keys {
					page := answer.Pages[index]
					if page.IssueKey != key {
						t.Fatalf("page %d names %s, want requested %s", index, page.IssueKey, key)
					}
					if key == parent {
						if page.Error != nil || len(page.Events) != 1 || string(page.Events[0]["type"]) != `"issue.created"` {
							t.Fatalf("hidden or missing peer changed the visible page: %+v", page)
						}
						continue
					}
					if len(page.Events) != 0 || page.Error == nil || page.Error.Code != apicode.IssueNotFound.Name() || page.Error.Error != "no issue "+key {
						t.Fatalf("hidden and missing issue must give the same empty missing page: %+v", page)
					}
				}
			}
		})
	}
	path := "/api/v2/events/pages?" + eventPagesTestQuery([]string{parent, child}, nil, 1).Encode()
	inside := readEventPagesTestAnswer(t, rig.asPerson(t, http.MethodGet, path, nil))
	if inside.Pages[0].Error != nil || len(inside.Pages[0].Events) != 1 || string(inside.Pages[0].Events[0]["type"]) != `"child.added"` ||
		inside.Pages[1].Error != nil || len(inside.Pages[1].Events) != 1 {
		t.Fatalf("authorized reader lost the private issue or its child event: %+v", inside)
	}
}

func TestV2EventPagesUseTheCanonicalActorProjection(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	issue := rig.issue(t, brokerTestProject, "Every summary actor class", nil)
	ask := uuid.NewString()
	seedExec(t, rig.database, "an approval actor source", `insert into asks (id, issue_key, author, question)
		values ($1::uuid, $2, '{"kind":"user","id":"alice"}', 'Approve?')`, ask, issue)
	hidden := model.Actor{Kind: "session", ID: "hidden-summary-writer", Project: new(privateTestProject), Owner: new("hidden-owner")}
	source := model.Actor{Kind: "session", ID: "source-summary-writer", Project: new(brokerTestProject)}
	human := model.Actor{Kind: "user", ID: "visible-human", Project: new(privateTestProject)}
	type actorCase struct {
		kind      string
		approval  bool
		actor     model.Actor
		concealed bool
	}
	cases := []actorCase{}
	for _, kind := range []string{
		"workflow.task.changed", "workflow.report.accepted", "handoff.recorded", "step.recorded", "plan.recorded",
		"artifact.created", "artifact.renamed", "artifact.removed", "artifact.approved", "artifact.changes_requested", "document.retired", "artifact.version",
		"ask.follower_added", "ask.follower_removed",
	} {
		cases = append(cases, actorCase{kind: kind, actor: hidden, concealed: true})
	}
	for _, kind := range []string{"ask.opened", "ask.answered", "ask.edited", "ask.resolved", "ask.handed_back", "ask.asked_of", "ask.anchor_refreshed"} {
		cases = append(cases, actorCase{kind: kind, approval: true, actor: hidden, concealed: true}, actorCase{kind: kind, actor: hidden, concealed: true})
	}
	for _, kind := range []string{"issue.updated", "comment.created", "message.created", "result.recorded", "tour.marker"} {
		cases = append(cases, actorCase{kind: kind, actor: hidden, concealed: true}, actorCase{kind: kind, actor: source})
	}
	cases = append(cases,
		actorCase{kind: "workflow.task.changed", actor: source},
		actorCase{kind: "workflow.task.changed", actor: human},
		actorCase{kind: "workflow.task.changed", actor: model.Actor{Kind: "session", ID: "legion-daemon:" + privateTestProject}, concealed: true},
	)
	expected := map[int]model.Actor{}
	stored := map[int]model.Actor{}
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, row := range cases {
		kind := "question"
		if row.approval {
			kind = "approval"
		}
		var payload any = map[string]any{
			"id": ask, "kind": kind, "question": "Visible question", "body": "Visible body", "unused": strings.Repeat("unused payload ", 128),
		}
		if row.kind == "ask.opened" {
			payload = model.NewAskEventPayload(model.Ask{
				ID: ask, IssueKey: &issue, Kind: kind, Question: "Visible question", Author: model.BrowserActor("alice"),
			}, model.ReferenceChanges{}, "")
		}
		event, err := rig.deps.Events.Append(t.Context(), tx, issueOwner(issue).event(row.kind, row.actor, payload))
		if err != nil {
			t.Fatal(err)
		}
		stored[event.Seq] = row.actor
		expected[event.Seq] = row.actor
		if row.concealed {
			expected[event.Seq] = model.Actor{Kind: "system", ID: "dispatch"}
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, reader := range []struct {
		login      string
		authorized bool
	}{{"bob", false}, {"alice", true}} {
		summary := listRead(t, rig.handler, "/api/v2/events/pages?issue="+issue+"&events_limit=100", listReadOptions{login: reader.login})
		answer := readEventPagesTestAnswer(t, summary)
		seen := map[int]bool{}
		for _, event := range answer.Pages[0].Events {
			var seq int
			var actor model.Actor
			if err := json.Unmarshal(event["seq"], &seq); err != nil {
				t.Fatal(err)
			}
			want, held := expected[seq]
			if !held {
				continue
			}
			seen[seq] = true
			if reader.authorized {
				want = stored[seq]
			}
			if err := json.Unmarshal(event["actor"], &actor); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(actor, want) {
				t.Errorf("%s summary actor at seq %d = %+v, want %+v", reader.login, seq, actor, want)
			}
		}
		if len(seen) != len(expected) {
			t.Fatalf("summary included %d of %d actor cases", len(seen), len(expected))
		}
		for _, version := range []string{"v1", "v2"} {
			response := listRead(t, rig.handler, "/api/"+version+"/issues/"+issue+"/events?limit=100", listReadOptions{login: reader.login})
			requireTaken(t, "read canonical full event actors", response, http.StatusOK)
			var events []model.Event
			if version == "v1" {
				events = decodeBody[[]model.Event](t, response)
			} else {
				events = decodeBody[page[model.Event]](t, response).Items
			}
			seen := map[int]bool{}
			for _, event := range events {
				want, held := expected[event.Seq]
				if !held {
					continue
				}
				seen[event.Seq] = true
				if reader.authorized {
					want = stored[event.Seq]
				}
				if !reflect.DeepEqual(event.Actor, want) {
					t.Errorf("%s %s actor at seq %d = %+v, want %+v", reader.login, version, event.Seq, event.Actor, want)
				}
			}
			if len(seen) != len(expected) {
				t.Fatalf("%s included %d of %d actor cases", version, len(seen), len(expected))
			}
		}
	}
	for seq, want := range stored {
		var raw []byte
		if err := rig.database.Pool.QueryRow(t.Context(), `select actor from events where issue_key = $1 and seq = $2`, issue, seq).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var actor model.Actor
		if err := json.Unmarshal(raw, &actor); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(actor, want) {
			t.Fatalf("actor response projection changed stored seq %d: %+v, want %+v", seq, actor, want)
		}
	}
}
