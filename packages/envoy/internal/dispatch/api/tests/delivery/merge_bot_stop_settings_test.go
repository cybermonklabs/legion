//go:build testhooks

package delivery_test

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	stopRepo      = "acme/widgets"
	stopOtherRepo = "acme/gadgets"
	settingsPath  = "/api/v2/settings"
	stopsPath     = "/api/internal/merge-bot/stops"
)

type stopSetting struct {
	Stopped   bool         `json:"stopped"`
	Reason    *string      `json:"reason"`
	UpdatedBy *model.Actor `json:"updated_by"`
	UpdatedAt *string      `json:"updated_at"`
}

type stopSettings struct {
	MergeBot map[string]stopSetting `json:"merge_bot"`
}

type stopRecords struct {
	Items []struct {
		Repo          string       `json:"repo"`
		StoppedBy     model.Actor  `json:"stopped_by"`
		Reason        string       `json:"reason"`
		ClearedBy     *model.Actor `json:"cleared_by"`
		ClearedReason *string      `json:"cleared_reason"`
	} `json:"items"`
	Total int     `json:"total"`
	Next  *string `json:"next"`
}

func newStopServer(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
	})
	apitest.SeedPeople(t, database, "alice")
	apitest.SeedExec(t, database, "a restricted member", `insert into people (email, member_kind) values ($1, 'restricted')
		on conflict (email) do update set member_kind = excluded.member_kind`, apitest.SightRestricted)
	return handler, database
}

func stopBody(repo string, stopped bool, reason string) map[string]any {
	return map[string]any{"merge_bot": map[string]any{repo: map[string]any{"stopped": stopped, "reason": reason}}}
}

func readStopRecords(t *testing.T, handler http.Handler, query string) stopRecords {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, stopsPath+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s%s = %d %s", stopsPath, query, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[stopRecords](t, response)
}

func requireStopSettings(t *testing.T, response *httptest.ResponseRecorder, what string) map[string]stopSetting {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s = %d %s, want 200", what, response.Code, response.Body.String())
	}
	settings := apitest.DecodeBody[stopSettings](t, response).MergeBot
	if len(settings) != 2 {
		t.Fatalf("%s answers merge_bot %v, want one entry for each of %s and %s", what, settings, stopRepo, stopOtherRepo)
	}
	return settings
}

