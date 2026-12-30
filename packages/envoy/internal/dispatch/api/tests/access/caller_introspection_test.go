//go:build testhooks

package access_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	introspectionCheck = "POST /api/v2/me/capability-checks"
)

func TestCallerIntrospectionAdmissionAndInventory(t *testing.T) {
	t.Parallel()
	table := testserver.ReadOnlyTable()
	var mounted []string
	for _, route := range table {
		if route.CallerIntrospection {
			mounted = append(mounted, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(mounted)
	if want := []string{"GET /api/v2/me/invocations/{id}", "GET /api/v2/openapi"}; !slices.Equal(mounted, want) {
		t.Fatalf("mounted caller-introspection inventory = %v, want %v", mounted, want)
	}
	future := futureIntrospectionRoutes()

	t.Run("fourth-route", func(t *testing.T) {
		getIssues := introspectionRoute(t, table, "GET /api/v2/issues")
		postIssues := introspectionRoute(t, table, "POST /api/v2/issues")
		deletion := api.MountRowForTest(core.RouteRowForTest{Method: http.MethodDelete, Pattern: "/openapi", Versions: core.OnlyV2ForTest})[0]
		bothVersions := core.ApiRouteRouteRowForTest(&future[1])
		bothVersions.Versions = 0
		bothVersions.Pattern = strings.TrimPrefix(bothVersions.Pattern, "/api/v2")
		credentialRoute := future[0]
		credentialRoute.CreatesCredential = true
		credentialStates := future[0]
		credentialStates.CreatesCredentialStates = []string{"approved"}
		for _, route := range []core.ApiRouteForTest{getIssues, postIssues, deletion, api.MountRowForTest(bothVersions)[0], credentialRoute, credentialStates} {
			route.CallerIntrospection = true
			name := route.Method + " " + route.Pattern
			faults := api.ReadClassRefusalsForTest([]core.ApiRouteForTest{route})
			if !slices.ContainsFunc(faults, func(fault string) bool { return strings.HasPrefix(fault, name+":") }) {
				t.Errorf("%s: marked row with credential creation=%t or states=%v: wanted a route refusal, got %v", name, route.CreatesCredential, route.CreatesCredentialStates, faults)
			}
		}
	})

	t.Run("future-routes", func(t *testing.T) {
		if faults := api.ReadClassRefusalsForTest(future); len(faults) != 0 {
			t.Fatalf("the two future introspection routes were refused: %v", faults)
		}
		post := future[0]
		post.Read = core.ReadNoHistoryForTest
		if faults := api.ReadClassRefusalsForTest([]core.ApiRouteForTest{post}); len(faults) != 1 || !strings.HasPrefix(faults[0], introspectionCheck+":") {
			t.Errorf("a marked POST stating a read class must be refused by name, got %v", faults)
		}
	})

	t.Run("admission", func(t *testing.T) {
		driveCallerIntrospectionAdmission(t, []core.ApiRouteForTest{
			introspectionRoute(t, table, apitest.IntrospectionDocument),
			future[0],
			introspectionRoute(t, table, apitest.IntrospectionInvocation),
		})
	})

	t.Run("mounted-document", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		const token = "document-deploys-only"
		rig.Broker.Says(token, apitest.DeploysOnlyToken(caller.Jkt))
		encodings := [2]string{"", "gzip"}
		public := [2]*httptest.ResponseRecorder{
			testserver.ReadServedOpenAPI(t, rig.Handler, "", encodings[0]),
			testserver.ReadServedOpenAPI(t, rig.Handler, "", encodings[1]),
		}
		if public[0].Header().Get("ETag") == public[1].Header().Get("ETag") {
			t.Fatal("plain and gzip documents have the same ETag")
		}
		for i, coding := range encodings {
			tag, otherTag := public[i].Header().Get("ETag"), public[1-i].Header().Get("ETag")
			request := caller.Presenting(t, http.MethodGet, api.OpenAPIV2Path, token, nil)
			request.Header.Set("Accept-Encoding", coding)
			response := rig.Serve(request)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), public[i].Body.Bytes()) {
				t.Fatalf("deploy document with coding %q = %d %d bytes, want the public document's 200 and %d identical bytes", coding, response.Code, response.Body.Len(), public[i].Body.Len())
			}
			apitest.RequireServedOpenAPIHeaders(t, response, coding)
			for _, header := range []string{"Cache-Control", "ETag", "Vary", "Content-Type", "Content-Encoding"} {
				if !slices.Equal(response.Header().Values(header), public[i].Header().Values(header)) {
					t.Errorf("deploy document with coding %q changed %s: got %q, public %q", coding, header, response.Header().Values(header), public[i].Header().Values(header))
				}
			}
			for _, conditional := range apitest.OpenAPIConditionalReads(tag, otherTag) {
				anonymous := testserver.RequestServedOpenAPI(t, rig.Handler, "", coding, conditional.Lines)
				request := caller.Presenting(t, http.MethodGet, api.OpenAPIV2Path, token, nil)
				request.Header.Set("Accept-Encoding", coding)
				for _, line := range conditional.Lines {
					request.Header.Add("If-None-Match", line)
				}
				response := rig.Serve(request)
				wantStatus := http.StatusOK
				wantBody := public[i].Body.Bytes()
				if conditional.Match {
					wantStatus, wantBody = http.StatusNotModified, nil
				}
				if anonymous.Code != wantStatus || response.Code != wantStatus ||
					!bytes.Equal(anonymous.Body.Bytes(), wantBody) || !bytes.Equal(response.Body.Bytes(), wantBody) {
					t.Errorf("coding %q conditional %s: public %d/%d bytes, deploy %d/%d bytes, want %d/%d identical bytes", coding, conditional.Name, anonymous.Code, anonymous.Body.Len(), response.Code, response.Body.Len(), wantStatus, len(wantBody))
				}
				for _, header := range []string{"Cache-Control", "ETag", "Vary", "Content-Type", "Content-Encoding"} {
					if !slices.Equal(response.Header().Values(header), anonymous.Header().Values(header)) {
						t.Errorf("coding %q conditional %s changed %s: deploy %q, public %q", coding, conditional.Name, header, response.Header().Values(header), anonymous.Header().Values(header))
					}
				}
				if response.Header().Get("ETag") != tag || response.Header().Get("Cache-Control") != "max-age=300" {
					t.Errorf("coding %q conditional %s lost its representation's cache headers: %v", coding, conditional.Name, response.Header())
				}
			}
		}
		t.Run("restricted-credentials", func(t *testing.T) {
			const invocation = "/api/v2/me/invocations/restricted"
			unproven := rig.Serve(apitest.BrokerRequest(t, http.MethodGet, invocation, nil, "DPoP "+token, ""))
			if unproven.Code != http.StatusUnauthorized || apitest.GateRefusalOf(unproven).Code != "BROKER_TOKEN_PROOF_INVALID" {
				t.Errorf("GET %s with no proof = %d %s, want 401 BROKER_TOKEN_PROOF_INVALID", invocation, unproven.Code, unproven.Body)
			}
			for _, service := range []struct {
				name, code string
				status     int
			}{
				{"dispatch-judge", "UNAUTHORIZED", http.StatusUnauthorized},
				{"legion-full-suite-publisher", "READ_ONLY_TOKEN", http.StatusForbidden},
			} {
				t.Run(service.name, func(t *testing.T) {
					answer := apitest.ReadOnlyToken(caller.Jkt)
					answer.Service = service.name
					rig.Broker.Says(service.name, answer)
					read := func(path string) *httptest.ResponseRecorder {
						return rig.Serve(caller.Presenting(t, http.MethodGet, path, service.name, nil))
					}
					if document := read(api.OpenAPIV2Path); document.Code != http.StatusOK || !bytes.Equal(document.Body.Bytes(), public[0].Body.Bytes()) {
						t.Errorf("GET %s = %d %d bytes, want the public document's 200 and %d identical bytes", api.OpenAPIV2Path, document.Code, document.Body.Len(), public[0].Body.Len())
					}
					testserver.RequireInvocationRead(t, read(invocation), "restricted", nil, []string{}, []string{}, []*int{})
					testserver.RequireInvocationRead(t, read(invocation+"%3A1"), "restricted:1", nil, []string{}, []string{}, []*int{})
					if me := read("/api/v2/me"); me.Code != service.status || apitest.GateRefusalOf(me).Code != service.code {
						t.Errorf("GET /api/v2/me = %d %s, want %d %s", me.Code, me.Body, service.status, service.code)
					}
				})
			}
		})
	})

	t.Run("mark-removed", func(t *testing.T) {
		unmarked := slices.Clone(table)
		at := slices.IndexFunc(unmarked, func(route core.ApiRouteForTest) bool {
			return route.Method+" "+route.Pattern == apitest.IntrospectionDocument
		})
		if at < 0 {
			t.Fatalf("%s is not mounted", apitest.IntrospectionDocument)
		}
		unmarked[at].CallerIntrospection = false
		if faults := api.ReadClassRefusalsForTest(unmarked); len(faults) != 0 {
			t.Errorf("the table without the mark must still mount: %v", faults)
		}
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		cut := asof.CutAt(apitest.DatabaseClock(t, rig.Database).Add(-time.Hour))
		ran := 0
		route := unmarked[at]
		route.Handler = func(w http.ResponseWriter, _ *http.Request) {
			ran++
			w.WriteHeader(http.StatusNoContent)
		}
		handler := api.ServerRouteHandlerForTest(rig.Served, route)
		for _, row := range []struct {
			name, code string
			answer     ciphertoken.Introspection
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject)},
			{"approve-only", "APPROVE_ONLY_TOKEN", apitest.ApproveOnlyAnswer(caller.Jkt)},
			{"deploys-only", "DEPLOYS_ONLY_TOKEN", apitest.DeploysOnlyToken(caller.Jkt)},
			{"cut", "AS_OF_TOKEN_NOT_SERVED", apitest.CutTokenAnswer(t, caller.Jkt, cut)},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.Broker.Says(row.name, row.answer)
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, caller.Presenting(t, route.Method, route.Pattern, row.name, nil))
				if why := apitest.NotTheGatesRefusal(response, row.code, core.CutTextForTest(cut.Time())); why != "" {
					t.Fatalf("%s without the mark %s, want 403 %s", apitest.IntrospectionDocument, why, row.code)
				}
				t.Logf("%s without the mark: %d %s", apitest.IntrospectionDocument, response.Code, apitest.GateRefusalOf(response).Code)
			})
		}
		if ran != 0 {
			t.Errorf("%s without the mark ran its handler %d times; want none", apitest.IntrospectionDocument, ran)
		}
	})

	t.Run("refusal-codes", func(t *testing.T) {
		_, document := testserver.ReadOpenAPI(t, core.ApiV2ForTest)
		operation := func(path string) apitest.OpenAPIOperationForTest {
			row, exists := document.Paths[path]["get"]
			if !exists || row.RefusalCodes == nil {
				t.Fatalf("GET %s has no operation with x-refusal-codes", path)
			}
			return row
		}
		limited := []string{"APPROVE_ONLY_TOKEN", "RESULTS_ONLY_TOKEN", "READ_ONLY_TOKEN", "AS_OF_TOKEN_NOT_SERVED", "DEPLOYS_ONLY_TOKEN"}
		check := func(name string, codes map[string]any, public bool) {
			for _, code := range limited {
				if _, exists := codes[code]; exists {
					t.Errorf("%s lists %s, which the route does not answer", name, code)
				}
			}
			for _, callerCode := range api.CallerCodes() {
				if _, exists := codes[callerCode.Name()]; exists == public {
					t.Errorf("%s lists %s: %t, want %t", name, callerCode.Name(), exists, !public)
				}
			}
		}
		check(apitest.IntrospectionDocument, operation("/api/v2/openapi").RefusalCodes, true)
		check(apitest.IntrospectionInvocation, operation("/api/v2/me/invocations/{id}").RefusalCodes, false)
		for _, route := range future[:1] {
			check(route.Method+" "+route.Pattern, api.RefusalCodes(api.MountedPolicyForTest(route), api.RouteFactsOfForTest(route, false)), false)
		}
		me := operation("/api/v2/me")
		for _, code := range limited[:2] {
			if got := me.RefusalCodes[code]; got != float64(http.StatusForbidden) {
				t.Errorf("GET /api/v2/me lists %s at %v, want 403", code, got)
			}
		}
		if _, listed := me.RefusalCodes["DEPLOYS_ONLY_TOKEN"]; listed {
			t.Error("GET /api/v2/me lists DEPLOYS_ONLY_TOKEN, which the route does not answer")
		}
		if deploy, exists := document.Paths["/api/v2/deploys"]["post"]; !exists {
			t.Errorf("POST /api/v2/deploys has no operation")
		} else if got := deploy.RefusalCodes["DEPLOYS_ONLY_TOKEN"]; got != float64(http.StatusForbidden) {
			t.Errorf("POST /api/v2/deploys lists DEPLOYS_ONLY_TOKEN at %v, want 403", got)
		}
	})

	t.Run("refusals-name-the-routes", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		for _, row := range []struct {
			name, code string
			answer     ciphertoken.Introspection
			listed     func(core.ApiRouteForTest) bool
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject), func(route core.ApiRouteForTest) bool { return route.ResultsScope }},
			{"approve-only", "APPROVE_ONLY_TOKEN", apitest.ApproveOnlyAnswer(caller.Jkt), func(route core.ApiRouteForTest) bool { return route.ApproveOnly }},
			{"deploys-only", "DEPLOYS_ONLY_TOKEN", apitest.DeploysOnlyToken(caller.Jkt), func(route core.ApiRouteForTest) bool { return route.DeploysScope }},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.Broker.Says(row.name, row.answer)
				var message string
				for _, path := range []string{"/api/v2/issues", "/api/v1/issues", "/ws/live", "/ws/doc/00000000-0000-0000-0000-000000000001"} {
					response := rig.Serve(caller.Presenting(t, http.MethodGet, path, row.name, nil))
					if why := apitest.NotTheGatesRefusal(response, row.code, ""); why != "" {
						t.Errorf("GET %s %s, want 403 %s", path, why, row.code)
					}
					got := apitest.GateRefusalOf(response).Error
					if path == "/api/v2/issues" {
						message = got
					} else if got != message {
						t.Errorf("GET %s refusal message %q differs from GET /api/v2/issues's %q", path, got, message)
					}
				}
				for _, route := range table {
					name := route.Method + " " + route.Pattern
					if (row.listed(route) || route.CallerIntrospection) && !strings.Contains(message, name) {
						t.Errorf("the shared %s refusal does not name listed route %s", row.code, name)
					}
				}
			})
		}
		t.Run("mounted-route-omitted", func(t *testing.T) {
			rig.Broker.Says("deploys-only", apitest.DeploysOnlyToken(caller.Jkt))
			omitted := api.ServerRoutesForTest(rig.Served)
			at := slices.IndexFunc(omitted, func(route core.ApiRouteForTest) bool {
				return route.Method+" "+route.Pattern == apitest.IntrospectionInvocation
			})
			if at < 0 || !omitted[at].CallerIntrospection {
				t.Fatalf("%s is not mounted as caller introspection", apitest.IntrospectionInvocation)
			}
			omitted[at].CallerIntrospection = false
			(*api.ServerDeploysRefusalForTest(rig.Served)) = api.DeploysOnlyRefusalForTest(omitted)
			mux := http.NewServeMux()
			for _, route := range omitted {
				mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(rig.Served, route))
			}
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, caller.Presenting(t, http.MethodGet, "/api/v2/issues", "deploys-only", nil))
			if why := apitest.NotTheGatesRefusal(response, "DEPLOYS_ONLY_TOKEN", ""); why != "" {
				t.Fatalf("custom mounted server %s, want 403 DEPLOYS_ONLY_TOKEN", why)
			}
			message := apitest.GateRefusalOf(response).Error
			if strings.Contains(message, apitest.IntrospectionInvocation) || !strings.Contains(message, "GET /api/v2/openapi") {
				t.Fatalf("a refusal must name the caller-introspection routes that its server mounts, and no other: %q", message)
			}
			response = httptest.NewRecorder()
			mux.ServeHTTP(response, caller.Presenting(t, http.MethodGet, "/api/v2/me/invocations/omitted", "deploys-only", nil))
			if why := apitest.NotTheGatesRefusal(response, "DEPLOYS_ONLY_TOKEN", ""); why != "" {
				t.Fatalf("unmarked mounted invocation route %s, want 403 DEPLOYS_ONLY_TOKEN", why)
			}
		})
	})
}

