package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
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

// Use the registered Postgres server and the tour's issue/event fixtures without constructing
// the tour's unrelated GitHub, listener and model fakes.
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
	trace := &poolStatements{}
	tour := newEventPagesTestServer(t, testServerOptions{tracer: trace})
	keys := []string{tour.issueOfEvents(t, 437), tour.issueOfEvents(t, 263)}
	if !personViewer(t, tour.database, "alice").SeesEveryProject() {
		t.Fatal("payload projection fixture did not take the full-reader path")
	}
	// Unknown actor fields and false proven must be rendered through model.Actor, not echoed.
	const actors = `[{"kind":"user","id":"alice","proven":true,"unused":"drop"},` +
		`{"kind":"session","id":"session-event-pages","owner":"bob","proven":true,"origin":{"host":"agent.example","cwd":"/work"},"service":"example-service","project":"EXAMPLE"},` +
		`{"kind":"user","id":"bob","act":{"session":"session-event-pages","session_proven":true},"proven":true},` +
		`{"kind":"session","id":"claimed-session","proven":false,"unused":"drop"}]`
	seedExec(t, tour.database, "varied event actors and unused payloads", `
		update events set actor = ($2::jsonb)->(seq % 4),
			payload = jsonb_build_object('unused', repeat('event-page-payload-canary ', 128))
		where issue_key = any($1::text[]) and type = 'tour.marker'
	`, keys, actors)
	get := eventPagesTestGet(t, tour, "alice")
	if response := get("/api/v2/issues/" + keys[0] + "/events?sort=-seq&limit=1"); response.Code != http.StatusOK ||
		!strings.Contains(response.Body.String(), "event-page-payload-canary") {
		t.Fatalf("the full event reader did not return the fixture's payload bytes: %d %s", response.Code, response.Body.String())
	}
	for _, limit := range []int{200, 73} {
		t.Run(strconv.Itoa(limit)+" events per issue", func(t *testing.T) {
			before := map[string]string{}
			active := append([]string(nil), keys...)
			seen := map[string]int{}
			for len(active) > 0 {
				query := eventPagesTestQuery(active, before, limit)
				request := newDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+query.Encode(), nil, "alice")
				request = drivenRequest(request)
				from := trace.count()
				response := httptest.NewRecorder()
				tour.handler.ServeHTTP(response, request)
				eventReads := 0
				for _, statement := range trace.since(from) {
					if !statement.marked {
						continue
					}
					if statementOf(`\bevents\b`).MatchString(statement.sql) {
						eventReads++
					}
				}
				if eventReads != 1 {
					t.Fatalf("batch made %d event statements, want one bounded read", eventReads)
				}
				answer := equalEventPagesToIssueRoute(t, get, active, before, limit, response)
				t.Logf("batch reader=alice path=full event_statements=%d", eventReads)
				if strings.Contains(response.Body.String(), "event-page-payload-canary") {
					t.Fatal("the full reader's projected response returned payload bytes")
				}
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
	// Omitted events_limit reads the full allowed default rather than a collection's 50.
	query := eventPagesTestQuery(keys, nil, 200)
	query.Del("events_limit")
	equalEventPagesToIssueRoute(t, get, keys, nil, 200, get("/api/v2/events/pages?"+query.Encode()))
}

func TestV2EventPagesRefuseOverTheirCaps(t *testing.T) {
	t.Parallel()
	trace := &poolStatements{}
	tour := newEventPagesTestServer(t, testServerOptions{tracer: trace})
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
		words []string
	}{
		{"51 issues", url.Values{"issue": many}, "INVALID_QUERY", []string{"issue", "50"}},
		{"duplicate issue", url.Values{"issue": {key, key}}, "INVALID_QUERY", []string{"issue", key, "distinct"}},
		{"no issue", url.Values{}, "INVALID_QUERY", []string{"issue", "1", "50"}},
		{"empty issue", url.Values{"issue": {key, ""}}, "INVALID_QUERY", []string{"issue", "nonempty"}},
		{"zero limit", url.Values{"issue": {key}, "events_limit": {"0"}}, "INVALID_QUERY", []string{"events_limit", "1", "200"}},
		{"201 limit", url.Values{"issue": {key}, "events_limit": {"201"}}, "INVALID_QUERY", []string{"events_limit", "1", "200"}},
		{"noninteger limit", url.Values{"issue": {key}, "events_limit": {"many"}}, "INVALID_QUERY", []string{"events_limit", "1", "200"}},
		{"repeated limit", url.Values{"issue": {key}, "events_limit": {"1", "2"}}, "INVALID_QUERY", []string{"events_limit", "one value"}},
		{"cursor without key", url.Values{"issue": {key}, "issue_before": {"8"}}, "POSITION_INVALID", []string{"issue_before", "seq"}},
		{"cursor for unrequested issue", url.Values{"issue": {key}, "issue_before": {"MISSING-1:8"}}, "INVALID_QUERY", []string{"issue_before", "request"}},
		{"two cursors for one issue", url.Values{"issue": {key}, "issue_before": {key + ":8", key + ":7"}}, "INVALID_QUERY", []string{"issue_before", "once"}},
	}
	for _, cursor := range []string{"", "x", "-1", "2147483648", "9223372036854775808", "1:2"} {
		cases = append(cases, struct {
			name  string
			query url.Values
			code  string
			words []string
		}{"invalid seq " + strconv.Quote(cursor), url.Values{"issue": {key, "MISSING-1"}, "issue_before": {"MISSING-1:" + cursor}}, "POSITION_INVALID", []string{"before", "seq"}})
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			request := drivenRequest(newDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+row.query.Encode(), nil, "alice"))
			from := trace.count()
			response := httptest.NewRecorder()
			tour.handler.ServeHTTP(response, request)
			for _, statement := range trace.since(from) {
				if statement.marked && statementOf(`\bevents\b`).MatchString(statement.sql) {
					t.Fatalf("invalid batch read events before refusing: %s", statement.sql)
				}
			}
			refusal := decodeBody[errorBody](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != row.code {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), row.code)
			}
			for _, word := range row.words {
				if !strings.Contains(refusal.Error, word) {
					t.Errorf("refusal %q does not name %q", refusal.Error, word)
				}
			}
		})
	}
	// Calibrate this test's request-scoped tracer and prove the cap itself is admitted.
	request := drivenRequest(newDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+eventPagesTestQuery(many[:50], nil, 1).Encode(), nil, "alice"))
	from := trace.count()
	response := httptest.NewRecorder()
	tour.handler.ServeHTTP(response, request)
	if answer := readEventPagesTestAnswer(t, response); len(answer.Pages) != 50 || len(answer.Pages[0].Events) != 1 {
		t.Fatalf("the 50-issue cap did not answer all pages: %+v", answer)
	}
	sawEvents := false
	for _, statement := range trace.since(from) {
		sawEvents = sawEvents || statement.marked && statementOf(`\bevents\b`).MatchString(statement.sql)
	}
	if !sawEvents {
		t.Fatal("the valid control recorded no event read, so the invalid cases prove nothing")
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

func TestV2EventPagesReadForTheRequestingReader(t *testing.T) {
	t.Parallel()
	tour := newEventPagesTestServer(t, testServerOptions{})
	keys := []string{tour.issueOfEvents(t, 41), tour.issueOfEvents(t, 23)}
	readers := map[string]bool{}
	for _, login := range []string{"alice", "bob"} {
		request := newDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?issue="+keys[0], nil, login)
		actor, human, err := tour.served.optionalActor(request)
		if err != nil || !human || !actor.Proven || actor.Kind != "user" || actor.ID != login {
			t.Fatalf("%s is not a distinct authenticated reader: %+v, human %v (%v)", login, actor, human, err)
		}
		readers[actor.ID] = true
		get := eventPagesTestGet(t, tour, login)
		before := map[string]string{keys[1]: "13"}
		equalEventPagesToIssueRoute(t, get, keys, before, 11, get("/api/v2/events/pages?"+eventPagesTestQuery(keys, before, 11).Encode()))
	}
	if len(readers) != 2 {
		t.Fatal("the fixture did not authenticate two distinct readers")
	}
	// The issue route's reader currently changes only payload hydration, not these four fields.
	// Equality is asserted separately per reader; this test invents no payload visibility rule.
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
			// Native decoded v2 no-history routes reject as_of as an undeclared key; neither
			// route may answer the present instead of the requested cut.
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

func eventRefillItems(t *testing.T, response *httptest.ResponseRecorder) []map[string]json.RawMessage {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("read owner events: %d %s, want 200", response.Code, response.Body.String())
	}
	if strings.HasPrefix(response.Body.String(), "[") {
		return decodeBody[[]map[string]json.RawMessage](t, response)
	}
	return decodeBody[struct {
		Items []map[string]json.RawMessage `json:"items"`
	}](t, response).Items
}

func eventRefillSeqs(t *testing.T, events []map[string]json.RawMessage) []int {
	t.Helper()
	seqs := make([]int, len(events))
	for index, event := range events {
		if err := json.Unmarshal(event["seq"], &seqs[index]); err != nil {
			t.Fatal(err)
		}
	}
	return seqs
}

func eventRefillGet(t *testing.T, w hiddenParentWorld, trace *poolStatements, login string) func(string) *httptest.ResponseRecorder {
	t.Helper()
	read := eventRefillRead(t, w, trace, login)
	return func(target string) *httptest.ResponseRecorder {
		t.Helper()
		response, _ := read(target)
		return response
	}
}

// eventRefillRead answers GET target as login with the number of the request's statements that
// read the events table.
func eventRefillRead(t *testing.T, w hiddenParentWorld, trace *poolStatements, login string) func(string) (*httptest.ResponseRecorder, int) {
	t.Helper()
	viewer := personViewer(t, w.database, login)
	path := "restricted"
	if viewer.SeesEveryProject() {
		path = "full"
	}
	return func(target string) (*httptest.ResponseRecorder, int) {
		t.Helper()
		request := drivenRequest(newDispatchRequest(t, http.MethodGet, target, nil, login))
		from := trace.count()
		response := httptest.NewRecorder()
		w.handler.ServeHTTP(response, request)
		statements, eventReads := 0, 0
		for _, statement := range trace.since(from) {
			if !statement.marked {
				continue
			}
			statements++
			if statementOf(`\bevents\b`).MatchString(statement.sql) {
				eventReads++
			}
		}
		route := "per-issue"
		switch {
		case strings.HasPrefix(target, "/api/v2/events/pages?"):
			route = "batch"
			if path == "full" && eventReads != 1 {
				t.Fatalf("full-reader batch made %d event statements, want one", eventReads)
			}
		case strings.HasPrefix(target, "/api/v1/events/log?"), strings.HasPrefix(target, "/api/v2/events?"):
			route = "log"
		case strings.Contains(target, "/artifacts/"):
			route = "document"
		}
		t.Logf("%s reader=%s path=%s statements=%d event_statements=%d target=%s", route, login, path, statements, eventReads, target)
		return response, eventReads
	}
}

func newEventRefillWorld(t *testing.T) (hiddenParentWorld, *poolStatements, int, int) {
	t.Helper()
	trace := &poolStatements{}
	firstAdded, lastAdded := 0, 0
	w := newHiddenParentWorldOn(t, false, testServerOptions{tracer: trace}, func(w hiddenParentWorld) {
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": nil}, http.StatusOK)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"title": "Visible before the hidden run"}, http.StatusOK)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": "PUBA-1"}, http.StatusOK)
		firstAdded = w.childAddedSeq(t, "PUBA-1", "PRIV-2")
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": nil}, http.StatusOK)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PRIV-2", map[string]any{"parent": "PUBA-1"}, http.StatusOK)
		lastAdded = w.childAddedSeq(t, "PUBA-1", "PRIV-2")
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"title": "First visible after the hidden run"}, http.StatusOK)
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"title": "Second visible after the hidden run"}, http.StatusOK)
	})
	awaitBackgroundWrites(t, w.served)
	return w, trace, firstAdded, lastAdded
}

