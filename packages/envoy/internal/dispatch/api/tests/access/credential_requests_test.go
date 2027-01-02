//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/brokercall"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testport"
)

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // captureLog replaces the default logger.
func TestEveryBrokerRouteNotesTheActingAgentWhereItActs(t *testing.T) {
	var brokerCalls atomic.Int32
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		brokerCalls.Add(1)
		core.WriteJSON(w, http.StatusOK, map[string]bool{"ok": true})
	}))
	testcleanup.Add(t, broker.Close)
	type dispatch struct {
		handler http.Handler
		token   string
	}
	serving := func(brokerURL string) dispatch {
		handler := testserver.NewCredentialTestHandler(t, brokerURL)
		return dispatch{handler: handler, token: apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token}
	}
	configured := map[string]dispatch{"/api/v1": serving(broker.URL), "/api/v2": serving(broker.URL)}
	unconfigured := serving("")
	code := map[string]any{"code": "ABCD-1234"}
	for _, route := range []struct {
		method, path  string
		body          any
		withoutBroker string
	}{
		{http.MethodPost, "/api/v1/credential-requests/rec1/approve", code, ""},
		{http.MethodPost, "/api/v1/credential-requests/rec1/deny", code, ""},
		{http.MethodPost, "/api/v1/credential-requests/rec1/dismiss", nil, ""},
		{http.MethodPost, "/api/v1/credential-requests/machine-lookup", code, ""},
		{http.MethodGet, "/api/v1/credential-grants?approver=me", nil, ""},
		{http.MethodPost, "/api/v1/credential-grants/grant1/revoke", nil, ""},
		{http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "null"},
		{http.MethodGet, "/api/v1/credentials/capabilities", nil, `{"machine_code_page":false,"dispatch_sign_in":false}`},
		{http.MethodGet, "/api/v2/credential-requests", nil, ""},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "approved"}, ""},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "dismissed"}, ""},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "denied"}, ""},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", map[string]any{"state": "approved"}, ""},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", map[string]any{"state": "dismissed"}, ""},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", map[string]any{"state": "denied"}, ""},
		{http.MethodPost, "/api/v2/machine-login-lookups", code, ""},
		{http.MethodGet, "/api/v2/credential-grants", nil, ""},
		{http.MethodDelete, "/api/v2/credential-grants/grant1", nil, ""},
		{http.MethodGet, "/api/v2/machine-logins", nil, ""},
		{http.MethodDelete, "/api/v2/machine-logins/cred1", nil, ""},
		{http.MethodGet, "/api/v2/me/credential-requests", nil, ""},
		{http.MethodGet, "/api/v2/me/credential-requests?limit=0", nil, ""},
		{http.MethodGet, "/api/v2/me/grants", nil, ""},
		{http.MethodDelete, "/api/v2/me/grants/credential.11111111-1111-4111-8111-111111111111", nil, ""},
		{http.MethodGet, "/api/v2/me/signins", nil, ""},
		{http.MethodDelete, "/api/v2/me/signins/signin1", nil, ""},
		{http.MethodGet, "/api/v2/settings/credential-broker", nil, `{"machine_code_page":false,"dispatch_sign_in":false}`},
	} {
		t.Run(route.method+" "+route.path, func(t *testing.T) {
			logged := apitest.CaptureLog(t)
			separator := "?"
			if strings.Contains(route.path, "?") {
				separator = "&"
			}
			target := route.path + separator + "session=" + apitest.ActingSession
			calls := brokerCalls.Load()
			serves := configured[route.path[:len("/api/v2")]]
			on := apitest.AgentRequest(t, serves.handler, route.method, target, route.body, serves.token)
			if on.Code != http.StatusOK && on.Code != http.StatusNoContent {
				t.Fatalf("with broker: status = %d, want success: %s", on.Code, on.Body.String())
			}
			want := int32(1)
			if route.path == "/api/v2/me/grants" {
				want = int32(len(testserver.V2BrokerCalls["GET /api/v2/me/grants"]))
			}
			if got := brokerCalls.Load() - calls; got != want {
				t.Fatalf("with broker: %d broker calls, want %d", got, want)
			}

			off := apitest.AgentRequest(t, unconfigured.handler, route.method, target, route.body, unconfigured.token)
			if route.withoutBroker == "" {
				want := apitest.RefusalAnswer{Code: "FEATURE_OFF", Error: "agent-secrets is not configured on this Dispatch"}
				if off.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, off) != want {
					t.Fatalf("without broker: status = %d, body = %s, want 404 %+v", off.Code, off.Body.String(), want)
				}
			} else if body := strings.TrimSpace(off.Body.String()); off.Code != http.StatusOK || body != route.withoutBroker {
				t.Fatalf("without broker: status = %d, body = %s, want 200 %s", off.Code, body, route.withoutBroker)
			}

			lines := apitest.AccessLines(t, logged)
			if len(lines) != 2 {
				t.Fatalf("access log = %q, want one line per request", lines)
			}
			for _, line := range lines {
				apitest.Carries(t, line, "caller_kind=session", "caller="+apitest.ActingSession, "credential=token:alice")
			}
		})
	}
}