// TestAPersonStopsAndResumesTheMergeBotThroughTheSettings stops the landings of one repository with
// PATCH /api/v2/settings, named in another case, reads the stop as the merge bot reads it before
// each merge call, repeats the stop, and resumes with the owner proxy's token. The settings read,
// and the record of the stops, say who changed what, when and why, and the repeat records nothing.
//
// Fails where the write does not reach the stop that the merge bot reads.
func TestAPersonStopsAndResumesTheMergeBotThroughTheSettings(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	bot := mergebotstore.New(database.Pool)

	if response := apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath, nil, "alice"); response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != "{}" {
		t.Fatalf("GET %s with no part = %d %s, want 200 {}", settingsPath, response.Code, response.Body.String())
	}
	before := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath+"?include=merge_bot", nil, "alice"), "the read before any stop")
	if got := before[stopRepo]; got.Stopped || got.Reason != nil || got.UpdatedBy != nil || got.UpdatedAt != nil {
		t.Fatalf("before any stop %s reads %+v, want stopped false and null reason, updated_by and updated_at", stopRepo, got)
	}

	stopped := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody("Acme/Widgets", true, "main is red"), "alice"), "the stop")
	got := stopped[stopRepo]
	if !got.Stopped || got.Reason == nil || *got.Reason != "main is red" || got.UpdatedBy == nil || got.UpdatedBy.Kind != "user" || got.UpdatedAt == nil {
		t.Fatalf("after the stop %s reads %+v, want stopped by alice for main is red", stopRepo, got)
	}
	if stopped[stopOtherRepo].Stopped {
		t.Fatalf("the stop of %s stopped %s too", stopRepo, stopOtherRepo)
	}
	if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || !stop.Stopped || stop.Reason != "main is red" {
		t.Fatalf("the merge bot reads the stop of %s as %+v (error %v), want it standing", stopRepo, stop, err)
	}

	again := requireStopSettings(t, apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, true, "still red"), "alice"), "the repeat")
	if again[stopRepo].Reason == nil || *again[stopRepo].Reason != "main is red" || *again[stopRepo].UpdatedAt != *got.UpdatedAt {
		t.Fatalf("the repeat changed the stop: %+v, want the first %+v", again[stopRepo], got)
	}
	if records := readStopRecords(t, handler, ""); records.Total != 1 {
		t.Fatalf("after the repeat the record holds %d stops, want 1", records.Total)
	}

	proxy := testserver.PersonalTokenOwnedBy(t, database, "alice", model.ScopePerson, model.ScopeApprove)
	resumed := requireStopSettings(t, apitest.TokenRequest(t, handler, http.MethodPatch, settingsPath, stopBody(stopRepo, false, "main is green"), proxy, uuid.NewString()), "the resume")
	if got := resumed[stopRepo]; got.Stopped || got.Reason == nil || *got.Reason != "main is green" || got.UpdatedBy == nil {
		t.Fatalf("after the resume %s reads %+v, want stopped false for main is green", stopRepo, got)
	}
	if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped {
		t.Fatalf("the merge bot reads the stop of %s as %+v (error %v) after the resume, want it cleared", stopRepo, stop, err)
	}

	records := readStopRecords(t, handler, "?repo=ACME/widgets")
	if records.Total != 1 || len(records.Items) != 1 || records.Next != nil {
		t.Fatalf("the record of %s = %+v, want one stop and no next page", stopRepo, records)
	}
	record := records.Items[0]
	if record.Repo != stopRepo || record.Reason != "main is red" || record.ClearedBy == nil || record.ClearedReason == nil || *record.ClearedReason != "main is green" {
		t.Fatalf("the record of the stop = %+v, want stopped for main is red and cleared for main is green", record)
	}
}

