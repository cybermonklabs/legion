//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var credentialCreationRows = map[string][]string{
	"POST /api/v1/me/agent-tokens":                    nil,
	"PATCH /api/v1/me/agent-tokens/{id}":              nil,
	"POST /api/v2/me/agent-tokens":                    nil,
	"PATCH /api/v2/me/agent-tokens/{id}":              nil,
	"POST /api/v1/credential-requests/machine-lookup": nil,
	"POST /api/v1/credential-requests/{id}/approve":   nil,
	"POST /api/v1/credential-requests/{id}/deny":      nil,
	"POST /api/v2/machine-login-lookups":              nil,
	"PATCH /api/v2/people/{email}":                    nil,
	"PUT /api/v2/credential-requests/{id}/state":      {"approved", "denied"},
}

func everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T, routes []core.ApiRouteForTest) {
	broker, rig := testserver.NewCredentialRelayRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "confirmed-box-with-approve"
	rig.Broker.Says(token, apitest.SignInApproveAnswer(caller.Jkt))
	existing := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "existing", []string{model.ScopePerson})
	tokens := func(t *testing.T) string {
		t.Helper()
		var snapshot string
		err := rig.Database.Pool.QueryRow(t.Context(), `select jsonb_build_array(
			(select jsonb_agg(to_jsonb(t) order by id) from agent_tokens t),
			(select jsonb_agg(to_jsonb(t) order by id) from agent_read_tokens t)
		)::text`).Scan(&snapshot)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	kinds := []struct {
		name, id, code string
		record         wire.RecordResponse
	}{
		{"machine login", strings.Repeat("a", 64), "ABCD-2345", wire.RecordResponse{Kind: "launcher_credential"}},
		{"Dispatch sign-in", strings.Repeat("b", 64), "BCDF-2345", wire.RecordResponse{Kind: "launcher_credential", DispatchScopes: new([]string{"person"})}},
		{wire.KindPersonSignInApprove, strings.Repeat("c", 64), "CDEF-2345", wire.RecordResponse{Kind: wire.KindPersonSignInApprove}},
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		states, listed := credentialCreationRows[name]
		if !listed {
			continue
		}
		if states == nil {
			states = []string{""}
		}
		for _, state := range states {
			for _, kind := range kinds {
				t.Run(strings.TrimSpace(name+" "+state)+" "+kind.name, func(t *testing.T) {
					target := strings.ReplaceAll(route.Pattern, "{id}", kind.id)
					target = strings.ReplaceAll(target, "{email}", "listed@example.com")
					body := map[string]any{"code": kind.code}
					if state != "" {
						body["state"] = state
					}
					if strings.Contains(target, "agent-tokens") {
						target = strings.ReplaceAll(route.Pattern, "{id}", existing.ID)
						body = map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}
						if route.Method == http.MethodPost {
							body["name"] = "a token"
						}
					}
					var payload any = body
					if route.Pattern == "/api/v2/people/{email}" {
						payload = map[string]any{"passkey_link": map[string]any{}}
					}
					kind.record.RecordID, kind.record.State = kind.id, "pending"
					broker.BodyByRoute["POST /v1/machine-logins/lookup"] = apitest.AsJSON(t, kind.record)
					before, beforeTokens := broker.Calls, tokens(t)
					request := caller.Presenting(t, route.Method, target, token, payload)
					request.Header.Set(contracts.IdempotencyKeyHeader, "refused-credential-write")
					response := rig.Serve(request)
					if response.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != apicode.BrowserSignInRequired.Name() {
						t.Errorf("box sign-in: %d %s, want 403 BROWSER_SIGN_IN_REQUIRED", response.Code, response.Body.String())
					}
					if broker.Calls != before || tokens(t) != beforeTokens {
						t.Error("the refused request reached the broker or wrote a personal token")
					}
					browser := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, route.Method, target, payload, "", ""), apitest.BrokerTestPerson))
					assertPastBoxApproveGate(t, route, browser)
				})
			}
		}
	}
	var claimed int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key = 'refused-credential-write'`).Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Errorf("refused credential writes claimed %d idempotency keys, want none", claimed)
	}
	t.Run("dismissed", func(t *testing.T) {
		const stateRow = "PUT /api/v2/credential-requests/{id}/state"
		at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool { return route.Method+" "+route.Pattern == stateRow })
		if at < 0 {
			t.Fatalf("the table mounts no %s", stateRow)
		}
		before := broker.Calls
		response := rig.Serve(caller.Presenting(t, http.MethodPut, "/api/v2/credential-requests/"+kinds[0].id+"/state", token,
			map[string]string{"state": "dismissed"}))
		assertPastBoxApproveGate(t, routes[at], response)
		if broker.Calls != before+1 {
			t.Errorf("dismissed reached the broker %d times, want 1", broker.Calls-before)
		}
	})
	const member = "member@example.com"
	testserver.SeedMember(t, rig.Database, rig.Deps, member, "full", "")
	for _, route := range testserver.ApproveRows(rig.Served) {
		name := route.Method + " " + route.Pattern
		if _, listed := credentialCreationRows[name]; listed {
			continue
		}
		if requestkit.CallerRuleAuthForTest(route.Caller) == "sign-in" {
			t.Run("sign-in only "+name, func(t *testing.T) {
				response := rig.Serve(caller.Presenting(t, route.Method, apitest.RouteProbePath(route.Pattern), token, testserver.ApproveProbeBody(t, route)))
				if refused, code := testserver.AuthRefusal(response, route.Caller); !refused || code != "403 "+apicode.OAuthScopeRequired.V1Name() {
					t.Errorf("box sign-in: %d %s, want 403 %s", response.Code, response.Body.String(), apicode.OAuthScopeRequired.V1Name())
				}
			})
			continue
		}
		if route.Caller.Kind != core.CallerAdminApproveForTest {
			t.Run("allowed "+name, func(t *testing.T) {
				response := rig.Serve(caller.Presenting(t, route.Method, apitest.RouteProbePath(route.Pattern), token, testserver.ApproveProbeBody(t, route)))
				assertPastBoxApproveGate(t, route, response)
			})
			continue
		}
		t.Run("refused "+name, func(t *testing.T) {
			target := strings.ReplaceAll(apitest.RouteProbePath(route.Pattern), "{email}", member)
			body := map[string]any{"member_kind": "full"}
			if name == "PATCH /api/v2/people/{email}" {
				// The removal (registration null) answers its status only for a registration, which an
				// administrator's PUT makes, whichever row ran first.
				registered := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPut, "/api/v2/members/"+member, body, "", ""), apitest.BrokerTestPerson))
				if registered.Code != http.StatusOK {
					t.Fatalf("register %s from %s's browser: %d %s, want 200", member, apitest.BrokerTestPerson, registered.Code, registered.Body.String())
				}
				body = map[string]any{"registration": nil}
			}
			response := rig.Serve(caller.Presenting(t, route.Method, target, token, body))
			if response.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != apicode.AdminRequired.Name() {
				t.Fatalf("%s under the confirmed box token answered %d %s, want 403 ADMIN_REQUIRED", name, response.Code, response.Body.String())
			}
			browser := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, route.Method, target, body, "", ""), apitest.BrokerTestPerson))
			if browser.Code != route.Shape.Status {
				t.Fatalf("%s from %s's browser answered %d %s, want %d", name, apitest.BrokerTestPerson, browser.Code, browser.Body.String(), route.Shape.Status)
			}
		})
	}
}

func assertPastBoxApproveGate(t *testing.T, route core.ApiRouteForTest, response *httptest.ResponseRecorder) {
	t.Helper()
	refused, _ := testserver.AuthRefusal(response, route.Caller)
	if refused || (response.Code == http.StatusForbidden &&
		apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code == apicode.BrowserSignInRequired.Name()) {
		t.Errorf("request did not pass the gate: %d %s", response.Code, response.Body.String())
	}
}
