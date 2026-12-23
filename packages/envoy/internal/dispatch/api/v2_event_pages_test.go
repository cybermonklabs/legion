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
	// Unknown actor fields and false proven must be rendered through model.Actor, not echoed.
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
	// Allow only the scalar used to judge follower actors, not full event payloads.
	followerSession := statementOf(`\bcase when e\.type = any\(\$4::text\[\]\) then e\.payload->>'session_id' end as follower_session\b`)
	fullRead := statementOf(`\b(payload|text_trees)\b|\bcount\s*\(`)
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
					if fullRead.MatchString(followerSession.ReplaceAllString(statement.sql, "")) {
						t.Fatalf("projected page reads a payload, tree or count: %s", statement.sql)
					}
					if statementOf(`\bevents\b`).MatchString(statement.sql) {
						eventReads++
					}
				}
				if eventReads != 1 {
					t.Fatalf("batch made %d event statements, want one bounded read", eventReads)
				}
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
