//go:build testhooks

package access_test

import (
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
		driveCallerIntrospectionAdmission(t, append([]core.ApiRouteForTest{introspectionRoute(t, table, apitest.IntrospectionDocument)}, future...))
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
		limited := []string{"APPROVE_ONLY_TOKEN", "RESULTS_ONLY_TOKEN", "READ_ONLY_TOKEN", "AS_OF_TOKEN_NOT_SERVED"}
		check := func(name string, codes map[string]any, public, problem bool) {
			for _, code := range limited {
				_, exists := codes[code]
				if want := problem && code == "READ_ONLY_TOKEN"; exists != want {
					t.Errorf("%s lists %s: %t, want %t", name, code, exists, want)
				}
			}
			for _, callerCode := range api.CallerCodes() {
				_, exists := codes[callerCode.Name()]
				if want := !public || problem && callerCode.Name() == "UNAUTHORIZED"; exists != want {
					t.Errorf("%s lists %s: %t, want %t", name, callerCode.Name(), exists, want)
				}
			}
		}
		wantDeployRefusal := func(name string, codes map[string]any) {
			if got := codes["DEPLOYS_ONLY_TOKEN"]; got != http.StatusForbidden && got != float64(http.StatusForbidden) {
				t.Errorf("%s lists DEPLOYS_ONLY_TOKEN at %v, want 403", name, got)
			}
		}
		documentRoute := introspectionRoute(t, table, apitest.IntrospectionDocument)
		check(apitest.IntrospectionDocument, operation("/api/v2/openapi").RefusalCodes, true, documentRoute.RefusalForm == core.RefusalProblem)
		wantDeployRefusal(apitest.IntrospectionDocument, operation("/api/v2/openapi").RefusalCodes)
		for _, route := range future {
			check(route.Method+" "+route.Pattern, api.RefusalCodes(api.MountedPolicyForTest(route), api.RouteFactsOfForTest(route, false)), false, route.RefusalForm == core.RefusalProblem)
			wantDeployRefusal(route.Method+" "+route.Pattern, api.RefusalCodes(api.MountedPolicyForTest(route), api.RouteFactsOfForTest(route, false)))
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

	t.Run("refusal-texts", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		for _, row := range []struct {
			name, code string
			answer     ciphertoken.Introspection
			listed     func(core.ApiRouteForTest) bool
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject), func(route core.ApiRouteForTest) bool { return route.ResultsScope }},
			{"approve-only", "APPROVE_ONLY_TOKEN", apitest.ApproveOnlyAnswer(caller.Jkt), func(route core.ApiRouteForTest) bool { return route.ApproveOnly }},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.Broker.Says(row.name, row.answer)
				var message string
				for _, path := range []string{"/api/v2/me", "/api/v1/whoami", "/ws/live"} {
					response := rig.Serve(caller.Presenting(t, http.MethodGet, path, row.name, nil))
					if why := apitest.NotTheGatesRefusal(response, row.code, ""); why != "" {
						t.Errorf("GET %s %s, want 403 %s", path, why, row.code)
					}
					got := apitest.GateRefusalOf(response).Error
					if path == "/api/v2/me" {
						message = got
					} else if got != message {
						t.Errorf("GET %s refusal message %q differs from GET /api/v2/me's %q", path, got, message)
					}
				}
				if !strings.HasSuffix(message, " and the caller-introspection routes (GET /api/v2/openapi): nothing ran") {
					t.Errorf("the shared %s refusal does not name GET /api/v2/openapi as caller introspection: %q", row.code, message)
				}
				for _, route := range table {
					name := route.Method + " " + route.Pattern
					if row.listed(route) && !strings.Contains(message, name) {
						t.Errorf("the shared %s refusal does not name listed route %s", row.code, name)
					}
				}
			})
		}
	})
}

func TestPublicOpenAPIStillRefusesJudgeAndPublisherCredentials(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRig(t)
	caller := testserver.NewBrokerCaller(t)
	judge := apitest.ReadOnlyToken(caller.Jkt)
	judge.Service = "dispatch-judge"
	publisher := apitest.ReadOnlyToken(caller.Jkt)
	publisher.Service = "legion-full-suite-publisher"
	rig.Broker.Says("introspection-judge", judge)
	rig.Broker.Says("introspection-publisher", publisher)
	rig.Broker.Says("introspection-reader", apitest.ReadOnlyToken(caller.Jkt))
	for _, row := range []struct {
		name   string
		status int
		code   string
	}{
		{"introspection-judge", http.StatusUnauthorized, "UNAUTHORIZED"},
		{"introspection-publisher", http.StatusForbidden, "READ_ONLY_TOKEN"},
		{"introspection-reader", http.StatusOK, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.Serve(caller.Presenting(t, http.MethodGet, api.OpenAPIV2Path, row.name, nil))
			if response.Code != row.status {
				t.Fatalf("the OpenAPI read answered %d, want %d", response.Code, row.status)
			}
			if row.code == "" {
				if response.Header().Get("Content-Type") != "application/json" {
					t.Errorf("ordinary reader's document has content type %q, want application/json", response.Header().Get("Content-Type"))
				}
				return
			}
			if code, _ := testserver.RefusalOf(t, response); code != row.code || response.Header().Get("Content-Type") != "application/problem+json" {
				t.Errorf("the OpenAPI read answered %s under %s, want %s under application/problem+json",
					code, response.Header().Get("Content-Type"), row.code)
			}
		})
	}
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