// TestTheSettingsWriteRefusesWhatItDoesNotServe sends each write that the route refuses, and the
// callers that it does not admit. Each is refused with its code and records no stop.
func TestTheSettingsWriteRefusesWhatItDoesNotServe(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	agent := testserver.PersonalTokenOwnedBy(t, database, "alice")
	for _, row := range []struct {
		name   string
		body   any
		login  string
		token  string
		status int
		code   string
	}{
		{"a repository the merge window does not serve", stopBody("acme/other", true, "red"), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a key that is no repository", stopBody("acme", true, "red"), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"two keys of one repository", map[string]any{"merge_bot": map[string]any{
			stopRepo: map[string]any{"stopped": true, "reason": "a"}, "ACME/widgets": map[string]any{"stopped": true, "reason": "b"},
		}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"no repository", map[string]any{"merge_bot": map[string]any{}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"no stopped", map[string]any{"merge_bot": map[string]any{stopRepo: map[string]any{"reason": "red"}}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"no reason", map[string]any{"merge_bot": map[string]any{stopRepo: map[string]any{"stopped": true}}}, "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"an empty reason", stopBody(stopRepo, true, "  "), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a resume with no reason", stopBody(stopRepo, false, ""), "alice", "", http.StatusBadRequest, "INVALID_INPUT"},
		{"a reason past 500 characters", stopBody(stopRepo, true, strings.Repeat("é", 501)), "alice", "", http.StatusBadRequest, "CAP_EXCEEDED"},
		{"a restricted member", stopBody(stopRepo, true, "red"), apitest.SightRestricted, "", http.StatusForbidden, "RESTRICTED_MEMBER"},
		{"a token that acts for no person", stopBody(stopRepo, true, "red"), "", agent, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"},
		{"no credential", stopBody(stopRepo, true, "red"), "", "", http.StatusUnauthorized, "NO_IDENTITY"},
	} {
		t.Run(row.name, func(t *testing.T) {
			var response *httptest.ResponseRecorder
			if row.token != "" {
				response = apitest.TokenRequest(t, handler, http.MethodPatch, settingsPath, row.body, row.token, uuid.NewString())
			} else {
				response = apitest.DispatchRequest(t, handler, http.MethodPatch, settingsPath, row.body, row.login)
			}
			apitest.RequireRefused(t, response, row.status, row.code)
		})
	}
	if records := readStopRecords(t, handler, ""); records.Total != 0 {
		t.Fatalf("the refused writes recorded %d stops, want none", records.Total)
	}
	if response := apitest.DispatchRequest(t, handler, http.MethodGet, settingsPath+"?include=merge_bot", nil, apitest.SightRestricted); response.Code != http.StatusOK ||
		strings.TrimSpace(response.Body.String()) != "{}" {
		t.Fatalf("a restricted member's read = %d %s, want 200 {} with no merge_bot", response.Code, response.Body.String())
	}
}

// TestTheRecordOfTheStopsPagesNewestFirst records three stops and reads them one to a page by next,
// newest first: each comes once, the last page names no next, limit=0 answers the total alone, a
// token is refused with another repo or where it is no token of this list, and a restricted member
// reads nothing.
func TestTheRecordOfTheStopsPagesNewestFirst(t *testing.T) {
	t.Parallel()
	handler, database := newStopServer(t)
	bot := mergebotstore.New(database.Pool)
	operator := model.Actor{Kind: "user", ID: "alice"}
	for _, reason := range []string{"first", "second", "third"} {
		if _, _, err := bot.SetOperatorStop(t.Context(), stopRepo, operator, reason, true); err != nil {
			t.Fatal(err)
		}
		if _, _, err := bot.SetOperatorStop(t.Context(), stopRepo, operator, "resume "+reason, false); err != nil {
			t.Fatal(err)
		}
	}
	var reasons []string
	query := "?limit=1&repo=" + stopRepo
	for pages := 0; ; pages++ {
		if pages == 3 {
			t.Fatalf("the list did not end after three pages, at %q", query)
		}
		page := readStopRecords(t, handler, query)
		if page.Total != 3 || len(page.Items) != 1 {
			t.Fatalf("page %s = %+v, want one of three stops", query, page)
		}
		reasons = append(reasons, page.Items[0].Reason)
		if page.Next == nil {
			break
		}
		next, err := url.Parse(*page.Next)
		if err != nil || next.Path != stopsPath {
			t.Fatalf("next %q is no address of this list: %v", *page.Next, err)
		}
		query = "?" + next.RawQuery
	}
	if strings.Join(reasons, ",") != "third,second,first" {
		t.Fatalf("the pages read %v, want third, second, first", reasons)
	}
	if count := readStopRecords(t, handler, "?limit=0"); count.Total != 3 || len(count.Items) != 0 || count.Next != nil {
		t.Fatalf("limit=0 = %+v, want the total 3 alone", count)
	}
	first := readStopRecords(t, handler, "?limit=1&repo="+stopRepo)
	token, err := url.Parse(*first.Next)
	if err != nil {
		t.Fatal(err)
	}
	pageToken := token.Query().Get("page_token")
	raw, err := base64.RawURLEncoding.DecodeString(pageToken)
	parts := strings.Split(string(raw), " ")
	if err != nil || len(parts) != 4 {
		t.Fatalf("the page token %q reads %q (error %v), want a list's name, a filter, a time and an id", pageToken, raw, err)
	}
	spoiled := func(at int, value string) string {
		changed := slices.Clone(parts)
		changed[at] = value
		return url.QueryEscape(base64.RawURLEncoding.EncodeToString([]byte(strings.Join(changed, " "))))
	}
	for _, row := range []struct {
		query, code string
		status      int
	}{
		{"?page_token=" + url.QueryEscape(pageToken) + "&repo=" + stopOtherRepo, "PAGE_TOKEN_FILTERS", http.StatusBadRequest},
		{"?page_token=" + url.QueryEscape(pageToken), "PAGE_TOKEN_FILTERS", http.StatusBadRequest},
		{"?page_token=not-a-token", "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?page_token=" + spoiled(0, "other-list") + "&repo=" + stopRepo, "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?page_token=" + spoiled(3, "urn:uuid:"+parts[3]) + "&repo=" + stopRepo, "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?page_token=" + spoiled(1, strings.ToUpper(parts[1])) + "&repo=" + stopRepo, "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?limit=201", "INVALID_LIMIT", http.StatusBadRequest},
		{"?repo=acme", "INVALID_REPOSITORY", http.StatusBadRequest},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, stopsPath+row.query, nil, "alice"), row.status, row.code)
	}
	apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, stopsPath, nil, apitest.SightRestricted), http.StatusForbidden, "RESTRICTED_MEMBER")
}