func introspectionRoute(t *testing.T, table []core.ApiRouteForTest, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range table {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("%s is not mounted", name)
	return core.ApiRouteForTest{}
}

func futureIntrospectionRoutes() []core.ApiRouteForTest {
	check := api.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodPost, Pattern: "/me/capability-checks", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Versions: core.OnlyV2ForTest,
		Resource: "capability-checks", Kind: core.KindComputationForTest, CallerIntrospection: true,
	})[0]
	read := api.MountRowForTest(core.RouteRowForTest{
		Method: http.MethodGet, Pattern: "/me/invocations/{id}", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Versions: core.OnlyV2ForTest,
		Resource: "invocations", Kind: core.KindItemForTest, Key: "{id}", Read: core.ReadNoHistoryForTest, CallerIntrospection: true,
	})[0]
	return []core.ApiRouteForTest{check, read}
}

func driveCallerIntrospectionAdmission(t *testing.T, routes []core.ApiRouteForTest) {
	t.Helper()
	database := storetest.Open(t)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store: database, Oidc: issuer.Verifier(t), Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: sessions},
	})
	generation, err := sessions.EnsureSession(t.Context(), apitest.BrokerTestPerson)
	if err != nil {
		t.Fatalf("establish browser session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(apitest.BrokerTestPerson, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse browser session cookie: %v", err)
	}
	browser := func(method, path string) *http.Request {
		request := apitest.BrokerRequest(t, method, path, nil, "", "")
		request.AddCookie(cookie)
		return request
	}
	bearer := func(token string) func(string, string) *http.Request {
		return func(method, path string) *http.Request {
			return apitest.BrokerRequest(t, method, path, nil, "Bearer "+token, "")
		}
	}
	caller := testserver.NewBrokerCaller(t)
	broker := func(name string, answer ciphertoken.Introspection) func(string, string) *http.Request {
		rig.Broker.Says(name, answer)
		return func(method, path string) *http.Request {
			return caller.Presenting(t, method, path, name, nil)
		}
	}
	readOnlyMint := apitest.BrokerRequest(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "introspection reader", "scopes": []string{model.ScopeRead},
	}, "", "")
	readOnlyMint.AddCookie(cookie)
	minted := rig.Serve(readOnlyMint)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint a read-only personal token: %d %s", minted.Code, minted.Body)
	}
	readOnlyPersonal := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	cut := asof.CutAt(apitest.DatabaseClock(t, database).Add(-time.Hour))
	for _, credential := range []struct {
		name, refusal string
		request       func(string, string) *http.Request
		want          api.MeV2ForTest
	}{
		{name: "browser", request: browser, want: api.MeV2ForTest{Kind: "user", Person: new(apitest.BrokerTestPerson)}},
		{name: "person-broker", request: broker("person", apitest.PersonScopedTokenAnswer(caller.Jkt)), want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession)}},
		{name: "service-broker", request: broker("service", apitest.ServiceOnlyToken(caller.Jkt)), want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.BrokerTestService), Session: new(apitest.BrokerTestSession), SignInRequired: true}},
		{name: "box-sign-in", request: broker("box", apitest.SignInApproveAnswer(caller.Jkt)), want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession), Scopes: []string{"person", "approve"}}},
		{name: "results-only", request: broker("results", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject)), refusal: "RESULTS_ONLY_TOKEN"},
		{name: "approve-only", request: broker("approve", apitest.ApproveOnlyAnswer(caller.Jkt)), refusal: "APPROVE_ONLY_TOKEN"},
		{name: "deploys-only", request: broker("deploys", apitest.DeploysOnlyToken(caller.Jkt)), want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.DeploysTokenService), Session: new(apitest.DeploysTokenSession), Scopes: []string{"deploys"}}},
		{name: "read-only-broker", request: broker("reader", apitest.ReadOnlyToken(caller.Jkt)), want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.BrokerTestReader), Session: new(apitest.BrokerTestSession), Scopes: []string{"read"}}},
		{name: "cut", request: broker("cut", apitest.CutTokenAnswer(t, caller.Jkt, cut)), want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession), Cut: new(core.CutTextForTest(cut.Time())), Scopes: []string{"person", "read"}}},
		{name: "read-only-personal", request: bearer(readOnlyPersonal), want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Scopes: []string{"read"}}},
		{name: "writing-personal", request: bearer(testserver.PersonalTokenHolding(t, database, model.ScopePerson)), want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Scopes: []string{"person"}}},
		{name: "shared-agent", request: bearer("agent-token"), want: api.MeV2ForTest{Kind: "agent"}},
		{name: "service-token", request: bearer(issuer.MintMethod(t, apitest.ServiceTokenAudience)), want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.ServiceTokenSubject)}},
	} {
		t.Run(credential.name, func(t *testing.T) {
			me := rig.Serve(credential.request(http.MethodGet, "/api/v2/me"))
			if credential.refusal != "" {
				if why := apitest.NotTheGatesRefusal(me, credential.refusal, ""); why != "" {
					t.Fatalf("GET /api/v2/me %s, want 403 %s", why, credential.refusal)
				}
			} else {
				if me.Code != http.StatusOK {
					t.Fatalf("GET /api/v2/me = %d %s, want 200", me.Code, me.Body)
				}
				got := apitest.DecodeBody[api.MeV2ForTest](t, me)
				want := credential.want
				if got.Kind != want.Kind || !core.StringPointersEqualForTest(got.Person, want.Person) ||
					!core.StringPointersEqualForTest(got.Service, want.Service) || !core.StringPointersEqualForTest(got.Session, want.Session) ||
					!core.StringPointersEqualForTest(got.Cut, want.Cut) || got.SignInRequired != want.SignInRequired ||
					got.Admin != want.Admin ||
					(want.Scopes != nil && !slices.Equal(got.Scopes, want.Scopes)) {
					t.Fatalf("GET /api/v2/me = %s, want kind=%s person=%v service=%v session=%v cut=%v scopes=%v sign_in_required=%t admin=%t",
						me.Body, want.Kind, apitest.PtrText(want.Person), apitest.PtrText(want.Service), apitest.PtrText(want.Session), apitest.PtrText(want.Cut), want.Scopes, want.SignInRequired, want.Admin)
				}
			}
			switch credential.name {
			case "cut":
				response := rig.Serve(credential.request(http.MethodGet, "/api/v2/block-schema"))
				if why := apitest.NotTheGatesRefusal(response, "AS_OF_TOKEN_NOT_SERVED", core.CutTextForTest(cut.Time())); why != "" {
					t.Fatalf("GET /api/v2/block-schema %s, want 403 AS_OF_TOKEN_NOT_SERVED", why)
				}
			case "service-broker":
				response := rig.Serve(credential.request(http.MethodPost, "/api/v2/issues"))
				if response.Code != http.StatusForbidden || apitest.GateRefusalOf(response).Code != "SIGN_IN_REQUIRED" {
					t.Fatalf("POST /api/v2/issues = %d %s, want 403 SIGN_IN_REQUIRED", response.Code, response.Body)
				}
			case "deploys-only":
				for _, route := range routes {
					if route.Method != http.MethodPost {
						continue
					}
					request := core.AdmitCallerForTest(credential.request(route.Method, route.Pattern), *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: model.Actor{
						Kind: "session", ID: apitest.DeploysTokenSession, Service: new(apitest.DeploysTokenService),
						Credential: &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys},
					}}))
					recorder, response := &apitest.CutRecorder{}, httptest.NewRecorder()
					api.ServerWriteNeedsASignedInPersonForTest(rig.Served, route, recorder.Handler)(response, request)
					if response.Code != http.StatusNoContent || len(recorder.Runs) != 1 {
						t.Fatalf("%s %s past the sign-in gate of a write = %d %s, want one handler run", route.Method, route.Pattern, response.Code, response.Body)
					}
				}
			}
			for _, route := range routes {
				assertIntrospectionAdmits(t, rig.Served, route, credential.request(route.Method, testserver.ReadOnlyProbePath(route.Pattern)))
			}
		})
	}
	t.Run("anonymous", func(t *testing.T) {
		route := routes[0]
		assertIntrospectionAdmits(t, rig.Served, route, apitest.BrokerRequest(t, route.Method, route.Pattern, nil, "", ""))
	})
}

