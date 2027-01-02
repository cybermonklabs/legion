//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchops/credentialrequests"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	typedCode       = "ABCD-2345"
	typedCodeHeader = "Dispatch-Login-Code"
	brokerLookup    = "POST /v1/machine-logins/lookup"
	typedLogin      = `{"record_id":"rec1","kind":"launcher_credential","state":"approved","approver":"alice","machine_account":null,"thumbprint":null,` +
		`"enrollment":null,"session":{"request":null,"enrollment":null},"identifiers":["a-machine"],"service":null,"dispatch_scopes":["person"],` +
		`"reason":"a sign-in","lifetime_seconds":3600,"rules_version":"v1","expires_at":"2026-12-02T00:00:00Z","requested_at":"2026-12-01T00:00:00Z",` +
		`"decided":{"event":"approved","at":"2026-12-01T12:00:00Z","credential_id":"cred1"}`
)

func withTypedCode(request *http.Request, code string) *http.Request {
	request.Header.Set(typedCodeHeader, code)
	return request
}

func answerTo(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

func TestATypedCodeFindsItsLoginInItsDeclaredMembersAlone(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	canary := apitest.PlantedCanary()
	rig.BodyByRoute[brokerLookup] = typedLogin + `,"note":"` + canary + `"}`
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	answer := answerTo(handler, withTypedCode(apitest.NewDispatchRequest(t, http.MethodGet, myCredentialRequestsPath, nil, "alice"), typedCode))
	want := map[string]any{"total": nil, "next": nil, "items": []any{map[string]any{
		"record_id": "rec1", "kind": "launcher_credential", "state": "approved", "identifiers": []any{"a-machine"},
		"requested_at": "2026-12-01T00:00:00Z", "expires_at": "2026-12-02T00:00:00Z", "reason": "a sign-in",
		"session": map[string]any{"request": nil, "enrollment": nil}, "dispatch_scopes": []any{"person"},
		"login": map[string]any{
			"approver": "alice", "machine_account": nil, "thumbprint": nil, "service": nil, "lifetime_seconds": float64(3600),
			"rules_version": "v1", "decided": map[string]any{"event": "approved", "at": "2026-12-01T12:00:00Z", "credential_id": "cred1"},
		},
	}}}
	if got := apitest.DecodeBody[map[string]any](t, answer); answer.Code != http.StatusOK || !reflect.DeepEqual(got, want) {
		t.Errorf("the answer = %d %v, want 200 %v", answer.Code, got, want)
	}
	if kept := answer.Header().Get("Cache-Control"); !strings.Contains(kept, "no-store") {
		t.Errorf("the answer says Cache-Control %q, want no-store", kept)
	}
	relays := rig.RelaysSince(0)
	if len(relays) != 1 || relays[0].Route != brokerLookup || relays[0].Body != `{"code":"`+typedCode+`"}` {
		t.Errorf("the broker got %+v, want one look-up of the code", relays)
	}
}

func TestATypedCodeSaysWhatBecameOfItsLogin(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL})
	undecided := typedLogin[:strings.Index(typedLogin, `,"decided"`)] + `,"decided":null}`
	for _, code := range []struct {
		name, body, state, refused string
		status                     int
	}{
		{"no login has it", `{"code":"NO_SUCH_CODE","error":"no pending machine login has this code"}`, "", "", http.StatusNotFound},
		{"its login expired", strings.Replace(undecided, `"state":"approved"`, `"state":"expired"`, 1), "expired", "", http.StatusOK},
		{"its login was approved", typedLogin + `}`, "approved", "", http.StatusOK},
		{"a box sign-in's, outside a browser", `{"code":"BROWSER_SIGN_IN_REQUIRED","error":"sign in to Dispatch in a browser to confirm or deny this box sign-in"}`,
			"", apicode.BrowserSignInRequired.Name(), http.StatusForbidden},
	} {
		t.Run(code.name, func(t *testing.T) {
			broker.StatusByRoute[brokerLookup], broker.BodyByRoute[brokerLookup] = code.status, code.body
			answer := answerTo(rig.Handler, withTypedCode(rig.Caller.Presenting(t, http.MethodGet, myCredentialRequestsPath, rig.ApproveOnly, nil), typedCode))
			if code.refused != "" {
				apitest.RequireRefused(t, answer, http.StatusForbidden, code.refused)
				return
			}
			page := apitest.DecodeBody[credentialrequests.CredentialRequestsPageV2](t, answer)
			want := 1
			if code.state == "" {
				want = 0
			}
			if answer.Code != http.StatusOK || page.Items == nil || len(page.Items) != want || page.Total != nil || page.Next != nil || want == 1 && page.Items[0].State != code.state {
				t.Errorf("the answer = %d %s, want 200 and %d login %s", answer.Code, answer.Body, want, code.state)
			}
			if kept := answer.Header().Get("Cache-Control"); kept != "private, no-store" {
				t.Errorf("the answer says Cache-Control %q, want private, no-store", kept)
			}
		})
	}
}