// TestTheOwnerProxysSessionTokenStopsAndResumesTheMergeBot sends the stop and the resume with the
// credential the owner proxy writes with: a token of the secrets broker for its own session, acting
// for a person under the project scope person. Both are written, as that person acting through the
// session. The control sends the same session's token named for one project, as the Legion daemon's
// is, which holds no person scope and is refused with nothing written.
func TestTheOwnerProxysSessionTokenStopsAndResumesTheMergeBot(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo, stopOtherRepo}},
	})
	apitest.SeedPeople(t, rig.Database, "alice")
	send := func(answer func(jkt string) ciphertoken.Introspection, body any) *httptest.ResponseRecorder {
		caller := testserver.NewBrokerCaller(t)
		token := "owner-proxy-" + caller.Jkt
		rig.Broker.Says(token, answer(caller.Jkt))
		request := caller.Presenting(t, http.MethodPatch, settingsPath, token, body)
		request.Header.Set("Idempotency-Key", uuid.NewString())
		return rig.Serve(request)
	}
	named := func(jkt string) ciphertoken.Introspection { return apitest.LiveNamedToken(jkt) }
	apitest.RequireRefused(t, send(named, stopBody(stopRepo, true, "main is red")), http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	bot := mergebotstore.New(rig.Database.Pool)
	if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped {
		t.Fatalf("after the refused stop the merge bot reads %+v (error %v), want no stop", stop, err)
	}
	for _, change := range []struct {
		stopped bool
		reason  string
	}{{true, "main is red"}, {false, "main is green"}} {
		got := requireStopSettings(t, send(apitest.PersonScopedTokenAnswer, stopBody(stopRepo, change.stopped, change.reason)), "the owner proxy's change")[stopRepo]
		by := got.UpdatedBy
		if got.Stopped != change.stopped || got.Reason == nil || *got.Reason != change.reason || by == nil || by.Kind != "user" || by.ID != apitest.BrokerTestPerson ||
			by.Act == nil || by.Act.Session != apitest.BrokerTestSession {
			t.Fatalf("after the owner proxy's change to stopped %t %s reads %+v by %+v, want it by %s acting through session %s",
				change.stopped, stopRepo, got, by, apitest.BrokerTestPerson, apitest.BrokerTestSession)
		}
		if stop, err := bot.OperatorStop(t.Context(), stopRepo); err != nil || stop.Stopped != change.stopped {
			t.Fatalf("the merge bot reads the stop of %s as %+v (error %v), want stopped %t", stopRepo, stop, err, change.stopped)
		}
	}
}

func TestTheStopRoutesWithNoMergeBotRecordsAreFeatureOff(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		DeliveryTestOptions: apitest.DeliveryTestOptions{MergeWindowRepos: []string{stopRepo}, NoMergeBot: true},
	})
	apitest.SeedPeople(t, database, "alice")
	for _, send := range []struct {
		method, target string
		body           any
	}{
		{http.MethodGet, settingsPath + "?include=merge_bot", nil},
		{http.MethodPatch, settingsPath, stopBody(stopRepo, true, "red")},
		{http.MethodGet, stopsPath, nil},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, send.method, send.target, send.body, "alice"), http.StatusNotFound, "FEATURE_OFF")
	}
}