func assertIntrospectionAdmits(t *testing.T, served *api.ServerForTest, route core.ApiRouteForTest, request *http.Request) {
	t.Helper()
	name := route.Method + " " + route.Pattern
	recorder := &apitest.CutRecorder{}
	route.Handler = recorder.Handler
	var handler http.HandlerFunc
	if route.Method == http.MethodPost {
		admitted := api.ServerRefuseLimitedTokenForTest(served, route, route.Handler)
		outer := api.ServerDecideBrokerTokenForTest(served, api.RouteContextForTest(api.ServerDrainBeforeAnswerForTest(served, route, api.VaryOnDisplayTreesForTest(admitted))))
		handler = api.WithMountedRouteForTest(route, *core.NewLoneCRWarnerForTest(core.LoneCRWarnerFieldsForTest{Callers: &(*api.ServerLoneCRCallersForTest(served)), Clock: api.ServerClockForTest(served)}), accesslog.HandlerFuncOn(route.Pattern, api.CompressAnswersForTest(outer), api.ServerClockForTest(served), api.ServerDepsForTest(served).Logger, api.ServerDepsForTest(served).Shares))
	} else {
		handler = api.ServerRouteHandlerForTest(served, route)
	}
	mux := http.NewServeMux()
	mux.Handle(name, handler)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{""}) || response.Header().Get(contracts.DispatchAsOfHeader) != "" {
		t.Errorf("%s answered %d %s, handler saw cuts %q, %s header %q; want one handler run with no cut and 204",
			name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs,
			contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader))
	}
}
