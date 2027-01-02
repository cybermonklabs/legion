//go:build testhooks

package rest_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func readBodyAs(route core.ApiRouteForTest, request *http.Request, delegated bool) error {
	decoder := usecases.MustV2DecoderForTest(route)
	if !delegated {
		_, err := usecases.V2DecoderReadBodyForTest(decoder, request)
		return err
	}
	request = requestkit.WithDecodedV2ForTest(request, &core.V2RequestForTest{Delegated: true})
	data, err := usecases.V2DecoderReadJSONBytesForTest(decoder, request)
	if err != nil {
		return err
	}
	_, decodeErr, refusal := usecases.DecodeDelegatedBodyForTest(&route, request, data)
	return cmp.Or(decodeErr, refusal)
}

func TestAMemberRuleHoldsForEveryBodyThatIsRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	issue := testserver.CreateTestIssue(t, handler, "CORE", "One JSON value")
	ask := testserver.OpenAskAs(t, handler, issue, apitest.AgentSession, "Which one?")
	values := map[string]any{"default_assignee": "alice", "default_repository": "acme/widgets", "proven_sessions": true, "asked_of": "alice",
		"daemon": map[string]any{"state_url": "http://legion.invalid:8080"}}
	contract := testserver.NewTourContract(t)
	snapshot := func() string {
		t.Helper()
		var state string
		if err := database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'projects', (select jsonb_agg(to_jsonb(p) order by p.key) from projects p),
				'daemons', (select jsonb_agg(to_jsonb(d) order by d.project) from legion_settings d),
				'asks', (select jsonb_agg(to_jsonb(a) order by a.id) from asks a),
				'events', (select count(*) from events),
				'keys', (select count(*) from request_keys)
			)::text
		`).Scan(&state); err != nil {
			t.Fatalf("read the stored state: %v", err)
		}
		return state
	}
	rulesABodyMember := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest &&
			slices.ContainsFunc(route.Authorities, func(rule core.AuthorityRuleForTest) bool { return rule.Where.In == core.PartBodyForTest })
	}
	visits := apptest.VisitsOfEntries(t, true, rulesABodyMember)
	ruled, heldByTheRoute, table := 0, 0, apptest.ReadOnlyTable()
	for served, route := range testserver.ServedWithRows(table) {
		if !rulesABodyMember(route) {
			continue
		}
		for _, rule := range route.Authorities {
			if rule.Where.In != core.PartBodyForTest {
				continue
			}
			held := requestkit.CallerRuleScopesForTest(route.Caller)
			if !slices.ContainsFunc(rule.Scopes, func(scope string) bool { return !slices.Contains(held, scope) }) {
				heldByTheRoute++
				continue
			}
			ruled++
			token := testserver.PersonalTokenHolding(t, database, held...)
			members := map[string]any{}
			if arm, union := route.Body.Arms[rule.Value]; union {
				encoded, err := json.Marshal(reflect.Zero(arm).Interface())
				if err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(encoded, &members); err != nil {
					t.Fatal(err)
				}
				members[rule.Where.Name] = rule.Value
			} else if value, given := values[rule.Where.Name]; given {
				members[rule.Where.Name] = value
			} else {
				t.Fatalf("%s %s: give the member %s a value here", route.Method, route.Pattern, rule.Where.Name)
			}
			path := strings.NewReplacer("/projects/{key}", "/projects/CORE", "/asks/{id}", "/asks/"+ask, "{id}", "00000000-0000-0000-0000-000000000001").Replace(route.Pattern)
			asked := testserver.AtPublicAddress(t, table, route, path, members)
			encoded, err := json.Marshal(asked.Body)
			if err != nil {
				t.Fatal(err)
			}
			what := fmt.Sprintf("%s %s, %s", route.Method, route.Pattern, rule)
			before := snapshot()
			send := func(body string) (*httptest.ResponseRecorder, apitest.RefusalAnswer) {
				t.Helper()
				request := apitest.RawJSONRequest(asked.Method, asked.Target, body)
				request.Header.Set("Authorization", "Bearer "+token)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				contract.HoldStatusOrDefault(t, served, response)
				return response, apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			}
			if response, refusal := send(string(encoded)); response.Code != http.StatusForbidden || refusal.Code != "OAUTH_SCOPE_REQUIRED" {
				t.Errorf("%s, the body alone = %d %s; want 403 OAUTH_SCOPE_REQUIRED", what, response.Code, response.Body.String())
			}
			for _, tail := range apitest.JSONBodyTails() {
				if response, refusal := send(string(encoded) + tail.Text); response.Code != http.StatusBadRequest || refusal.Code != "INVALID_JSON" {
					t.Errorf("%s, a %s after the body = %d %s; want 400 INVALID_JSON", what, tail.Name, response.Code, response.Body.String())
				}
			}
			if after := snapshot(); after != before {
				t.Errorf("%s stored a change:\nbefore=%s\nafter=%s", what, before, after)
			}
		}
		visits.Add(route)
	}
	if ruled == 0 {
		t.Fatal("the route table holds no rule on a member of a body")
	}
	t.Logf("%d rules, beside %d that ask for no more than their route does", ruled, heldByTheRoute)
}

func TestADelegatedRequestWithNoBodyIsRefusedWhereItsStateIsAskedFor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, state string
		delegated   bool
		want        string
	}{
		{"a delegated caller of an operation with a state", "resolved", true, apitest.DelegationOnlyCode},
		{"a delegated caller of an operation without one", "", true, ""},
		{"another caller", "resolved", false, ""},
	} {
		for _, length := range []int64{0, -1} {
			route := core.ApiRouteForTest{
				Method: http.MethodPost, Pattern: "/walked",
				Body:       core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: struct{}{}, Optional: true},
				Delegation: core.DelegationResolveForTest, DelegationState: row.state,
			}
			request := apitest.RawJSONRequest(http.MethodPost, "/walked", "")
			request.ContentLength = length
			err := readBodyAs(route, request, row.delegated)
			if got := refusalCodeOf(err); got != row.want {
				t.Errorf("%s, content length %d: refusal %q (%v), want %q", row.name, length, got, err, row.want)
			}
		}
	}
}

// TestADelegatedBodyIsReadAsHumaReadsIt: the gate of a delegated write reads the body before Huma does, of a
// route that Huma reads, and refuses what Huma could not read with Huma's own code.
func TestADelegatedBodyIsReadAsHumaReadsIt(t *testing.T) {
	t.Parallel()
	route := core.ApiRouteForTest{
		Method: http.MethodPost, Pattern: "/walked", HumaReads: true, Delegation: core.DelegationResolveForTest,
		Body: core.RequestBodyForTest{Kind: core.BodyJSONForTest, Type: struct {
			Actor string `json:"actor"`
		}{}},
	}
	for body, want := range map[string]string{
		`{"actor":"alice"}`:                "",
		`{"actor":"alice","colour":"red"}`: apitest.DelegationOnlyCode,
		`{"actor":"alice","actor":"bob"}`:  "INVALID_INPUT",
		`{"actor":7}`:                      "INVALID_INPUT",
		`{"actor"`:                         "INVALID_INPUT",
		"":                                 "INVALID_INPUT",
	} {
		err := readBodyAs(route, apitest.RawJSONRequest(http.MethodPost, "/walked", body), true)
		if got := refusalCodeOf(err); got != want {
			t.Errorf("the body %s: refusal %q (%v), want %q", body, got, err, want)
		}
	}
}

func TestADelegatedListBodyIsNoStateRequest(t *testing.T) {
	t.Parallel()
	delegatesAState := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest && route.DelegationState != ""
	}
	visits := apptest.VisitsOfEntries(t, true, delegatesAState)
	for _, route := range core.RoutesAndEntries(apptest.ReadOnlyTable()) {
		if !delegatesAState(route) {
			continue
		}
		for _, row := range []struct {
			name, body string
			delegated  bool
			want       string
		}{
			{"a delegated caller's list", `[]`, true, "INVALID_JSON"},
			{"a delegated caller's permitted state", `{"state":"` + route.DelegationState + `"}`, true, ""},
			{"another caller's list", `[]`, false, "STATE_INVALID"},
		} {
			err := readBodyAs(route, apitest.RawJSONRequest(route.Method, "/walked", row.body), row.delegated)
			if got := refusalCodeOf(err); got != row.want {
				t.Errorf("%s %s, %s: %q (%v), want %q", route.Method, route.Pattern, row.name, got, err, row.want)
			}
		}
		visits.Add(route)
	}
}