func TestListCredentialPendingWithAndWithoutABroker(t *testing.T) {
	t.Parallel()
	t.Run("without a broker", func(t *testing.T) {
		handler := testserver.NewCredentialTestHandler(t, "")
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice")
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "null" {
			t.Fatalf("pending list = %d %s, want 200 null", response.Code, response.Body.String())
		}
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=bob", nil, "alice")
		if refused.Code != http.StatusBadRequest || apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, refused).Code != "APPROVER_ME_ONLY" {
			t.Fatalf("approver=bob = %d %s, want 400 APPROVER_ME_ONLY", refused.Code, refused.Body.String())
		}
		agent := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "agent-token")
		if agent.Code != http.StatusForbidden {
			t.Fatalf("agent bearer = %d %s, want 403", agent.Code, agent.Body.String())
		}
	})
	t.Run("with a broker", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		rig.BodyByRoute["GET /v1/pending"] = `{"pending":[]}`
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, "alice")
		if response.Code != http.StatusOK || response.Body.String() != `{"pending":[]}` {
			t.Fatalf("pending list = %d %s, want the broker's 200 body verbatim", response.Code, response.Body.String())
		}
		if rig.Calls != 1 {
			t.Fatalf("broker was called %d times, want 1", rig.Calls)
		}
	})
	t.Run("without a broker, on /api/v2", func(t *testing.T) {
		handler := testserver.NewCredentialTestHandler(t, "")
		for _, path := range []string{"/api/v2/credential-requests", "/api/v2/me/credential-requests", "/api/v2/me/credential-requests?limit=0"} {
			apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice"),
				http.StatusNotFound, "FEATURE_OFF")
			apitest.RequireRefused(t, apitest.AgentRequest(t, handler, http.MethodGet, path, nil, "agent-token"),
				http.StatusForbidden, apicode.OAuthScopeRequired.Name())
		}
	})
	t.Run("with a broker, on /api/v2", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		rig.BodyByRoute["GET /v1/pending"] = `{"pending":[]}`
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-requests", nil, "alice")
		page := apitest.DecodeBody[core.PageForTest[cipherwire.PendingEntry]](t, response)
		if response.Code != http.StatusOK || page.Items == nil || len(page.Items) != 0 || page.Total != 0 {
			t.Fatalf("request list = %d %s, want 200 with no item", response.Code, response.Body.String())
		}
		if rig.Calls != 1 {
			t.Fatalf("broker was called %d times, want 1", rig.Calls)
		}
	})
}

