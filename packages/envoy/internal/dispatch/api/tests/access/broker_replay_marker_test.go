//go:build testhooks

package access_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func TestOwnRefusalMarksOnlyProblemFormAndBrokerRoutes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		problem bool
		broker  bool
		marked  bool
	}{
		{"plain-v2", false, false, false},
		{"problem-v2", true, false, true},
		{"plain-broker-v2", false, true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
			pattern := "/api/v2/marker-" + row.name
			route := api.V1RouteForTest(served, testserver.KeyedRigRoute(pattern))
			route.Version, route.Columns = core.ApiV2ForTest, row.problem
			if row.broker {
				route.Refusals = []apicode.Refusal{access.BrokerUnconfiguredRefusalForTest}
			}
			routes := []core.ApiRouteForTest{route}
			(*api.ServerBrokerRoutesForTest(served)) = api.ServerMountBrokerReplaysForTest(served, routes)
			route = routes[0]
			mux := http.NewServeMux()
			mux.HandleFunc(http.MethodPost+" "+pattern, api.RouteContextForTest(requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Route: &route}),
				api.ServerGateCallerScopesForTest(served, route, api.ServerKeyedWritesForTest(served, route, func(w http.ResponseWriter, r *http.Request) {
					core.WriteErrorForTest(w, r, apicode.InvalidBody, "the marker probe refuses this body")
				})))))
			first := apitest.KeyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
			if first.Code != http.StatusBadRequest {
				t.Fatalf("first answer = %d %s, want 400", first.Code, first.Body)
			}
			var marked bool
			if err := database.Pool.QueryRow(t.Context(), `select headers::jsonb ? $3 from request_keys where login = $1 and idempotency_key = $2`,
				"alice", row.name, core.StoredOwnRefusalForTest).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if marked != row.marked {
				t.Errorf("stored own-refusal marker = %t, want %t", marked, row.marked)
			}
			repeat := apitest.KeyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
			if repeat.Code != first.Code || repeat.Body.String() != first.Body.String() || repeat.Header().Get("Content-Type") != first.Header().Get("Content-Type") || !apitest.Replayed(repeat) {
				t.Fatalf("repeat = %d %s, want the first answer %d %s", repeat.Code, repeat.Body, first.Code, first.Body)
			}
			if _, disclosed := repeat.Header()[core.StoredOwnRefusalForTest]; disclosed {
				t.Error("the private marker reached the replay's response headers")
			}
			if !row.problem && !row.broker {
				route.Columns = true
				converted := apitest.KeyedRequest(t, mux, http.MethodPost, pattern, map[string]any{}, "alice", row.name)
				if converted.Code != first.Code || converted.Header().Get("Content-Type") != apirefusal.ProblemContentType {
					t.Fatalf("a later problem-form route replayed %d %s %s, want the earlier refusal converted to a problem", converted.Code, converted.Header().Get("Content-Type"), converted.Body)
				}
			}
		})
	}
}

func TestV1BrokerReplayFollowsItsMountedV2Successor(t *testing.T) {
	t.Parallel()
	_, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	legacy := api.V1RouteForTest(served, testserver.KeyedRigRoute("/api/v1/new-broker-entry"))
	legacy.Successor = core.SuccessorIsForTest(http.MethodPost, "/new-broker-entry")
	modern := *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{
		RouteRow: core.RouteRowForTest{
			Method: http.MethodPost, Pattern: "/api/v2/new-broker-entry",
			Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Refusals: []apicode.Refusal{access.BrokerUnconfiguredRefusalForTest},
		},
		Version: core.ApiV2ForTest,
	})
	unrelated := api.V1RouteForTest(served, testserver.KeyedRigRoute("/api/v1/unrelated-replay"))
	unrelated.Successor = core.SuccessorIsForTest(http.MethodGet, "/new-broker-entry")
	routes := []core.ApiRouteForTest{legacy, modern, unrelated}
	(*api.ServerBrokerRoutesForTest(served)) = api.ServerMountBrokerReplaysForTest(served, routes)
	legacy, modern, unrelated = routes[0], routes[1], routes[2]
	for _, route := range []core.ApiRouteForTest{legacy, modern} {
		if !(*api.ServerBrokerRoutesForTest(served))[route.Method+" "+route.Pattern] || core.KeyedRouteReplayForTest(core.RecoveryRouteKeyedForTest(&route.Recovery)) == nil {
			t.Fatalf("%s %s has no broker replay derived from its v2 declaration", route.Method, route.Pattern)
		}
	}
	if (*api.ServerBrokerRoutesForTest(served))[unrelated.Method+" "+unrelated.Pattern] || core.KeyedRouteReplayForTest(core.RecoveryRouteKeyedForTest(&unrelated.Recovery)) != nil {
		t.Fatal("a successor with another method acquired the broker replay")
	}
	runs := 0
	mux := http.NewServeMux()
	mux.HandleFunc(http.MethodPost+" "+legacy.Pattern, api.RouteContextForTest(requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV1ForTest, Route: &legacy}),
		api.ServerGateCallerScopesForTest(served, legacy, api.ServerKeyedWritesForTest(served, legacy, func(w http.ResponseWriter, r *http.Request) {
			runs++
			core.WriteErrorForTest(w, r, apicode.InvalidBody, "the route refuses this body")
		})))))
	const key = "new-broker-entry"
	first := apitest.KeyedRequest(t, mux, http.MethodPost, legacy.Pattern, nil, "alice", key)
	if first.Code != http.StatusBadRequest {
		t.Fatalf("first answer = %d %s, want 400", first.Code, first.Body)
	}
	var marked bool
	if err := database.Pool.QueryRow(t.Context(),
		`select headers::jsonb ? $3 from request_keys where login = $1 and idempotency_key = $2`,
		"alice", key, core.StoredOwnRefusalForTest).Scan(&marked); err != nil {
		t.Fatal(err)
	}
	if !marked {
		t.Error("a v1 broker route's own refusal has no provenance marker")
	}
	canary := apitest.PlantedCanary()
	apitest.SeedExec(t, database, "an older broker answer on a new v1 route", `
		update request_keys set status = $3, response = $4, headers = $5::jsonb
		where login = $1 and idempotency_key = $2`, "alice", key, http.StatusConflict,
		[]byte(`{"code":"GRANT_MOVING","error":"`+canary+`","answer_id":"answer-new-route"}`),
		`{"Content-Type":["application/json"]}`)
	repeat := apitest.KeyedRequest(t, mux, http.MethodPost, legacy.Pattern, nil, "alice", key)
	body := apitest.DecodeBody[access.BrokerRefusalV2ForTest](t, repeat)
	if repeat.Code != http.StatusConflict || !apitest.Replayed(repeat) || body.Code != "GRANT_MOVING" ||
		body.Error != "the grant moved to another box each time the revoke read it, so nothing was revoked: run the same revoke again" ||
		body.AnswerID != "answer-new-route" || strings.Contains(repeat.Body.String(), canary) || runs != 1 {
		t.Fatalf("replay = %d %s, replayed %v, handler runs %d, want the broker's fixed refusal without another run",
			repeat.Code, repeat.Body, apitest.Replayed(repeat), runs)
	}
}
