//go:build testhooks

package requests_test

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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type eventPagesTestPage struct {
	IssueKey string                       `json:"issue_key"`
	Events   []map[string]json.RawMessage `json:"events"`
	Error    *apitest.RefusalAnswer       `json:"error"`
}

type eventPagesTestAnswer struct {
	Pages       []eventPagesTestPage `json:"pages"`
	EventsLimit int                  `json:"events_limit"`
}

func newEventPagesTestServer(t *testing.T, options testserver.TestServerOptions) *testserver.RouteTour {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	return &testserver.RouteTour{Handler: handler, Database: database, Served: served}
}

func eventPagesTestGet(t *testing.T, tour *testserver.RouteTour, login string) func(string) *httptest.ResponseRecorder {
	t.Helper()
	return func(target string) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login)
		request.Header.Set(texttrees.Header, "1")
		response := httptest.NewRecorder()
		tour.Handler.ServeHTTP(response, request)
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
	answer := apitest.DecodeBody[eventPagesTestAnswer](t, response)
	outer := apitest.DecodeBody[map[string]json.RawMessage](t, response)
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
		want := apitest.DecodeBody[struct {
			Items []map[string]json.RawMessage `json:"items"`
		}](t, old).Items
		if len(got.Events) != len(want) {
			t.Fatalf("%s before %q: %d events, want the issue route's %d", key, before[key], len(got.Events), len(want))
		}
		previous := core.MaxIntegerColumnForTest + 1
		for at, event := range got.Events {
			for _, field := range []string{"seq", "type", "created_at", "actor"} {
				if !apitest.JsonEqual(t, event[field], string(want[at][field])) {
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
	tour := newEventPagesTestServer(t, testserver.TestServerOptions{})
	keys := []string{tour.IssueOfEvents(t, 437), tour.IssueOfEvents(t, 263)}
	const actors = `[{"kind":"user","id":"alice","proven":true,"unused":"drop"},` +
		`{"kind":"session","id":"session-event-pages","owner":"bob","proven":true,"origin":{"host":"agent.example","cwd":"/work"},"service":"example-service","project":"EXAMPLE"},` +
		`{"kind":"user","id":"bob","act":{"session":"session-event-pages","session_proven":true},"proven":true},` +
		`{"kind":"session","id":"claimed-session","proven":false,"unused":"drop"}]`
	apitest.SeedExec(t, tour.Database, "varied event actors and unused payloads", `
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
		{keys[0]: "0", keys[1]: strconv.Itoa(core.MaxIntegerColumnForTest)},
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
	tour := newEventPagesTestServer(t, testserver.TestServerOptions{})
	key := tour.IssueOfEvents(t, 7)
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
			tour.Handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+row.query.Encode(), nil, "alice"))
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != row.code {
				t.Fatalf("answered %d %s, want 400 %s", response.Code, response.Body.String(), row.code)
			}
		})
	}
	response := httptest.NewRecorder()
	tour.Handler.ServeHTTP(response, apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/events/pages?"+eventPagesTestQuery(many[:50], nil, 1).Encode(), nil, "alice"))
	if answer := readEventPagesTestAnswer(t, response); len(answer.Pages) != 50 || len(answer.Pages[0].Events) != 1 {
		t.Fatalf("the 50-issue cap did not answer all pages: %+v", answer)
	}
}

func TestV2EventPagesReportAMissingIssueAlone(t *testing.T) {
	t.Parallel()
	tour := newEventPagesTestServer(t, testserver.TestServerOptions{})
	keys := []string{tour.IssueOfEvents(t, 11), "MISSING-404", tour.IssueOfEvents(t, 17)}
	get := eventPagesTestGet(t, tour, "alice")
	answer := readEventPagesTestAnswer(t, get("/api/v2/events/pages?"+eventPagesTestQuery(keys, nil, 5).Encode()))
	if len(answer.Pages) != 3 || answer.Pages[1].IssueKey != keys[1] || answer.Pages[1].Error == nil || len(answer.Pages[1].Events) != 0 {
		t.Fatalf("missing issue has no independent empty error page: %+v", answer)
	}
	missing := get("/api/v2/issues/" + keys[1] + "/events?sort=-seq&limit=5")
	want := apitest.DecodeBody[apitest.RefusalAnswer](t, missing)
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
	tour := newEventPagesTestServer(t, testserver.TestServerOptions{})
	key := tour.IssueOfEvents(t, 9)
	for _, authorization := range []string{"", "Bearer not-a-token"} {
		var answers []*httptest.ResponseRecorder
		for _, target := range []string{"/api/v2/issues/" + key + "/events?sort=-seq", "/api/v2/events/pages?issue=" + key} {
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "")
			if authorization != "" {
				request.Header.Set("Authorization", authorization)
			}
			response := httptest.NewRecorder()
			tour.Handler.ServeHTTP(response, request)
			answers = append(answers, response)
		}
		old, got := apitest.DecodeBody[apitest.RefusalAnswer](t, answers[0]), apitest.DecodeBody[apitest.RefusalAnswer](t, answers[1])
		if answers[0].Code != http.StatusUnauthorized || answers[1].Code != http.StatusUnauthorized || old.Code != got.Code {
			t.Fatalf("credential %q: issue route %d %+v, pages %d %+v; want equal 401 refusals", authorization, answers[0].Code, old, answers[1].Code, got)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestV2EventPagesAdmitAReadOnlyTokenAsTheIssueRoute(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "event-pages-read-only-token"
	rig.Broker.Says(token, apitest.ReadOnlyToken(caller.Jkt))
	actor, _, err := api.ServerBrokerTokenActorForTest(rig.Served, caller.Presenting(t, http.MethodGet, "/api/v2/me", token, nil))
	if err != nil || actor.Credential == nil || !actor.Credential.ReadOnly {
		t.Fatalf("fixture token is not an authenticated read-only credential: %+v (%v)", actor, err)
	}
	tour := &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}
	keys := []string{tour.IssueOfEvents(t, 29), tour.IssueOfEvents(t, 37)}
	get := func(target string) *httptest.ResponseRecorder {
		request := caller.Presenting(t, http.MethodGet, target, token, nil)
		request.Header.Set(texttrees.Header, "1")
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, request)
		return response
	}
	before := map[string]string{keys[0]: "17"}
	equalEventPagesToIssueRoute(t, get, keys, before, 7, get("/api/v2/events/pages?"+eventPagesTestQuery(keys, before, 7).Encode()))
}

func TestV2EventPagesRefuseACutThatTheIssueRouteAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	tour := &testserver.RouteTour{Handler: rig.Handler, Database: rig.Database, Served: rig.Served}
	key := tour.IssueOfEvents(t, 13)
	get := eventPagesTestGet(t, tour, "alice")
	cut := apitest.DatabaseCut(t, rig.Database)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	log, pages := "/api/v2/issues/"+key+"/events", "/api/v2/events/pages?issue="+key
	for _, value := range []string{cut.String(), "yesterday"} {
		response := get(testserver.WithAsOfValue(t, pages, value))
		refusal := apitest.DecodeBody[core.QueryKeyUnknownBody](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != apicode.QueryKeyUnknown.Name() || refusal.Key != "as_of" {
			t.Fatalf("%s as_of=%s: %d %s, want 400 QUERY_KEY_UNKNOWN for as_of", pages, value, response.Code, response.Body.String())
		}
		if response.Header().Get(contracts.DispatchAsOfHeader) != "" {
			t.Fatal("a refused cut carries Dispatch-As-Of")
		}
	}
	if response := get(testserver.WithAsOfValue(t, log, "yesterday")); response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), contracts.DispatchInvalidAsOf) {
		t.Fatalf("%s as_of=yesterday: %d %s, want 400 %s", log, response.Code, response.Body.String(), contracts.DispatchInvalidAsOf)
	}
	caller := testserver.NewBrokerCaller(t)
	const token = "event-pages-token-with-a-cut"
	testserver.SayCutToken(t, rig, caller, token, cut)
	present := func(target string) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		rig.Handler.ServeHTTP(response, caller.Presenting(t, http.MethodGet, target, token, nil))
		return response
	}
	for what, response := range map[string]*httptest.ResponseRecorder{
		"as_of": get(testserver.WithAsOf(t, log, cut)), "a token with a cut": present(log), "a token with a cut beside another as_of": present(log + "?as_of=yesterday"),
	} {
		if response.Code != http.StatusOK || response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
			t.Fatalf("%s with %s: %d %s, want 200 as of %s", log, what, response.Code, response.Body.String(), cut)
		}
	}
	for _, target := range []string{pages, pages + "&as_of=yesterday"} {
		response := present(target)
		if problem := testserver.CutTokenRefusalDifference(response, cut, "GET /api/v2/events/pages"); problem != "" {
			t.Fatalf("%s: %s", target, problem)
		}
		if response.Header().Get(contracts.DispatchAsOfHeader) != "" {
			t.Fatal("a refused cut token carries Dispatch-As-Of")
		}
	}
}