func eventRefillHidden(t *testing.T, events []map[string]json.RawMessage) map[int]bool {
	t.Helper()
	hidden := map[int]bool{}
	for index, event := range events {
		var kind string
		var payload struct {
			ChildKey string `json:"child_key"`
		}
		if err := json.Unmarshal(event["type"], &kind); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(event["payload"], &payload); err != nil {
			t.Fatal(err)
		}
		if (kind == "child.added" || kind == "child.removed") && payload.ChildKey == "PRIV-2" {
			hidden[eventRefillSeqs(t, events[index:index+1])[0]] = true
		}
	}
	if len(hidden) != 4 {
		t.Fatalf("fixture has %d hidden child events, want four genuine moves", len(hidden))
	}
	return hidden
}

func TestEventPagesRefillFilteredSourceBatches(t *testing.T) {
	t.Parallel()
	w, trace, firstAdded, lastAdded := newEventRefillWorld(t)
	full := eventRefillGet(t, w, trace, "alice")
	all := eventRefillItems(t, full("/api/v2/issues/PUBA-1/events?sort=seq&limit=200"))
	hidden := eventRefillHidden(t, all)
	seqs := eventRefillSeqs(t, all)
	type row struct {
		name       string
		descending bool
		cursor     int
		hiddenHead int
	}
	rows := []row{
		{"partly filtered backward", true, lastAdded + 2, 1},
		{"wholly filtered backward", true, lastAdded + 1, 2},
		{"partly filtered forward", false, firstAdded - 2, 1},
		{"wholly filtered forward", false, firstAdded - 1, 2},
	}
	target := func(route string, row row) string {
		cursor := strconv.Itoa(row.cursor)
		if route == "batch" {
			return "/api/v2/events/pages?" + eventPagesTestQuery([]string{"PUBA-1", "PUBA-3"}, map[string]string{"PUBA-1": cursor, "PUBA-3": "2"}, 2).Encode()
		}
		query := url.Values{"limit": {"2"}}
		if row.descending {
			query.Set("before", cursor)
			if route == "v1" {
				query.Set("order", "desc")
			} else {
				query.Set("sort", "-seq")
			}
		} else {
			query.Set("after", cursor)
		}
		return "/api/" + route + "/issues/PUBA-1/events?" + query.Encode()
	}
	read := func(get func(string) *httptest.ResponseRecorder, route string, row row) []int {
		response := get(target(route, row))
		if route == "batch" {
			return eventRefillSeqs(t, readEventPagesTestAnswer(t, response).Pages[0].Events)
		}
		return eventRefillSeqs(t, eventRefillItems(t, response))
	}
	expected := make(map[string][]int, len(rows))
	sourceHeads := make(map[string][]int, len(rows))
	for _, row := range rows {
		var source []int
		for _, seq := range seqs {
			if row.descending && seq < row.cursor || !row.descending && seq > row.cursor {
				source = append(source, seq)
			}
		}
		if row.descending {
			for left, right := 0, len(source)-1; left < right; left, right = left+1, right-1 {
				source[left], source[right] = source[right], source[left]
			}
		}
		if len(source) < 2 {
			t.Fatalf("%s fixture has fewer than two source events", row.name)
		}
		hiddenHead := 0
		for _, seq := range source[:2] {
			if hidden[seq] {
				hiddenHead++
			}
		}
		if hiddenHead != row.hiddenHead {
			t.Fatalf("%s first source batch %v hides %d events, want %d", row.name, source[:2], hiddenHead, row.hiddenHead)
		}
		for _, seq := range source {
			if !hidden[seq] {
				expected[row.name] = append(expected[row.name], seq)
			}
		}
		if len(expected[row.name]) < 2 {
			t.Fatalf("%s fixture has fewer than two visible events", row.name)
		}
		expected[row.name] = expected[row.name][:2]
		sourceHeads[row.name] = source[:2]
		for _, route := range []string{"batch", "v1", "v2"} {
			if route == "batch" && !row.descending {
				continue
			}
			if got := read(full, route, row); !reflect.DeepEqual(got, source[:2]) {
				t.Fatalf("full reader %s %s: %v, want source head %v", route, row.name, got, source[:2])
			}
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	restricted := eventRefillGet(t, w, trace, "bob")
	for _, row := range rows {
		for _, route := range []string{"batch", "v1", "v2"} {
			if route == "batch" && !row.descending {
				continue
			}
			t.Run(route+"/"+row.name, func(t *testing.T) {
				if got := read(restricted, route, row); !reflect.DeepEqual(got, expected[row.name]) {
					t.Fatalf("visible page after %s: got %v, want %v", row.name, got, expected[row.name])
				}
			})
		}
	}
	owner := eventRefillGet(t, w, trace, "alice")
	for _, route := range []string{"batch", "v1", "v2"} {
		if got := read(owner, route, rows[1]); !reflect.DeepEqual(got, sourceHeads[rows[1].name]) {
			t.Fatalf("restricted owner %s got %v, want its full-reader source head %v", route, got, sourceHeads[rows[1].name])
		}
	}
}

func TestEventPagesWalkEveryVisibleEventOnce(t *testing.T) {
	t.Parallel()
	w, trace, _, _ := newEventRefillWorld(t)
	document := createProjectDocument(t, w.handler, "PUBA", "Paging notes", "# Paging notes\n")
	awaitSettled(t, w.database, document.ID)
	for index := range 5 {
		w.ok(t, "alice", http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
			map[string]any{"body": fmt.Sprintf("Visible document entry %d", index)}, http.StatusCreated)
	}
	awaitBackgroundWrites(t, w.served)
	full := eventRefillGet(t, w, trace, "alice")
	all := eventRefillItems(t, full("/api/v2/issues/PUBA-1/events?sort=seq&limit=200"))
	hidden := eventRefillHidden(t, all)
	issueSeqs := eventRefillSeqs(t, all)
	var visible []int
	for _, seq := range issueSeqs {
		if !hidden[seq] {
			visible = append(visible, seq)
		}
	}
	documentSeqs := eventRefillSeqs(t, eventRefillItems(t, full("/api/v2/artifacts/"+document.ID+"/events?sort=seq&limit=200")))
	if len(documentSeqs) < 5 {
		t.Fatalf("document fixture has %d events, want at least five", len(documentSeqs))
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	get := eventRefillGet(t, w, trace, "bob")
	for _, route := range []string{"batch", "v1", "v2", "document-v1", "document-v2"} {
		for _, descending := range []bool{false, true} {
			if route == "batch" && !descending {
				continue
			}
			t.Run(fmt.Sprintf("%s/descending=%t", route, descending), func(t *testing.T) {
				want := append([]int(nil), visible...)
				base := "/api/" + route + "/issues/PUBA-1/events"
				if strings.HasPrefix(route, "document-") {
					want = append([]int(nil), documentSeqs...)
					base = "/api/" + strings.TrimPrefix(route, "document-") + "/artifacts/" + document.ID + "/events"
				}
				if descending {
					for left, right := 0, len(want)-1; left < right; left, right = left+1, right-1 {
						want[left], want[right] = want[right], want[left]
					}
				}
				var walked []int
				cursor := ""
				var peer eventPagesTestPage
				for pages := 0; ; pages++ {
					if pages > len(want)+1 {
						t.Fatal("cursor walk did not reach a short page")
					}
					query := url.Values{"limit": {"2"}}
					if descending {
						if strings.Contains(route, "v1") {
							query.Set("order", "desc")
						} else {
							query.Set("sort", "-seq")
						}
					}
					if cursor != "" {
						if descending {
							query.Set("before", cursor)
						} else {
							query.Set("after", cursor)
						}
					}
					var events []map[string]json.RawMessage
					if route == "batch" {
						before := map[string]string{"PUBA-3": "2"}
						if cursor != "" {
							before["PUBA-1"] = cursor
						}
						answer := equalEventPagesToIssueRoute(t, get, []string{"PUBA-1", "PUBA-3"}, before, 2,
							get("/api/v2/events/pages?"+eventPagesTestQuery([]string{"PUBA-1", "PUBA-3"}, before, 2).Encode()))
						events = answer.Pages[0].Events
						if pages == 0 {
							peer = answer.Pages[1]
						} else if !reflect.DeepEqual(peer, answer.Pages[1]) {
							t.Fatal("advancing one issue's cursor changed its peer's page")
						}
					} else {
						response := get(base + "?" + query.Encode())
						if strings.Contains(response.Body.String(), "PRIV-") {
							t.Fatalf("restricted event page names a hidden issue: %s", response.Body.String())
						}
						events = eventRefillItems(t, response)
					}
					seqs := eventRefillSeqs(t, events)
					walked = append(walked, seqs...)
					if len(events) < 2 {
						break
					}
					cursor = strconv.Itoa(seqs[len(seqs)-1])
				}
				if !reflect.DeepEqual(walked, want) {
					t.Fatalf("cursor walk got %v, want every visible event exactly once %v", walked, want)
				}
			})
		}
	}
}

// A restricted reader's filters (v1's exclude_types, v2's window and ids) keep their meaning, its
// v2 offset skips events it would be answered, and its total is null; a reader who sees every
// project keeps the source offset and the exact total.
func TestRestrictedEventPagesKeepFiltersAndVisibleOffset(t *testing.T) {
	t.Parallel()
	w, trace, firstAdded, lastAdded := newEventRefillWorld(t)
	full := eventRefillGet(t, w, trace, "alice")
	all := eventRefillItems(t, full("/api/v2/issues/PUBA-1/events?sort=seq&limit=200"))
	hidden := eventRefillHidden(t, all)
	var ids []string
	for index, seq := range eventRefillSeqs(t, all) {
		if seq >= firstAdded-1 && seq != lastAdded+1 {
			ids = append(ids, string(all[index]["id"]))
		}
	}
	type filterRow struct {
		target string
		want   []int
	}
	var rows []filterRow
	for _, version := range []string{"v1", "v2"} {
		for _, descending := range []bool{false, true} {
			query := url.Values{"limit": {"2"}}
			if version == "v1" {
				query.Set("exclude_types", "child.removed")
				if descending {
					query.Set("before", strconv.Itoa(lastAdded+3))
					query.Set("order", "desc")
				} else {
					query.Set("after", strconv.Itoa(firstAdded-2))
				}
			} else {
				query.Set("after", strconv.Itoa(firstAdded-2))
				query.Set("before", strconv.Itoa(lastAdded+2))
				query.Set("ids", strings.Join(ids, ","))
				query.Set("offset", "1")
				if descending {
					query.Set("sort", "-seq")
				}
			}
			var source []int
			for index, seq := range eventRefillSeqs(t, all) {
				if version == "v2" && (seq <= firstAdded-2 || seq >= lastAdded+2 || seq == lastAdded+1) ||
					version == "v1" && (descending && seq >= lastAdded+3 || !descending && seq <= firstAdded-2) {
					continue
				}
				if version == "v1" && string(all[index]["type"]) == `"child.removed"` {
					continue
				}
				source = append(source, seq)
			}
			if descending {
				for left, right := 0, len(source)-1; left < right; left, right = left+1, right-1 {
					source[left], source[right] = source[right], source[left]
				}
			}
			visible := []int{}
			for _, seq := range source {
				if !hidden[seq] {
					visible = append(visible, seq)
				}
			}
			fullSource := source
			if version == "v2" {
				if len(source) == 0 || len(visible) == 0 {
					t.Fatalf("%s fixture has no source or no visible event to offset past", version)
				}
				fullSource, visible = source[1:], visible[1:]
			}
			target := "/api/" + version + "/issues/PUBA-1/events?" + query.Encode()
			response := full(target)
			if got := eventRefillSeqs(t, eventRefillItems(t, response)); !reflect.DeepEqual(got, fullSource[:min(2, len(fullSource))]) {
				t.Fatalf("full reader %s got %v, want filtered source head %v", target, got, fullSource)
			}
			if version == "v2" {
				answer := decodeBody[logAnswer](t, response)
				if string(answer.Total) != strconv.Itoa(len(source)) || answer.Offset != 1 || answer.Limit != 2 {
					t.Fatalf("full reader's filtered page lost its exact total %d or its bounds: %s", len(source), response.Body.String())
				}
			}
			rows = append(rows, filterRow{target: target, want: visible[:min(2, len(visible))]})
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	get := eventRefillGet(t, w, trace, "bob")
	for _, row := range rows {
		response := get(row.target)
		if got := eventRefillSeqs(t, eventRefillItems(t, response)); !reflect.DeepEqual(got, row.want) {
			t.Fatalf("filtered restricted page %s got %v, want %v", row.target, got, row.want)
		}
		if strings.HasPrefix(row.target, "/api/v2/") {
			answer := decodeBody[logAnswer](t, response)
			if string(answer.Total) != "null" || answer.Offset != 1 || answer.Limit != 2 {
				t.Fatalf("restricted filtered page answers a total or changed its bounds: %s", response.Body.String())
			}
		}
	}
}

// An issue's and a document's v2 log, walked by offset, answer a restricted reader each event it
// is answered exactly once, in the order its cursor walk does, with a null total on every page; a
// reader who sees every project is answered the exact total. A restricted page reads its skip at
// most maxEventPage rows at a time: past those reads and its first, each read a page still needs
// is owed to at least one hidden event, and one more read can find the end of the log.
func TestOwnerEventLogsWalkEveryVisibleEventOnceByOffset(t *testing.T) {
	t.Parallel()
	w, trace, _, _ := newEventRefillWorld(t)
	document := createProjectDocument(t, w.handler, "PUBA", "Offset notes", "# Offset notes\n")
	awaitSettled(t, w.database, document.ID)
	for index := range 5 {
		w.ok(t, "alice", http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
			map[string]any{"body": fmt.Sprintf("Offset document entry %d", index)}, http.StatusCreated)
	}
	awaitBackgroundWrites(t, w.served)
	logs := []struct{ name, base string }{
		{"issue", "/api/v2/issues/PUBA-1/events"},
		{"document", "/api/v2/artifacts/" + document.ID + "/events"},
	}
	full := eventRefillGet(t, w, trace, "alice")
	visible, hiddenEvents := map[string][]int{}, map[string]int{}
	for _, log := range logs {
		response := full(log.base + "?sort=seq&limit=200")
		items := eventRefillItems(t, response)
		if total := string(decodeBody[logAnswer](t, response).Total); total != strconv.Itoa(len(items)) {
			t.Fatalf("full reader's %s log of %d events answers total %s", log.name, len(items), total)
		}
		hidden := map[int]bool{}
		if log.name == "issue" {
			hidden = eventRefillHidden(t, items)
		}
		for _, seq := range eventRefillSeqs(t, items) {
			if !hidden[seq] {
				visible[log.name] = append(visible[log.name], seq)
			}
		}
		hiddenEvents[log.name] = len(items) - len(visible[log.name])
		if len(visible[log.name]) < 5 {
			t.Fatalf("%s fixture has %d visible events, want at least five", log.name, len(visible[log.name]))
		}
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	read := eventRefillRead(t, w, trace, "bob")
	for _, log := range logs {
		for _, descending := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/descending=%t", log.name, descending), func(t *testing.T) {
				want := slices.Clone(visible[log.name])
				if descending {
					slices.Reverse(want)
				}
				walk := func(next func(query url.Values, offset int, cursor string)) []int {
					var walked []int
					offset, cursor := 0, ""
					for pages := 0; ; pages++ {
						if pages > len(want)+1 {
							t.Fatal("walk did not reach a short page")
						}
						query := url.Values{"limit": {"2"}}
						if descending {
							query.Set("sort", "-seq")
						}
						next(query, offset, cursor)
						response, reads := read(log.base + "?" + query.Encode())
						if query.Has("offset") {
							bound := (offset+maxEventPage-1)/maxEventPage + 1 + hiddenEvents[log.name]
							if hiddenEvents[log.name] > 0 {
								bound++
							}
							if reads > bound {
								t.Fatalf("restricted page %s made %d event reads, want at most %d for an offset of %d in a log of %d hidden events",
									query.Encode(), reads, bound, offset, hiddenEvents[log.name])
							}
						}
						if total := string(decodeBody[logAnswer](t, response).Total); total != "null" {
							t.Fatalf("restricted page %s answers total %s, want null", query.Encode(), total)
						}
						seqs := eventRefillSeqs(t, eventRefillItems(t, response))
						walked = append(walked, seqs...)
						if len(seqs) < 2 {
							return walked
						}
						offset += len(seqs)
						cursor = strconv.Itoa(seqs[len(seqs)-1])
					}
				}
				byOffset := walk(func(query url.Values, offset int, _ string) {
					query.Set("offset", strconv.Itoa(offset))
				})
				if !reflect.DeepEqual(byOffset, want) {
					t.Fatalf("offset walk got %v, want every visible event exactly once %v", byOffset, want)
				}
				byCursor := walk(func(query url.Values, _ int, cursor string) {
					if cursor == "" {
						return
					}
					if descending {
						query.Set("before", cursor)
					} else {
						query.Set("after", cursor)
					}
				})
				if !reflect.DeepEqual(byCursor, byOffset) {
					t.Fatalf("cursor walk got %v, offset walk %v", byCursor, byOffset)
				}
			})
		}
	}
}

func eventRefillIDs(t *testing.T, events []map[string]json.RawMessage) []int64 {
	t.Helper()
	ids := make([]int64, len(events))
	for index, event := range events {
		if err := json.Unmarshal(event["id"], &ids[index]); err != nil {
			t.Fatal(err)
		}
	}
	return ids
}

// A restricted reader's walk of the global event log, v1 and v2, reaches each event it is
// answered exactly once up to the horizon, the full reader's walk less the events left out; and
// a page whose first read holds only events the masks leave out still holds the visible events
// past them.
func TestEventLogsWalkEveryVisibleEventOnce(t *testing.T) {
	t.Parallel()
	w, trace, firstAdded, lastAdded := newEventRefillWorld(t)
	full := eventRefillGet(t, w, trace, "alice")
	issue := eventRefillItems(t, full("/api/v2/issues/PUBA-1/events?sort=seq&limit=200"))
	hidden := eventRefillHidden(t, issue)
	issueIDs := eventRefillIDs(t, issue)
	var firstHidden, lastHidden int64
	left := map[int64]bool{}
	for index, seq := range eventRefillSeqs(t, issue) {
		if hidden[seq] {
			left[issueIDs[index]] = true
		}
		switch seq {
		case firstAdded:
			firstHidden = issueIDs[index]
		case lastAdded:
			lastHidden = issueIDs[index]
		}
	}
	if !left[firstHidden] || !left[lastHidden] {
		t.Fatalf("fixture's child.added events %d and %d are not among the hidden events %v", firstHidden, lastHidden, left)
	}
	makeRLSPrivate(t, w.database, w.served.deps.Events, "PRIV")
	// The world's run ends with two visible events; two more give a walk by two pages past its first.
	for _, title := range []string{"Third visible after the hidden run", "Fourth visible after the hidden run"} {
		w.ok(t, "alice", http.MethodPatch, "/api/v1/issues/PUBA-1", map[string]any{"title": title}, http.StatusOK)
	}
	awaitBackgroundWrites(t, w.served)
	whole := eventRefillIDs(t, eventRefillItems(t, full("/api/v1/events/log?after=0&limit=1000")))
	if len(whole) >= 1000 {
		t.Fatalf("full reader's log holds %d events, want fewer than one read of 1000", len(whole))
	}
	start := firstHidden - 1
	everything := slices.DeleteFunc(slices.Clone(whole), func(id int64) bool { return id <= start })
	if len(everything) == 0 || everything[0] != firstHidden {
		t.Fatalf("full reader's log after %d starts at %v, want the hidden child event %d", start, everything[:min(1, len(everything))], firstHidden)
	}
	get := eventRefillGet(t, w, trace, "bob")
	// One read of 1000 rows covers the log past start, so this page is every event bob is answered.
	answered := eventRefillIDs(t, eventRefillItems(t, get(fmt.Sprintf("/api/v1/events/log?after=%d&limit=1000", start))))
	position := 0
	for _, id := range answered {
		if left[id] {
			t.Fatalf("restricted log answers the hidden child event %d", id)
		}
		for position < len(everything) && everything[position] != id {
			position++
		}
		if position == len(everything) {
			t.Fatalf("restricted log %v is not the full reader's %v less some events", answered, everything)
		}
	}
	if len(answered) < 4 {
		t.Fatalf("restricted log after %d answers %v, want at least four events", start, answered)
	}
	reversed := slices.Clone(answered)
	slices.Reverse(reversed)
	walks := []struct {
		name string
		want []int64
		next func(cursor int64, offset int) string
	}{
		{"v1 by after", answered, func(cursor int64, _ int) string {
			return fmt.Sprintf("/api/v1/events/log?after=%d&limit=2", cursor)
		}},
		{"v2 by after", answered, func(cursor int64, _ int) string {
			return fmt.Sprintf("/api/v2/events?after=%d&limit=2", cursor)
		}},
		{"v2 by offset", answered, func(_ int64, offset int) string {
			return fmt.Sprintf("/api/v2/events?after=%d&limit=2&offset=%d", start, offset)
		}},
		{"v2 by before", reversed, func(cursor int64, _ int) string {
			if cursor == start {
				cursor = everything[len(everything)-1] + 1
			}
			return fmt.Sprintf("/api/v2/events?after=%d&before=%d&sort=-id&limit=2", start, cursor)
		}},
	}
	for _, walk := range walks {
		t.Run(walk.name, func(t *testing.T) {
			var walked []int64
			cursor, offset := start, 0
			for pages := 0; ; pages++ {
				if pages > len(walk.want)+1 {
					t.Fatal("walk did not reach a short page")
				}
				response := get(walk.next(cursor, offset))
				if strings.HasPrefix(walk.name, "v2") {
					if total := string(decodeBody[logAnswer](t, response).Total); total != "null" {
						t.Fatalf("v2 log page answers total %s, want null", total)
					}
				}
				ids := eventRefillIDs(t, eventRefillItems(t, response))
				walked = append(walked, ids...)
				if len(ids) < 2 {
					break
				}
				cursor, offset = ids[len(ids)-1], offset+len(ids)
			}
			if !reflect.DeepEqual(walked, walk.want) {
				t.Fatalf("walk got %v, want every answered event exactly once %v", walked, walk.want)
			}
		})
	}
	// Each page's first read is one hidden child event; the page must still reach past it. One read
	// of 1000 rows covers the log below the hidden run, so below is the event bob is answered next.
	beneath := eventRefillIDs(t, eventRefillItems(t, get(fmt.Sprintf("/api/v2/events?before=%d&sort=-id&limit=1000", lastHidden))))
	if len(beneath) == 0 {
		t.Fatalf("restricted log answers no event below the hidden %d", lastHidden)
	}
	below := beneath[0]
	for _, page := range []struct {
		name, target string
		want         int64
	}{
		{"v1 hidden first read", fmt.Sprintf("/api/v1/events/log?after=%d&limit=1", start), answered[0]},
		{"v2 hidden first read", fmt.Sprintf("/api/v2/events?after=%d&limit=1", start), answered[0]},
		{"v2 hidden first read descending", fmt.Sprintf("/api/v2/events?before=%d&sort=-id&limit=1", lastHidden+1), below},
	} {
		t.Run(page.name, func(t *testing.T) {
			if got := eventRefillIDs(t, eventRefillItems(t, get(page.target))); !reflect.DeepEqual(got, []int64{page.want}) {
				t.Fatalf("page %s whose first read is a hidden event got %v, want [%d]", page.target, got, page.want)
			}
		})
	}
}
