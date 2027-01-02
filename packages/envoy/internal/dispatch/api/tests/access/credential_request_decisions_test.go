//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testport"
)

const decisionPath = "/api/v2/me/credential-requests/rec1"

var decisionVerbs = map[string]string{"approved": "approve", "denied": "deny", "dismissed": "dismiss"}

func decisionRelay(state string) string {
	return "POST /v1/credential-requests/rec1/" + decisionVerbs[state]
}

func relayedTo(rig *apitest.FakeBrokerRig, route string) int {
	relayed := 0
	for _, relay := range rig.RelaysSince(0) {
		if relay.Route == route {
			relayed++
		}
	}
	return relayed
}

func decidedMembers(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	members := apitest.DecodeBody[map[string]any](t, response)
	delete(members, "write_recipients")
	return members
}

func TestADecisionAnswersInItsDeclaredMembersAlone(t *testing.T) {
	t.Parallel()
	canary := apitest.PlantedCanary()
	const lookup = "POST /v1/machine-logins/lookup"
	for _, tc := range []struct {
		name   string
		body   map[string]any
		broker map[string]string
		want   map[string]any
	}{
		{
			"an approval without a code", map[string]any{"state": "approved"},
			map[string]string{decisionRelay("approved"): `{"state":"approved","credential_id":"cred1","note":"` + canary + `"}`},
			map[string]any{"record_id": "rec1", "state": "approved", "decided_at": nil, "credential_id": "cred1"},
		},
		{
			"an approval with a code", map[string]any{"state": "approved", "code": "ABCD-1234", "scopes": []string{"person"}},
			map[string]string{
				decisionRelay("approved"): `{"state":"approved","credential_id":"cred1"}`,
				lookup:                    `{"record_id":"rec1","state":"pending","approver":"alice","note":"` + canary + `"}`,
			},
			map[string]any{"record_id": "rec1", "state": "approved", "decided_at": nil, "credential_id": "cred1"},
		},
		{
			"a denial", map[string]any{"state": "denied"},
			map[string]string{decisionRelay("denied"): `{"state":"denied","note":"` + canary + `"}`},
			map[string]any{"record_id": "rec1", "state": "denied", "decided_at": nil, "credential_id": nil},
		},
		{
			"a dismissal", map[string]any{"state": "dismissed"},
			map[string]string{decisionRelay("dismissed"): `{"record_id":"rec1","dismissed_by":"bob","dismissed_at":"2026-11-19T00:00:00Z","note":"` + canary + `"}`},
			map[string]any{"record_id": "rec1", "state": "dismissed", "decided_at": "2026-11-19T00:00:00Z", "credential_id": nil},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := apitest.NewFakeBrokerRig(t)
			for route, body := range tc.broker {
				rig.BodyByRoute[route] = body
			}
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, decisionPath, tc.body, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", response.Code, response.Body)
			}
			if got := decidedMembers(t, response); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the answer = %v, want %v and no other member", got, tc.want)
			}
			for route := range tc.broker {
				if asked := relayedTo(rig, route); asked != 1 {
					t.Errorf("the broker got %d requests at %s, want 1", asked, route)
				}
			}
		})
	}
}

func TestADecisionThatStandsIsAnsweredWithNoSecondOne(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	rig.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","state":"approved","approver":"alice","decided":{"at":"2026-11-19T00:00:00Z","by":"alice","credential_id":"cred1"}}`
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, decisionPath, map[string]any{"state": "approved", "code": "ABCD-1234"}, "alice")
	want := map[string]any{"record_id": "rec1", "state": "approved", "decided_at": "2026-11-19T00:00:00Z", "credential_id": "cred1"}
	if got := decidedMembers(t, response); response.Code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("the answer = %d %v, want 200 %v", response.Code, got, want)
	}
	if relayed := relayedTo(rig, decisionRelay("approved")); relayed != 0 {
		t.Errorf("the broker was asked for %d decisions, want none", relayed)
	}
}