func TestCredentialRouteForwardsBrokerSuccessBodyAndAuth(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, brokerRoute, dispatchPath, body string
	}{
		{
			"the pending list", "GET /v1/pending", "/api/v2/credential-requests",
			`{"pending":[{"record_id":"rec1","kind":"agent_secret","approve_url":"https://secrets.example.com/approve/rec1"}]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := apitest.NewFakeBrokerRig(t)
			rig.BodyByRoute[tc.brokerRoute] = tc.body
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

			response := apitest.DispatchRequest(t, handler, http.MethodGet, tc.dispatchPath, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
			}
			var sent cipherwire.PendingResponse
			if err := json.Unmarshal([]byte(tc.body), &sent); err != nil {
				t.Fatalf("read the broker's body: %v", err)
			}
			if page := apitest.DecodeBody[core.PageForTest[cipherwire.PendingEntry]](t, response); page.Total != len(sent.Pending) || !reflect.DeepEqual(page.Items, sent.Pending) {
				t.Fatalf("body = %s, want the broker's requests as items", response.Body.String())
			}
			if rig.LastAuth != "Bearer "+apitest.CredentialTestAccountToken {
				t.Fatalf("broker saw Authorization = %q, want Dispatch's own ServiceAccount token", rig.LastAuth)
			}
		})
	}
}

func TestCredentialRouteRelaysBrokerRefusalWithFixedMessage(t *testing.T) {
	t.Parallel()
	const brokerWords = "decide it at https://secrets.example.com/approve/rec1"
	refusal := `{"code":"DECIDE_ON_BROKER_PAGE","error":"` + brokerWords + `","approve_url":"https://secrets.example.com/approve/rec1"}`
	type answer struct {
		Code       string `json:"code"`
		Error      string `json:"error"`
		ApproveURL string `json:"approve_url"`
	}
	want := answer{
		Code:       "DECIDE_ON_BROKER_PAGE",
		Error:      "a secret request is decided only on the secrets broker's own page, not through Dispatch",
		ApproveURL: "https://secrets.example.com/approve/rec1",
	}
	for action, state := range map[string]string{"approve": "approved", "deny": "denied"} {
		t.Run(action, func(t *testing.T) {
			rig := apitest.NewFakeBrokerRig(t)
			rig.StatusByRoute["POST /v1/credential-requests/rec1/"+action] = http.StatusForbidden
			rig.BodyByRoute["POST /v1/credential-requests/rec1/"+action] = refusal
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

			response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/credential-requests/rec1/state",
				map[string]any{"state": state}, "alice")
			if response.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403: %s", response.Code, response.Body.String())
			}
			if got := apitest.DecodeBody[answer](t, response); got != want {
				t.Fatalf("body = %s, want %+v", response.Body.String(), want)
			}
			if strings.Contains(response.Body.String(), brokerWords) {
				t.Fatalf("body = %s, holds the broker's words", response.Body.String())
			}
		})
	}
}

func TestACredentialRouteRelaysTheBrokersRetryAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, retryAfter string }{
		{"the broker's 503 asking 5 s", "5"},
		{"the broker's 503 asking 90 s", "90"},
	} {
		t.Run(row.name, func(t *testing.T) {
			outage := cipherfake.KeySetOutage(row.retryAfter)
			rig := apitest.NewFakeBrokerRig(t)
			const route = "GET /v1/pending"
			rig.StatusByRoute[route] = outage.Status
			rig.BodyByRoute[route] = outage.Body
			rig.HeaderByRoute[route] = http.Header{"Content-Type": {outage.ContentType}, "Retry-After": {outage.RetryAfter}}
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

			response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-requests", nil, "alice")
			answered := apitest.DecodeBody[map[string]any](t, response)
			fixed := brokercall.FixedMessages[apicode.IssuerUnavailable]
			want := map[string]any{
				"type": dispatchwire.ProblemType(apicode.IssuerUnavailable.Name()), "title": apicode.IssuerUnavailable.Title(), "status": float64(http.StatusServiceUnavailable),
				"detail": fixed, "code": apicode.IssuerUnavailable.Name(), "error": fixed,
			}
			if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != row.retryAfter || !maps.Equal(answered, want) {
				t.Fatalf("the pending list = %d, Retry-After %q, %s; want the broker's 503 with Retry-After %s and %v",
					response.Code, response.Header().Get("Retry-After"), response.Body.String(), row.retryAfter, want)
			}
		})
	}
}

func TestCredentialRouteRelaysRequestBodyVerbatim(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/machine-login-lookups",
		map[string]any{"code": "ABCD-1234"}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if rig.LastBody != `{"code":"ABCD-1234"}` {
		t.Fatalf("broker saw body %q, want the request body byte-identical", rig.LastBody)
	}
}

func TestALookupThatTheBrokerWouldRefuseGetsItsCodeAndAsksItNothing(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
	for body, want := range map[string]struct {
		status int
		sent   string
	}{
		`{"code":"ABCD-1234"}`:         {http.StatusOK, `{"code":"ABCD-1234"}`},
		``:                             {http.StatusBadRequest, ""},
		`{"code":`:                     {http.StatusBadRequest, ""},
		`{"machine_code":"ABCD-1234"}`: {http.StatusBadRequest, ""},
		`{"code":"ABCD-1234"} {"code":"WXYZ-5678"}`:    {http.StatusBadRequest, ""},
		`{"code":"ABCD-1234"} and what comes after it`: {http.StatusBadRequest, ""},
	} {
		rig.LastBody = ""
		request := apitest.NewDispatchRequest(t, http.MethodPost, "/api/v1/credential-requests/machine-lookup", map[string]any{}, "alice")
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader(body)), int64(len(body))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != want.status || rig.LastBody != want.sent {
			t.Errorf("the lookup %q = %d %s, and the broker saw %q; want %d and %q", body, response.Code, response.Body.String(), rig.LastBody, want.status, want.sent)
			continue
		}
		if want.status == http.StatusOK {
			continue
		}
		if code := apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code; code != apicode.InvalidLookup.Name() {
			t.Errorf("the lookup %q is refused as %s, want the broker's %s", body, code, apicode.InvalidLookup.Name())
		}
	}
}

func TestEachBrokerCallOfTheCredentialRoutesCarriesTheBrowserHeaderForTheBrowserAlone(t *testing.T) {
	t.Parallel()
	broker, rig := testserver.NewCredentialRelayRig(t, nil)
	id := strings.Repeat("a", 64)
	broker.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"` + id + `","state":"pending"}`
	personal := testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.ScopePerson, model.ScopeApprove)
	caller := testserver.NewBrokerCaller(t)
	const proxyToken = "proxy-approve-token"
	rig.Broker.Says(proxyToken, apitest.ApproveOnlyAnswer(caller.Jkt))
	for _, action := range []string{"approve", "deny"} {
		for _, row := range apitest.MachineCredentialRelays(id, "ABCD-2345", action) {
			for _, kind := range []string{"browser", "personal token", "approve-only token", "personal token with a client header", "approve-only token with a client header"} {
				t.Run(kind+" "+row.Method+" "+row.Path+" ("+action+")", func(t *testing.T) {
					var request *http.Request
					switch {
					case strings.HasPrefix(kind, "personal token"):
						request = apitest.BrokerRequest(t, row.Method, row.Path, row.Body, "Bearer "+personal, "")
					case strings.HasPrefix(kind, "approve-only token"):
						request = caller.Presenting(t, row.Method, row.Path, proxyToken, row.Body)
					default:
						request = apitest.WithPerson(apitest.BrokerRequest(t, row.Method, row.Path, row.Body, "", ""), apitest.BrokerTestPerson)
					}
					if strings.Contains(kind, "client header") {
						request.Header.Set(strings.ToLower(cipherwire.HeaderApproverBrowser), "true")
					}
					before := broker.Calls
					response := rig.Serve(request)
					if response.Code != http.StatusOK {
						t.Fatalf("Dispatch = %d %s, want 200", response.Code, response.Body.String())
					}
					relays := broker.RelaysSince(before)
					if len(relays) != len(row.Relays) {
						t.Fatalf("broker saw %d relays, want %v", len(relays), row.Relays)
					}
					for i, relay := range relays {
						values := relay.Headers.Values(cipherwire.HeaderApproverBrowser)
						if relay.Route != row.Relays[i] {
							t.Errorf("relay %d reached %s, want %s", i, relay.Route, row.Relays[i])
						}
						if kind == "browser" && (len(values) != 1 || values[0] != "true") {
							t.Errorf("relay %d to %s saw browser header %q, want [true]", i, relay.Route, values)
						} else if kind != "browser" && len(values) != 0 {
							t.Errorf("relay %d to %s saw browser header %q for a token, want no header", i, relay.Route, values)
						}
					}
				})
			}
		}
	}
}

func TestALimitedMemberApprovesNoMachineLoginWithAnyCredential(t *testing.T) {
	t.Parallel()
	const guest, project = "guest@outside.example", "OPEN"
	broker, rig := testserver.NewCredentialRelayRig(t, nil)
	id := strings.Repeat("a", 64)
	broker.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"` + id + `","state":"pending"}`
	apitest.RequireTaken(t, "create "+project, rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
	byBearer := func(token string) apitest.Sender {
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(apitest.BrokerRequest(t, method, path, body, "Bearer "+token, ""))
		}
	}
	caller := testserver.NewBrokerCaller(t)
	byBroker := func(token string, answer ciphertoken.Introspection) apitest.Sender {
		answer.Person = guest
		rig.Broker.Says(token, answer)
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.Serve(caller.Presenting(t, method, path, token, body))
		}
	}
	atBrowser := func(method, path string, body any) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), guest))
	}
	credentials := map[string]apitest.Sender{
		"the browser":           atBrowser,
		"a personal token":      byBearer(testserver.PersonalTokenOwnedBy(t, rig.Database, guest, model.ScopePerson, model.ScopeApprove)),
		"an approve-only token": byBroker("approve-only", apitest.ApproveOnlyAnswer(caller.Jkt)),
	}
	approve := func(whose string, wantStatus int, wantCode string, relays func(whole []string) []string) {
		t.Helper()
		for name, send := range credentials {
			for _, row := range apitest.MachineCredentialRelays(id, "ABCD-2345", "approve") {
				if !strings.Contains(row.Path, id) || strings.HasSuffix(row.Path, "/deny") {
					continue
				}
				before := broker.Calls
				response := send(row.Method, row.Path, row.Body)
				var relayed []string
				for _, relay := range broker.RelaysSince(before) {
					relayed = append(relayed, relay.Route)
				}
				if response.Code != wantStatus || !strings.Contains(response.Body.String(), wantCode) || !slices.Equal(relayed, relays(row.Relays)) {
					t.Errorf("%s %s with %s of %s = %d %s, and the broker was asked %q; want %d %s and %q",
						row.Method, row.Path, name, whose, response.Code, response.Body.String(), relayed, wantStatus, wantCode, relays(row.Relays))
				}
			}
		}
	}
	approve("a full member", http.StatusOK, "", func(whole []string) []string { return whole })

	testserver.SeedMember(t, rig.Database, rig.Deps, guest, "restricted", project)
	minted := atBrowser(http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "approves", "scopes": []string{model.ScopePerson, model.ScopeApprove}, "projects": []string{project}})
	apitest.RequireTaken(t, "a limited member makes a token that holds approve", minted, http.StatusCreated)
	credentials["a token that they made as a limited member"] = byBearer(apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token)
	approve("a limited member", http.StatusForbidden, apicode.RestrictedMember.V1Name(), func([]string) []string { return nil })
}

func TestTheBrowserHeaderLeavesAnOlderBrokersDecisionsWorking(t *testing.T) {
	t.Parallel()
	const invalidLookup, invalidDecision = "INVALID_LOOKUP", "INVALID_DECISION"
	id := strings.Repeat("b", 64)
	type oldDecision struct {
		Approver string    `json:"approver"`
		Code     *string   `json:"code"`
		Scopes   *[]string `json:"scopes"`
	}
	for _, dispatchSignIn := range []bool{false, true} {
		name := "machine login"
		if dispatchSignIn {
			name = "Dispatch sign-in"
		}
		t.Run(name, func(t *testing.T) {
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				lookup := r.URL.Path == "/v1/machine-logins/lookup"
				var input any = &oldDecision{}
				code := invalidDecision
				if lookup {
					input, code = &cipherwire.MachineLookupRequest{}, invalidLookup
				}
				decoder := json.NewDecoder(r.Body)
				decoder.DisallowUnknownFields()
				if err := decoder.Decode(input); err != nil {
					core.WriteJSON(w, http.StatusBadRequest, map[string]string{"code": code})
					return
				}
				if r.Header.Get(cipherwire.HeaderApproverBrowser) != "true" {
					t.Error("the legacy broker saw no browser header")
				}
				answer := map[string]any{"record_id": id, "kind": "launcher_credential", "state": "pending"}
				if dispatchSignIn {
					answer["dispatch_scopes"] = []string{"person"}
				}
				core.WriteJSON(w, http.StatusOK, answer)
			}))
			testcleanup.Add(t, broker.Close)
			handler := testserver.NewCredentialTestHandler(t, broker.URL)
			for _, row := range apitest.MachineCredentialRelays(id, "ABCD-2345", "deny") {
				body := row.Body
				if dispatchSignIn && strings.HasSuffix(row.Path, "/approve") {
					body = map[string]any{"code": "ABCD-2345", "scopes": []string{"person"}}
				}
				response := apitest.DispatchRequest(t, handler, row.Method, row.Path, body, "alice")
				if response.Code != http.StatusOK {
					t.Errorf("%s %s = %d %s, want 200 from the strict broker", row.Method, row.Path, response.Code, response.Body.String())
				}
			}
			for path, code := range map[string]string{
				"/v1/machine-logins/lookup":                  invalidLookup,
				"/v1/credential-requests/" + id + "/approve": invalidDecision,
				"/v1/credential-requests/" + id + "/deny":    invalidDecision,
			} {
				body := bytes.NewBufferString(`{"code":"ABCD-2345","approver_browser":true}`)
				resp, err := broker.Client().Post(broker.URL+path, "application/json", body)
				if err != nil {
					t.Fatal(err)
				}
				var refusal apitest.RefusalAnswer
				err = json.NewDecoder(resp.Body).Decode(&refusal)
				resp.Body.Close()
				if err != nil || resp.StatusCode != http.StatusBadRequest || refusal.Code != code {
					t.Errorf("%s with an extra body member = %d %+v (%v), want 400 %s", path, resp.StatusCode, refusal, err, code)
				}
			}
		})
	}
}

func TestTheSignInListsPassApproveThrough(t *testing.T) {
	t.Parallel()
	broker := apitest.NewFakeBrokerRig(t)
	broker.BodyByRoute["GET /v1/person-signins"] = `{"signins":[{"signin_id":"confirmed","approve":true},{"signin_id":"ordinary","approve":false}]}`
	handler := testserver.NewCredentialTestHandler(t, broker.Server.URL)
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/signins", nil, "alice")
	got := apitest.DecodeBody[struct {
		Items []struct {
			ID      string `json:"signin_id"`
			Approve *bool  `json:"approve"`
		} `json:"items"`
	}](t, response).Items
	if response.Code != http.StatusOK || len(got) != 2 ||
		got[0].ID != "confirmed" || got[0].Approve == nil || !*got[0].Approve ||
		got[1].ID != "ordinary" || got[1].Approve == nil || *got[1].Approve {
		t.Fatalf("the sign-ins = %d %s, want both with their respective approve values", response.Code, response.Body.String())
	}
}

// If this test fails because it is brittle, delete it.
func TestDecisionsNameTheCallerNeverTheBrowsersApprover(t *testing.T) {
	t.Parallel()
	browserBody := map[string]any{"approver": "bob", "code": "ABCD-1234", "assertion": map[string]string{"id": "x"}}
	browserScopes := map[string]any{"approver": "bob", "code": "ABCD-1234", "scopes": []string{"person"}, "assertion": map[string]string{"id": "x"}}
	typed := map[string]any{"code": "ABCD-1234"}
	typedScopes := map[string]any{"code": "ABCD-1234", "scopes": []string{"person"}}
	const (
		grantRevoke = "POST /v1/grants/grant1/revoke-by-approver"
		loginRevoke = "POST /v1/launcher-credentials/cred1/revoke-by-approver"
	)
	decision := func(verb string) string { return "POST /v1/credential-requests/rec1/" + verb }
	deciding := func(state string, body map[string]any) map[string]any {
		decided := maps.Clone(body)
		decided["state"] = state
		return decided
	}
	for _, tc := range []struct {
		method, path string
		body         any
		brokerRoute  string
		wantBody     string
	}{
		{http.MethodPost, "/api/v1/credential-requests/rec1/approve", browserBody, decision("approve"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPost, "/api/v1/credential-requests/rec1/approve", browserScopes, decision("approve"), `{"approver":"alice","code":"ABCD-1234","scopes":["person"]}`},
		{http.MethodPost, "/api/v1/credential-requests/rec1/deny", browserBody, decision("deny"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPost, "/api/v1/credential-requests/rec1/deny", browserScopes, decision("deny"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPost, "/api/v1/credential-requests/rec1/approve", nil, decision("approve"), `{"approver":"alice"}`},
		{http.MethodPost, "/api/v1/credential-requests/rec1/dismiss", browserBody, decision("dismiss"), `{"approver":"alice"}`},
		{http.MethodPost, "/api/v1/credential-requests/rec1/dismiss", nil, decision("dismiss"), `{"approver":"alice"}`},
		{http.MethodPost, "/api/v1/credential-grants/grant1/revoke", browserBody, grantRevoke, `{"approver":"alice"}`},
		{http.MethodDelete, "/api/v2/machine-logins/cred1", browserBody, loginRevoke, `{"approver":"alice"}`},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", deciding("approved", browserBody), decision("approve"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", deciding("approved", browserScopes), decision("approve"), `{"approver":"alice","code":"ABCD-1234","scopes":["person"]}`},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", deciding("denied", browserBody), decision("deny"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "approved"}, decision("approve"), `{"approver":"alice"}`},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", deciding("dismissed", browserBody), decision("dismiss"), `{"approver":"alice"}`},
		{http.MethodPut, "/api/v2/credential-requests/rec1/state", map[string]any{"state": "dismissed"}, decision("dismiss"), `{"approver":"alice"}`},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", deciding("approved", typed), decision("approve"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", deciding("approved", typedScopes), decision("approve"), `{"approver":"alice","code":"ABCD-1234","scopes":["person"]}`},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", deciding("denied", typed), decision("deny"), `{"approver":"alice","code":"ABCD-1234"}`},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", map[string]any{"state": "approved"}, decision("approve"), `{"approver":"alice"}`},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", deciding("dismissed", typed), decision("dismiss"), `{"approver":"alice"}`},
		{http.MethodPatch, "/api/v2/me/credential-requests/rec1", map[string]any{"state": "dismissed"}, decision("dismiss"), `{"approver":"alice"}`},
		{http.MethodDelete, "/api/v2/credential-grants/grant1", browserBody, grantRevoke, `{"approver":"alice"}`},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rig := apitest.NewFakeBrokerRig(t)
			rig.BodyByRoute["POST /v1/machine-logins/lookup"] = `{"record_id":"rec1","state":"pending"}`
			handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
			response := apitest.DispatchRequest(t, handler, tc.method, tc.path, tc.body, "Alice")
			if response.Code != http.StatusOK && response.Code != http.StatusNoContent {
				t.Fatalf("status = %d: %s", response.Code, response.Body.String())
			}
			var bodies []string
			for _, relay := range rig.RelaysSince(0) {
				if relay.Route == tc.brokerRoute {
					bodies = append(bodies, relay.Body)
				}
			}
			if !slices.Equal(bodies, []string{tc.wantBody}) {
				t.Fatalf("broker saw at %s the bodies %q, want %s alone", tc.brokerRoute, bodies, tc.wantBody)
			}
		})
	}
}

func TestAV2DecisionSendsTheBrokerScopesForAnApprovalAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body, wantBody string
		wantStatus           int
	}{
		{"an approval that names scopes", `{"state":"approved","scopes":["person","approve"]}`, `{"approver":"alice","scopes":["person","approve"]}`, http.StatusOK},
		{"an approval of no scope", `{"state":"approved","scopes":[]}`, `{"approver":"alice","scopes":[]}`, http.StatusOK},
		{"an approval with null scopes", `{"state":"approved","scopes":null}`, `{"approver":"alice"}`, http.StatusOK},
		{"a denial with null scopes", `{"state":"denied","scopes":null}`, `{"approver":"alice"}`, http.StatusOK},
		{"a denial that names scopes", `{"state":"denied","scopes":["person"]}`, "", http.StatusBadRequest},
		{"a denial with an empty list", `{"state":"denied","scopes":[]}`, "", http.StatusBadRequest},
		{"a dismissal that names scopes", `{"state":"dismissed","scopes":["person"]}`, "", http.StatusBadRequest},
		{"an approval whose scopes are no list", `{"state":"approved","scopes":"person"}`, "", http.StatusBadRequest},
	} {
		for _, address := range []struct{ method, path string }{
			{http.MethodPut, "/api/v2/credential-requests/rec1/state"},
			{http.MethodPatch, "/api/v2/me/credential-requests/rec1"},
		} {
			t.Run(address.method+" "+tc.name, func(t *testing.T) {
				rig := apitest.NewFakeBrokerRig(t)
				handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
				response := apitest.DispatchRequest(t, handler, address.method, address.path, json.RawMessage(tc.body), "Alice")
				if response.Code != tc.wantStatus || rig.LastBody != tc.wantBody {
					t.Fatalf("%s %s answered %d %s and sent the broker %q, want %d and %q",
						address.method, tc.body, response.Code, response.Body.String(), rig.LastBody, tc.wantStatus, tc.wantBody)
				}
				if tc.wantBody == "" && rig.Calls != 0 {
					t.Fatalf("%s %s was refused after %d broker calls, want none", address.method, tc.body, rig.Calls)
				}
			})
		}
	}
}

func TestCredentialRouteTransportFailureIsAgentSecretsUnavailable(t *testing.T) {
	t.Parallel()
	handler := testserver.NewCredentialTestHandler(t, "http://"+testport.Refused(t))

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-grants", nil, "alice")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if body.Code != "AGENT_SECRETS_UNAVAILABLE" {
		t.Fatalf("code = %q, want AGENT_SECRETS_UNAVAILABLE", body.Code)
	}
}

func TestARevokeThatTheBrokersAddressRedirectsIsNotReportedAsDone(t *testing.T) {
	t.Parallel()
	const revoke = "POST /v1/launcher-credentials/cred1/revoke-by-approver"
	elsewhere, broker := apitest.NewFakeBrokerRig(t), apitest.NewFakeBrokerRig(t)
	broker.HeaderByRoute[revoke] = http.Header{"Location": {elsewhere.Server.URL}}
	handler := testserver.NewCredentialTestHandler(t, broker.Server.URL)
	for _, status := range []int{http.StatusFound, http.StatusTemporaryRedirect} {
		broker.StatusByRoute[revoke] = status
		before := len(elsewhere.RelaysSince(0))
		response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/machine-logins/cred1", nil, "alice")
		if response.Code < http.StatusMultipleChoices {
			t.Errorf("the delete answers %d %s after the broker's address sent a %d, want no success", response.Code, response.Body, status)
		}
		for _, relay := range elsewhere.RelaysSince(before) {
			t.Errorf("a %d took %s with Authorization %q to another address", status, relay.Route, relay.Headers.Get("Authorization"))
		}
	}
}

// If this test fails because it is brittle, delete it.
// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestCredentialRouteWithAnUnreadableAccountTokenNamesDispatchsOwnCredential(t *testing.T) {
	rig := apitest.NewFakeBrokerRig(t)
	const pasted = "madeUpAccountToken0123456789abcdef"
	missing := filepath.Join(t.TempDir(), pasted)
	handler := testserver.NewCredentialTestHandlerReading(t, rig.Server.URL, missing)
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	testcleanup.Add(t, accesslog.SetOutput(logs))

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-grants", nil, "alice")
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500: %s", response.Code, response.Body.String())
	}
	body := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if body.Code != "AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE" {
		t.Fatalf("code = %q, want AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE", body.Code)
	}
	if rig.LastAuth != "" {
		t.Fatalf("the broker was called with Authorization %q, want no call at all", rig.LastAuth)
	}
	var lines []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if len(accesslogtest.Lines(line)) == 0 {
			lines = append(lines, line)
		}
	}
	if len(lines) != 1 || !strings.Contains(lines[0], "level=ERROR") || !strings.Contains(lines[0], "setting=DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE") ||
		!strings.Contains(lines[0], `reason="it does not exist"`) || strings.Contains(logs.String(), pasted[:10]) {
		t.Fatalf("logged %q, want one ERROR line naming the setting and why, and no part of the path, beside the access line", logs.String())
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAMetadataReadWhoseRedirectFailsLogsItsFieldsAndNotTheBrokersAddress(t *testing.T) {
	const metadata, told = "GET /.well-known/oauth-authorization-server", "told-by-the-broker-not-a-secret"
	for name, redirect := range map[string]struct{ address, failure string }{
		"a readable address":    {"http://" + testport.Refused(t) + "/?key=" + told, "*ciphercontrol.RefusedError"},
		"an unreadable address": {"http://[" + told, "*url.Error"},
	} {
		rig := apitest.NewFakeBrokerRig(t)
		rig.StatusByRoute[metadata] = http.StatusTemporaryRedirect
		rig.HeaderByRoute[metadata] = http.Header{"Location": {redirect.address}}
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		logs := &storetest.LockedLog{}
		logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/credential-broker", nil, "alice")
		if want := `{"machine_code_page":true,"dispatch_sign_in":false}`; response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != want {
			t.Errorf("%s: %d %s, want those of an unread broker, %s", name, response.Code, response.Body, want)
		}
		out := logs.String()
		if strings.Count(out, "authorization server metadata could not be read") != 1 || !strings.Contains(out, redirect.failure) {
			t.Errorf("%s: logged, want one line that names the failed call's error types:\n%s", name, out)
		}
		if strings.Contains(out, told) {
			t.Errorf("%s: the log holds the address the broker sent:\n%s", name, out)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestListCredentialPendingResolvesApproverMeToCallerCanonicalLogin(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-requests", nil, "Alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if want := "approver=alice&state=pending&state=expired"; rig.LastQuery != want {
		t.Fatalf("broker saw query %q, want %s", rig.LastQuery, want)
	}
}

func TestListCredentialGrantsResolvesApproverMeToCallerCanonicalLogin(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-grants", nil, "Alice")
	if response.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", response.Code, response.Body.String())
	}
	if rig.LastQuery != "approver=alice" {
		t.Fatalf("broker saw query %q, want approver=alice", rig.LastQuery)
	}
}

func TestApproverLiteralOtherValueIsRejectedBeforeReachingTheBroker(t *testing.T) {
	t.Parallel()
	rig := apitest.NewFakeBrokerRig(t)
	handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)

	for target, code := range map[string]string{
		"/api/v1/credential-requests?approver=bob":    "APPROVER_ME_ONLY",
		"/api/v2/credential-requests?approver=bob":    apicode.QueryKeyUnknown.Name(),
		"/api/v2/credential-requests?approver=me":     apicode.QueryKeyUnknown.Name(),
		"/api/v2/credential-requests?state=pending":   apicode.QueryKeyUnknown.Name(),
		"/api/v2/me/credential-requests?approver=bob": apicode.QueryKeyUnknown.Name(),
		"/api/v2/me/credential-requests?offset=0":     apicode.QueryKeyUnknown.Name(),
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), http.StatusBadRequest, code)
		if rig.Calls != 0 {
			t.Fatalf("GET %s: broker was called %d times, want 0: an approver or a state the browser names must never reach it", target, rig.Calls)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestSignInRoutesNameTheCallerNeverTheBrowser(t *testing.T) {
	t.Parallel()
	t.Run("the list asks for the caller's own sign-ins", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/signins", nil, "Alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body.String())
		}
		if rig.LastQuery != "person=alice" {
			t.Fatalf("broker saw query %q, want person=alice", rig.LastQuery)
		}
	})
	t.Run("the revoke names the caller whatever the browser sends", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/signins/signin1",
			map[string]any{"person": "bob"}, "Alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d: %s", response.Code, response.Body.String())
		}
		if rig.LastBody != `{"person":"alice"}` {
			t.Fatalf(`broker saw body %s, want {"person":"alice"}`, rig.LastBody)
		}
	})
}

func TestOnePersonReachesNoneOfAnothersSignIns(t *testing.T) {
	t.Parallel()
	signIns := map[string]string{"signin-alice": "alice", "signin-bob": "bob"}
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/v1/person-signins" {
			rows := ""
			for id, owner := range signIns {
				if owner == r.URL.Query().Get("person") {
					rows = `{"signin_id":"` + id + `","machine":"fleet","thumbprint":"abc",` +
						`"created_at":"2026-11-01T00:00:00Z","last_used_at":"2026-11-02T00:00:00Z"}`
				}
			}
			_, _ = w.Write([]byte(`{"signins":[` + rows + `]}`))
			return
		}
		id, under := strings.CutPrefix(r.URL.Path, "/v1/person-signins/")
		id, revokes := strings.CutSuffix(id, "/revoke")
		if r.Method != http.MethodPost || !under || !revokes {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no such route"}`))
			return
		}
		var body struct {
			Person string `json:"person"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if signIns[id] != body.Person {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no sign-in of that person has that id"}`))
			return
		}
		delete(signIns, id)
		_, _ = w.Write([]byte(`{"state":"revoked","tokens_ended":1}`))
	}))
	testcleanup.Add(t, broker.Close)
	handler := testserver.NewCredentialTestHandler(t, broker.URL)

	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/signins", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("alice's list: status = %d: %s", listed.Code, listed.Body.String())
	}
	if body := listed.Body.String(); !strings.Contains(body, "signin-alice") || strings.Contains(body, "signin-bob") {
		t.Fatalf("alice's list = %s, want hers alone", body)
	}

	refused := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/signins/signin-bob", nil, "alice")
	if refused.Code != http.StatusNotFound {
		t.Fatalf("alice revoking bob's sign-in: status = %d, want 404: %s", refused.Code, refused.Body.String())
	}
	if signIns["signin-bob"] != "bob" {
		t.Fatalf("bob's sign-in was revoked by alice")
	}

	own := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/signins/signin-alice", nil, "alice")
	if own.Code != http.StatusOK {
		t.Fatalf("alice revoking her own sign-in: status = %d: %s", own.Code, own.Body.String())
	}
	if _, still := signIns["signin-alice"]; still {
		t.Fatalf("alice's own revoke did not reach the broker")
	}
}