// The broker's bucket is the one limit on tries of a code. Each try at either address is one call of the same
// route of the broker, also when it finds nothing, and the broker's refusal at the limit reaches the caller.
func TestTriesOfACodeCountAlikeAtBothAddresses(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	old := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/machine-login-lookups", cipherwire.MachineLookupRequest{Code: typedCode}, "alice")
	}
	final := func() *httptest.ResponseRecorder {
		return answerTo(handler, withTypedCode(apitest.NewDispatchRequest(t, http.MethodGet, myCredentialRequestsPath, nil, "alice"), typedCode))
	}
	rig.StatusByRoute[brokerLookup], rig.BodyByRoute[brokerLookup] = http.StatusNotFound, `{"code":"NO_SUCH_CODE","error":"no pending machine login has this code"}`
	for try := range 3 {
		if missing, empty := old(), final(); missing.Code != http.StatusNotFound || empty.Code != http.StatusOK {
			t.Errorf("a code that no login has = %d at the old address and %d at the final one, want 404 and 200", missing.Code, empty.Code)
		}
		if asked := relayedTo(rig, brokerLookup); asked != 2*(try+1) {
			t.Errorf("%d tries asked the broker %d times", 2*(try+1), asked)
		}
	}
	rig.StatusByRoute[brokerLookup], rig.BodyByRoute[brokerLookup] = http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"too many requests with a ServiceAccount token; try again later"}`
	rig.HeaderByRoute[brokerLookup] = http.Header{"Retry-After": {"1"}}
	for name, answer := range map[string]*httptest.ResponseRecorder{"the old address": old(), "the final address": final()} {
		apitest.RequireRefused(t, answer, http.StatusServiceUnavailable, apicode.RateLimited.Name())
		if wait := answer.Header().Get("Retry-After"); wait == "" {
			t.Errorf("%s refuses at the broker's limit and names no Retry-After", name)
		}
	}
}

// A header without a code is a slip of the sender. The list in its place would show a person who types
// a code every other request, and would pass an approve-only token by the rule of the look-up.
func TestAHeaderThatNamesNoOneLoginIsRefused(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for name, asked := range map[string]struct{ code, query string }{
		"no code":      {"", ""},
		"blanks":       {"  ", ""},
		"a state":      {typedCode, "?state=pending"},
		"a page size":  {typedCode, "?limit=10"},
		"a count":      {typedCode, "?limit=0"},
		"a page token": {typedCode, "?page_token=next"},
	} {
		t.Run(name, func(t *testing.T) {
			answer := answerTo(handler, withTypedCode(apitest.NewDispatchRequest(t, http.MethodGet, myCredentialRequestsPath+asked.query, nil, "alice"), asked.code))
			apitest.RequireRefused(t, answer, http.StatusBadRequest, apicode.InvalidInput.Name())
		})
	}
	if rig.Calls != 0 {
		t.Errorf("the refused requests asked the broker %d times, want none", rig.Calls)
	}
}

// Each kind of caller gets at the new address what it gets at the old ones: the look-up by its code at
// POST /machine-login-lookups, and the list at GET /credential-requests.
func TestEachCallerLooksUpACodeWhereItCouldBefore(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	broker.BodyByRoute[brokerLookup] = typedLogin + `}`
	broker.BodyByRoute["GET /v1/pending"] = `{"pending":[]}`
	rig := testserver.NewApproveOnlyRig(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL})
	const box, agent, scoped = "confirmed-box-with-approve", "a-named-token", "a-read-only-token"
	rig.Broker.Says(box, apitest.SignInApproveAnswer(rig.Caller.Jkt))
	rig.Broker.Says(agent, apitest.LiveNamedToken(rig.Caller.Jkt))
	rig.Broker.Says(scoped, apitest.ReadOnlyToken(rig.Caller.Jkt))
	personAlone := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "person alone", []string{model.ScopePerson}).Token
	both := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "person and approve", []string{model.ScopePerson, model.ScopeApprove}).Token
	ofBroker := func(token string) func(method, path string, body any) *http.Request {
		return func(method, path string, body any) *http.Request {
			return rig.Caller.Presenting(t, method, path, token, body)
		}
	}
	personal := func(token string) func(method, path string, body any) *http.Request {
		return func(method, path string, body any) *http.Request {
			return apitest.NewAgentRequest(t, method, path, body, token)
		}
	}
	for _, caller := range []struct {
		name    string
		request func(method, path string, body any) *http.Request
		lists   string
		looksUp string
	}{
		{"a browser", func(method, path string, body any) *http.Request {
			return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson)
		}, "", ""},
		{"an approve-only token", ofBroker(rig.ApproveOnly), "APPROVE_ONLY_TOKEN", ""},
		{"a box sign-in with approve", ofBroker(box), "", apicode.BrowserSignInRequired.Name()},
		{"a token with the person scope", ofBroker(rig.Person), "", apicode.OAuthScopeRequired.Name()},
		{"a personal token with person alone", personal(personAlone), "", apicode.OAuthScopeRequired.Name()},
		{"a personal token with person and approve", personal(both), "", ""},
		{"an agent's token", ofBroker(agent), apicode.OAuthScopeRequired.Name(), apicode.OAuthScopeRequired.Name()},
		{"the shared token", personal("agent-token"), apicode.OAuthScopeRequired.Name(), apicode.OAuthScopeRequired.Name()},
		{"a token that only reads", ofBroker(scoped), apicode.OAuthScopeRequired.Name(), "*"},
	} {
		t.Run(caller.name, func(t *testing.T) {
			hold := func(what string, request *http.Request, want, relay string) {
				t.Helper()
				before := relayedTo(broker, relay)
				answer, asked := answerTo(rig.Handler, request), 1
				if want != "" {
					asked = 0
					refused := apitest.DecodeBody[apitest.RefusalAnswer](t, answer)
					if answer.Code != http.StatusForbidden || want != "*" && refused.Code != want {
						t.Errorf("%s = %d %s, want 403 %s", what, answer.Code, answer.Body, want)
					}
				} else if answer.Code != http.StatusOK {
					t.Errorf("%s = %d %s, want 200", what, answer.Code, answer.Body)
				}
				if got := relayedTo(broker, relay) - before; got != asked {
					t.Errorf("%s asked the broker %d times, want %d", what, got, asked)
				}
			}
			code := cipherwire.MachineLookupRequest{Code: typedCode}
			hold("the look-up at its old address", caller.request(http.MethodPost, "/api/v2/machine-login-lookups", code), caller.looksUp, brokerLookup)
			hold("the look-up at the list", withTypedCode(caller.request(http.MethodGet, myCredentialRequestsPath, nil), typedCode), caller.looksUp, brokerLookup)
			hold("the list at its old address", caller.request(http.MethodGet, "/api/v2/credential-requests", nil), caller.lists, "GET /v1/pending")
			hold("the list", caller.request(http.MethodGet, myCredentialRequestsPath, nil), caller.lists, "GET /v1/pending")
		})
	}
}

// The code approves a login, so no line of the log may hold it: not of a request that finds its login,
// and not of one that is refused.
func TestNoLineOfTheLogHoldsATypedCode(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	broker.BodyByRoute[brokerLookup] = typedLogin + `}`
	logged, logger := apitest.ServerLog()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{AgentSecretsURL: broker.Server.URL, Logger: logger})
	for name, asked := range map[string]struct {
		login, query string
		broker       int
		status       int
	}{
		"found":                        {"alice", "", http.StatusOK, http.StatusOK},
		"refused by Dispatch":          {"alice", "?state=pending", http.StatusOK, http.StatusBadRequest},
		"refused with no caller":       {"", "", http.StatusOK, http.StatusUnauthorized},
		"refused by a broken broker":   {"alice", "", http.StatusInternalServerError, http.StatusBadGateway},
		"refused with an unknown code": {"alice", "", http.StatusTeapot, http.StatusBadGateway},
	} {
		broker.StatusByRoute[brokerLookup] = asked.broker
		answer := answerTo(handler, withTypedCode(apitest.NewDispatchRequest(t, http.MethodGet, myCredentialRequestsPath+asked.query, nil, asked.login), typedCode))
		if answer.Code != asked.status {
			t.Errorf("%s: %d %s, want %d", name, answer.Code, answer.Body, asked.status)
		}
		if strings.Contains(answer.Body.String(), typedCode) {
			t.Errorf("%s: the answer repeats the code: %s", name, answer.Body)
		}
	}
	lines := apitest.AccessLines(t, logged)
	if len(lines) < 5 {
		t.Fatalf("the log holds %d access lines, want one for each request", len(lines))
	}
	if whole := logged.String(); strings.Contains(whole, typedCode) || strings.Contains(whole, strings.ReplaceAll(typedCode, "-", "")) {
		t.Errorf("the log holds the typed code:\n%s", whole)
	}
}