func TestEachDecisionRefusesACallerWithoutItsScopes(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	personAlone := apitest.MintPersonalToken(t, handler, "alice", "person alone", []string{model.ScopePerson}).Token
	both := apitest.MintPersonalToken(t, handler, "alice", "person and approve", []string{model.ScopePerson, model.ScopeApprove}).Token
	for state, missing := range map[string]string{"approved": model.ScopeApprove, "denied": model.ScopeApprove, "dismissed": ""} {
		t.Run(state, func(t *testing.T) {
			send := func(token string) int {
				before := rig.Calls
				response := apitest.AgentRequest(t, handler, http.MethodPatch, decisionPath, map[string]any{"state": state}, token)
				if response.Code == http.StatusOK {
					return rig.Calls - before
				}
				scope := model.ScopePerson
				if token == personAlone {
					scope = missing
				}
				if scope == "" {
					t.Errorf("a token with person alone = %d %s, want the dismissal taken", response.Code, response.Body)
				} else {
					apitest.RequireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.Name(), scope)
				}
				if rig.Calls != before {
					t.Errorf("the refused request asked the broker %d times, want none", rig.Calls-before)
				}
				return 0
			}
			if asked := send("agent-token"); asked != 0 {
				t.Errorf("an agent's token was taken and asked the broker %d times, want it refused", asked)
			}
			if asked := send(personAlone); (asked == 1) != (missing == "") {
				t.Errorf("a token with person alone asked the broker %d times; the scope that it lacks is %q", asked, missing)
			}
			if asked := send(both); asked != 1 {
				t.Errorf("a token with person and approve asked the broker %d times, want once", asked)
			}
			before := rig.Calls
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodPatch, decisionPath, map[string]any{"state": state}, ""),
				http.StatusUnauthorized, apicode.NoIdentity.Name())
			if rig.Calls != before {
				t.Error("a request with no identity reached the broker")
			}
		})
	}
}

func TestADecisionNamesOneOfThreeStates(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for _, body := range []string{`{}`, `{"state":null}`, `{"state":"pending"}`, `{"state":"expired"}`, `{"state":"Approved"}`, `{"code":"ABCD-1234"}`} {
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, decisionPath, json.RawMessage(body), "alice")
		apitest.RequireRefused(t, response, http.StatusBadRequest, apicode.InvalidInput.Name())
	}
	if rig.Calls != 0 {
		t.Errorf("the refused bodies asked the broker %d times, want none", rig.Calls)
	}
}

// The gate reads the state before the handler does, so a body that names two of them must not pass the
// gate with one and reach the broker with the other.
func TestABodyThatNamesTwoStatesGetsNoDecisionThatItsTokenMayNotMake(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL})
	for _, address := range []struct{ method, path string }{
		{http.MethodPut, "/api/v2/credential-requests/rec1/state"},
		{http.MethodPatch, decisionPath},
	} {
		for _, token := range []struct{ name, value, may, mayNot string }{
			{"an approve-only token", rig.ApproveOnly, "approved", "dismissed"},
			{"a token with person alone", rig.Person, "dismissed", "approved"},
		} {
			for _, form := range []string{
				`{"state":"<may>","state":"<not>"}`, `{"state":"<not>","state":"<may>"}`,
				`{"state":"<may>","State":"<not>"}`, `{"State":"<not>","state":"<may>"}`,
				`{"state":"<not>","State":"<may>"}`, `{"State":"<may>","state":"<not>"}`,
				`{"st\u0061te":"<not>"}`, `{"state":"<may>","st\u0061te":"<not>"}`, `{"STATE":"<not>"}`,
			} {
				body := strings.NewReplacer("<may>", token.may, "<not>", token.mayNot).Replace(form)
				t.Run(address.method+" "+token.name+" "+body, func(t *testing.T) {
					before := relayedTo(broker, decisionRelay(token.mayNot))
					response := rig.Send(t, token.value, address.method, address.path, json.RawMessage(body))
					if relayed := relayedTo(broker, decisionRelay(token.mayNot)) - before; relayed != 0 {
						t.Fatalf("the broker was asked %d times for the state %s: %d %s", relayed, token.mayNot, response.Code, response.Body)
					}
				})
			}
		}
	}
}

func TestADecisionRepeatedUnderItsKeyAsksTheBrokerOnce(t *testing.T) {
	t.Parallel()
	for state := range decisionVerbs {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			rig := apitest.NewFakeBrokerRig(t)
			handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: rig.Server.URL})
			for _, answer := range []struct {
				name   string
				status int
				body   string
			}{
				{"taken", http.StatusOK, `{"state":"` + state + `"}`},
				{"refused by the broker", http.StatusConflict, `{"code":"RECORD_TERMINAL","error":"this request has already been decided"}`},
			} {
				rig.StatusByRoute[decisionRelay(state)], rig.BodyByRoute[decisionRelay(state)] = answer.status, answer.body
				before, key := relayedTo(rig, decisionRelay(state)), uuid.NewString()
				first := apitest.KeyedRequest(t, handler, http.MethodPatch, decisionPath, map[string]any{"state": state}, "alice", key)
				again := apitest.KeyedRequest(t, handler, http.MethodPatch, decisionPath, map[string]any{"state": state}, "alice", key)
				if (first.Code == http.StatusOK) != (answer.status == http.StatusOK) || apitest.Replayed(first) {
					t.Errorf("%s: the first answer = %d %s", answer.name, first.Code, first.Body)
				}
				if again.Code != first.Code || again.Body.String() != first.Body.String() || !apitest.Replayed(again) {
					t.Errorf("%s: the repeat = %d %s, want the first answer replayed: %d %s", answer.name, again.Code, again.Body, first.Code, first.Body)
				}
				if relayed := relayedTo(rig, decisionRelay(state)) - before; relayed != 1 {
					t.Errorf("%s: the two requests asked the broker %d times, want once", answer.name, relayed)
				}
			}
		})
	}
}