func TestCredentialCapabilitiesFollowTheBrokersMetadata(t *testing.T) {
	t.Parallel()
	const metadata = "GET /.well-known/oauth-authorization-server"
	type answer struct {
		MachineCodePage bool `json:"machine_code_page"`
		DispatchSignIn  bool `json:"dispatch_sign_in"`
	}
	ask := func(t *testing.T, handler http.Handler) answer {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/settings/credential-broker", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200: %s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[answer](t, response)
	}

	t.Run("the broker serves the device grant and the Dispatch sign-in", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		rig.BodyByRoute[metadata] = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine","dispatch"]}`
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		if got := ask(t, handler); got != (answer{MachineCodePage: true, DispatchSignIn: true}) {
			t.Fatalf("capabilities = %+v, want both: the metadata names the device code and the scope dispatch", got)
		}
		if got := ask(t, handler); !got.MachineCodePage || rig.Calls != 1 {
			t.Fatalf("the broker was read %d times for two asks, want 1: the read is cached", rig.Calls)
		}
	})
	t.Run("the broker serves the device grant and no Dispatch sign-in", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		rig.BodyByRoute[metadata] = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:device_code"],"scopes_supported":["machine"]}`
		if got := ask(t, testserver.NewCredentialTestHandler(t, rig.Server.URL)); got != (answer{MachineCodePage: true}) {
			t.Fatalf("capabilities = %+v, want the machine code page and no Dispatch sign-in: the metadata names no scope dispatch", got)
		}
	})
	t.Run("the broker serves no device grant", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		rig.BodyByRoute[metadata] = `{"grant_types_supported":["refresh_token","urn:ietf:params:oauth:grant-type:token-exchange"]}`
		if got := ask(t, testserver.NewCredentialTestHandler(t, rig.Server.URL)); got != (answer{}) {
			t.Fatalf("capabilities = %+v, want neither: the metadata names no device code", got)
		}
	})
	t.Run("no broker at all", func(t *testing.T) {
		if got := ask(t, testserver.NewCredentialTestHandler(t, "")); got != (answer{}) {
			t.Fatalf("capabilities = %+v, want neither: no broker prints a code for anyone to type", got)
		}
	})
	t.Run("the broker cannot be read", func(t *testing.T) {
		if got := ask(t, testserver.NewCredentialTestHandler(t, "http://"+testport.Refused(t))); got != (answer{MachineCodePage: true}) {
			t.Fatalf("capabilities = %+v, want the page kept and no sign-in offered: a page that vanishes on one failed read is worse than one that lingers", got)
		}
	})
	t.Run("a bearer is refused as every credential page is", func(t *testing.T) {
		rig := apitest.NewFakeBrokerRig(t)
		handler := testserver.NewCredentialTestHandler(t, rig.Server.URL)
		response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/settings/credential-broker", nil, "agent-token")
		if response.Code != http.StatusForbidden {
			t.Fatalf("agent bearer = %d %s, want 403", response.Code, response.Body.String())
		}
	})
}

func TestTheGrantsListAnswersFeatureOffWithNoBroker(t *testing.T) {
	t.Parallel()
	handler := testserver.NewCredentialTestHandler(t, "")
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/credential-grants", map[string]any{}, "alice")
	answer := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if response.Code != http.StatusNotFound || answer.Code != "FEATURE_OFF" {
		t.Fatalf("GET /api/v2/credential-grants with no broker: status=%d body=%s, want 404 FEATURE_OFF", response.Code, response.Body.String())
	}
}