func TestADecisionThatTheBrokerDoesNotAnswerIsUnavailable(t *testing.T) {
	t.Parallel()
	handler := testserver.NewCredentialTestHandler(t, "http://"+testport.Refused(t))
	for state := range decisionVerbs {
		for _, body := range []map[string]any{{"state": state}, {"state": state, "code": "ABCD-1234"}} {
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, decisionPath, body, "alice")
			apitest.RequireRefused(t, response, http.StatusServiceUnavailable, apicode.AgentSecretsUnavailable.Name())
		}
	}
}

func TestADecisionRelaysTheRefusalsThatItsCallerCanAnswer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, route, broker string
		body                map[string]any
		status              int
		code, message       string
	}{
		{
			"an approval that lacks its code", decisionRelay("approved"), "CODE_REQUIRED", map[string]any{"state": "approved"},
			http.StatusBadRequest, "CODE_REQUIRED", "a confirmation code is required",
		},
		{
			"an approver that Dispatch named wrongly", decisionRelay("approved"), "APPROVER_IS_GROUP", map[string]any{"state": "approved"},
			http.StatusBadGateway, "AGENT_SECRETS_REFUSAL_UNDECLARED", "the secrets broker answered 400 APPROVER_IS_GROUP",
		},
		{
			"a dismissal that Dispatch wrote wrongly", decisionRelay("dismissed"), "INVALID_DISMISSAL", map[string]any{"state": "dismissed"},
			http.StatusBadGateway, "AGENT_SECRETS_REFUSAL_UNDECLARED", "the secrets broker answered 400 INVALID_DISMISSAL",
		},
		{
			"a look-up that Dispatch wrote wrongly", "POST /v1/machine-logins/lookup", "INVALID_LOOKUP", map[string]any{"state": "denied", "code": "ABCD-1234"},
			http.StatusBadGateway, "AGENT_SECRETS_REFUSAL_UNDECLARED", "the secrets broker answered 400 INVALID_LOOKUP",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := apitest.NewFakeBrokerRig(t)
			rig.StatusByRoute[tc.route] = http.StatusBadRequest
			rig.BodyByRoute[tc.route] = `{"code":"` + tc.broker + `","error":"the broker's own words"}`
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
			response := apitest.DispatchRequest(t, handler, http.MethodPatch, decisionPath, tc.body, "alice")
			apitest.RequireRefused(t, response, tc.status, tc.code)
			if said := apitest.DecodeBody[struct{ Error string }](t, response).Error; said != tc.message {
				t.Errorf("the refusal says %q, want %q", said, tc.message)
			}
		})
	}
}

func TestTheApproverOfADecisionIsTheTokensPerson(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL})
	for _, state := range []string{"approved", "denied"} {
		before := broker.Calls
		named := rig.Send(t, rig.ApproveOnly, http.MethodPatch, decisionPath, map[string]any{"state": state, "approver": "somebody-else"})
		apitest.RequireRefused(t, named, http.StatusBadRequest, apicode.InvalidInput.Name(), "body.approver")
		if broker.Calls != before {
			t.Fatalf("%s: a body that names an approver asked the broker %d times, want none", state, broker.Calls-before)
		}
		response := rig.Send(t, rig.ApproveOnly, http.MethodPatch, decisionPath, map[string]any{"state": state})
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s, want 200", state, response.Code, response.Body)
		}
		var bodies []string
		for _, relay := range broker.RelaysSince(0) {
			if relay.Route == decisionRelay(state) {
				bodies = append(bodies, relay.Body)
			}
		}
		if want := []string{`{"approver":"` + apitest.BrokerTestPerson + `"}`}; !slices.Equal(bodies, want) {
			t.Errorf("%s: the broker got %q, want %q", state, bodies, want)
		}
	}
}
