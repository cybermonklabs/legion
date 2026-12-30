//go:build testhooks

package access_test

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/callerheadertest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
	if want := []string{apitest.IntrospectionInvocation, apitest.IntrospectionDocument, apitest.IntrospectionCheck}; !slices.Equal(mounted, want) {
		t.Fatalf("mounted caller-introspection inventory = %v, want %v", mounted, want)
	}
	read := testserver.IntrospectionRoute(t, table, apitest.IntrospectionInvocation)
	check := testserver.IntrospectionRoute(t, table, apitest.IntrospectionCheck)

	t.Run("fourth-route", func(t *testing.T) {
		getIssues := testserver.IntrospectionRoute(t, table, "GET /api/v2/issues")
		postIssues := testserver.IntrospectionRoute(t, table, "POST /api/v2/issues")
		deletion := api.MountRowForTest(core.RouteRowForTest{Method: http.MethodDelete, Pattern: "/openapi", Versions: core.OnlyV2ForTest})[0]
		bothVersions := core.ApiRouteRouteRowForTest(&read)
		bothVersions.Versions = 0
		bothVersions.Pattern = strings.TrimPrefix(bothVersions.Pattern, "/api/v2")
		credentialRoute := check
		credentialRoute.CreatesCredential = true
		credentialStates := check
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

	t.Run("read-classes", func(t *testing.T) {
		if faults := api.ReadClassRefusalsForTest([]core.ApiRouteForTest{read}); len(faults) != 0 {
			t.Fatalf("the invocation read was refused: %v", faults)
		}
		post := check
		post.Read = core.ReadNoHistoryForTest
		if faults := api.ReadClassRefusalsForTest([]core.ApiRouteForTest{post}); len(faults) != 1 || !strings.HasPrefix(faults[0], apitest.IntrospectionCheck+":") {
			t.Errorf("a marked POST stating a read class must be refused by name, got %v", faults)
		}
	})

	t.Run("admission", func(t *testing.T) {
		driveCallerIntrospectionAdmission(t, []core.ApiRouteForTest{testserver.IntrospectionRoute(t, table, apitest.IntrospectionDocument), check, read})
	})

	t.Run("deploys-only", func(t *testing.T) {
		rig := testserver.NewBrokerTokenRig(t)
		caller := testserver.NewBrokerCaller(t)
		rig.Broker.Says("deploys-only", apitest.DeploysOnlyToken(caller.Jkt))
		credential := &model.Credential{DeploysOnly: true, ProjectScope: ciphertoken.ProjectScopeDeploys}
		actor := model.Actor{Service: new(apitest.DeploysTokenService), Credential: credential}
		judgedCaller := *core.NewRuleCallerForTest(core.RuleCallerFieldsForTest{Actor: actor, Credential: credential, Broker: true})
		requireCaller(t, rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/me", "deploys-only", nil)),
			api.MeV2ForTest{Kind: "agent", Service: new(apitest.DeploysTokenService), Session: new(apitest.DeploysTokenSession), Scopes: []string{"deploys"}})
		for _, route := range []core.ApiRouteForTest{testserver.IntrospectionRoute(t, table, apitest.IntrospectionDocument), check, read} {
			t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
				if !route.CallerIntrospection || route.DeploysScope {
					t.Fatal("the admission probe must use CallerIntrospection without DeploysScope")
				}
				request := caller.Presenting(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), "deploys-only", testserver.RouteProbeBodyValue(route))
				assertIntrospectionAdmits(t, rig.Served, route, request)
				step := core.NewRuleStepForTest(core.RuleStepFieldsForTest{Route: &route})
				judged, err := api.ServerJudgeLimitedTokenForTest(rig.Served, t.Context(), nil, judgedCaller, step, nil)
				want := testserver.LayerVerdict{Passed: true}
				if got := testserver.JudgeVerdict(t, rig.Served, request, judged, err); got != want {
					t.Errorf("the limited-token judge answered %+v, want %+v", got, want)
				}
				if route.Method != http.MethodGet {
					admitted := core.AdmitCallerForTest(httptest.NewRequest(route.Method, route.Pattern, nil), *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor}))
					if got := testserver.GateVerdict(t, func(next http.HandlerFunc) http.HandlerFunc {
						return api.ServerWriteNeedsASignedInPersonForTest(rig.Served, route, next)
					}, admitted); got != want {
						t.Errorf("the sign-in gate answered %+v, want %+v", got, want)
					}
					judged, err = api.ServerJudgeSignInForTest(rig.Served, t.Context(), nil, judgedCaller, step, nil)
					if got := testserver.JudgeVerdict(t, rig.Served, request, judged, err); got != want {
						t.Errorf("the sign-in judge answered %+v, want %+v", got, want)
					}
				}
			})
		}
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
		requireOnlyTheCallerDiffers := func(t *testing.T, read string, deploy, anonymous *httptest.ResponseRecorder) {
			t.Helper()
			for _, header := range []string{"ETag", "Vary", "Content-Type", "Content-Encoding"} {
				if got, want := deploy.Header().Values(header), anonymous.Header().Values(header); !slices.Equal(got, want) {
					t.Errorf("%s changed %s: deploy %q, public %q", read, header, got, want)
				}
			}
			for _, answer := range []struct {
				reader, cache string
				callers       int
				header        http.Header
			}{
				{"deploy", "private, no-cache", 1, deploy.Header()},
				{"public", "max-age=300", 0, anonymous.Header()},
			} {
				cache, callers := answer.header.Values("Cache-Control"), answer.header.Values(callerheadertest.Header)
				if !slices.Equal(cache, []string{answer.cache}) || len(callers) != answer.callers {
					t.Errorf("%s, %s answer carries Cache-Control %q and callers %q, want %q and %d callers", read, answer.reader, cache, callers, answer.cache, answer.callers)
				}
			}
		}
		for i, coding := range encodings {
			tag, otherTag := public[i].Header().Get("ETag"), public[1-i].Header().Get("ETag")
			request := caller.Presenting(t, http.MethodGet, api.OpenAPIV2Path, token, nil)
			request.Header.Set("Accept-Encoding", coding)
			response := rig.Serve(request)
			if response.Code != http.StatusOK || !bytes.Equal(response.Body.Bytes(), public[i].Body.Bytes()) {
				t.Fatalf("deploy document with coding %q = %d %d bytes, want the public document's 200 and %d identical bytes", coding, response.Code, response.Body.Len(), public[i].Body.Len())
			}
			apitest.RequireServedOpenAPIHeaders(t, public[i], coding)
			requireOnlyTheCallerDiffers(t, fmt.Sprintf("document with coding %q", coding), response, public[i])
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
				requireOnlyTheCallerDiffers(t, fmt.Sprintf("coding %q conditional %s", coding, conditional.Name), response, anonymous)
				if response.Header().Get("ETag") != tag {
					t.Errorf("coding %q conditional %s lost its representation's ETag: %v", coding, conditional.Name, response.Header())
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
		limited := []string{"APPROVE_ONLY_TOKEN", "RESULTS_ONLY_TOKEN", "AS_OF_TOKEN_NOT_SERVED", "DEPLOYS_ONLY_TOKEN"}
		holds := func(name string, codes map[string]any, public bool) {
			for _, code := range limited {
				if _, exists := codes[code]; exists {
					t.Errorf("%s lists %s, which the route does not answer", name, code)
				}
			}
			// A publisher's token with no read mark gets it (TestAMalformedServiceTokenIsRefusedOnItsReadsAndCallerIntrospection).
			if got := fmt.Sprint(codes["READ_ONLY_TOKEN"]); got != "403" {
				t.Errorf("%s lists READ_ONLY_TOKEN at %s, want 403", name, got)
			}
			for _, callerCode := range api.CallerCodes() {
				_, exists := codes[callerCode.Name()]
				if want := !public || callerCode == apicode.Unauthorized; exists != want {
					t.Errorf("%s lists %s: %t, want %t", name, callerCode.Name(), exists, want)
				}
			}
		}
		documentCodes := operation("/api/v2/openapi").RefusalCodes
		holds(apitest.IntrospectionDocument, documentCodes, true)
		holds(apitest.IntrospectionInvocation, operation("/api/v2/me/invocations/{id}").RefusalCodes, false)
		checked := api.RefusalCodes(api.MountedPolicyForTest(check), api.RouteFactsOfForTest(check))
		holds(apitest.IntrospectionCheck, checked, false)
		for _, code := range []apicode.Code{apicode.SignInRequired, apicode.KeyReused, apicode.KeyInFlight, apicode.KeyInvalid, apicode.KeyCommitted, apicode.AnswerNotKept} {
			if _, exists := checked[code.Name()]; exists {
				t.Errorf("%s lists %s, which no credential and no Idempotency-Key gets of it", apitest.IntrospectionCheck, code.Name())
			}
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
		routeNames := regexp.MustCompile(`(?:GET|POST|PUT|PATCH|DELETE) /[^ ,;)]+`)
		for _, row := range []struct {
			name, code, prefix string
			answer             ciphertoken.Introspection
			listed             func(core.ApiRouteForTest) bool
			requests           []string
		}{
			{"results-only", "RESULTS_ONLY_TOKEN", "this request's credential is a results token, which may call only the routes Dispatch's results list names (",
				apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject), func(route core.ApiRouteForTest) bool { return route.ResultsScope },
				[]string{"GET /api/v2/me", "GET /api/v1/whoami", "GET /api/v2/issues", "GET /api/v1/issues", "GET /ws/live", "GET /ws/doc/00000000-0000-0000-0000-000000000001"}},
			{"approve-only", "APPROVE_ONLY_TOKEN", "this request's credential is an approve-only token, which may call only the routes Dispatch's approve list names (",
				apitest.ApproveOnlyAnswer(caller.Jkt), func(route core.ApiRouteForTest) bool { return route.ApproveOnly },
				[]string{"GET /api/v2/me", "GET /api/v1/whoami", "GET /api/v2/issues", "GET /api/v1/issues", "GET /ws/live", "GET /ws/doc/00000000-0000-0000-0000-000000000001"}},
			{"deploys-only", "DEPLOYS_ONLY_TOKEN", "this request's credential is a deploys token, which may call only the routes Dispatch's deploys list names (",
				apitest.DeploysOnlyToken(caller.Jkt), func(route core.ApiRouteForTest) bool { return route.DeploysScope },
				[]string{"POST /api/v2/issues", "POST /api/v1/issues", "GET /api/v2/issues", "GET /api/v1/issues", "GET /ws/live", "GET /ws/doc/00000000-0000-0000-0000-000000000001"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				rig.Broker.Says(row.name, row.answer)
				var listed, introspection []string
				for _, route := range api.ServerRoutesForTest(rig.Served) {
					name := route.Method + " " + route.Pattern
					if row.listed(route) {
						listed = append(listed, name)
					}
					if route.CallerIntrospection {
						introspection = append(introspection, name)
					}
				}
				var wantDeployMessage string
				if row.name == "deploys-only" {
					wantDeployMessage = row.prefix + strings.Join(listed, ", ") + ")"
					if len(introspection) != 0 {
						wantDeployMessage += " and the caller-introspection routes (" + strings.Join(introspection, ", ") + ")"
					}
					wantDeployMessage += ": nothing ran"
				}
				wantRoutes := append(slices.Clone(listed), introspection...)
				slices.Sort(wantRoutes)
				var message string
				for _, named := range row.requests {
					method, path, _ := strings.Cut(named, " ")
					response := rig.Serve(caller.Presenting(t, method, path, row.name, nil))
					if why := apitest.NotTheGatesRefusal(response, row.code, ""); why != "" {
						t.Errorf("%s %s, want 403 %s", named, why, row.code)
					}
					got := apitest.GateRefusalOf(response).Error
					if message == "" {
						message = got
					} else if got != message {
						t.Errorf("%s refusal message %q differs from %q", named, got, message)
					}
					if !strings.HasPrefix(got, row.prefix) || !strings.HasSuffix(got, ": nothing ran") {
						t.Errorf("%s refusal message %q does not explain the limited-token admission", named, got)
					}
					if wantDeployMessage != "" && got != wantDeployMessage {
						t.Errorf("%s deploy admission message %q, want independently declared message %q", named, got, wantDeployMessage)
					}
					gotRoutes := routeNames.FindAllString(got, -1)
					slices.Sort(gotRoutes)
					if !slices.Equal(gotRoutes, wantRoutes) {
						t.Errorf("%s refusal names %v, want mounted declaration inventory %v", named, gotRoutes, wantRoutes)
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

func driveCallerIntrospectionAdmission(t *testing.T, routes []core.ApiRouteForTest) {
	t.Helper()
	database := storetest.Open(t)
	if err := testserver.WriteCredentialClassRows(t.Context(), database); err != nil {
		t.Fatalf("write the credential classes' rows: %v", err)
	}
	issuer := apitest.NewServiceTokenIssuer(t)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		Store: database, Oidc: issuer.Verifier(t),
		Identity: identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(database.Pool)},
	}, apitest.ServeDelegationForTest)
	cut := asof.CutAt(apitest.DatabaseClock(t, database).Add(-time.Hour))
	expected := map[string]struct {
		refusal string
		want    api.MeV2ForTest
	}{
		"browser":            {want: api.MeV2ForTest{Kind: "user", Person: new(apitest.BrokerTestPerson)}},
		"person-broker":      {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession)}},
		"person-pod":         {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession)}},
		"project-scoped":     {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession)}},
		"service-broker":     {want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.BrokerTestService), Session: new(apitest.BrokerTestSession), SignInRequired: true}},
		"box-sign-in":        {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession), Scopes: []string{"person", "approve"}}},
		"results-only":       {refusal: "RESULTS_ONLY_TOKEN"},
		"approve-only":       {refusal: "APPROVE_ONLY_TOKEN"},
		"delegated":          {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession)}},
		"read-only-broker":   {want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.BrokerTestReader), Session: new(apitest.BrokerTestSession), Scopes: []string{"read"}}},
		"cut":                {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Session: new(apitest.BrokerTestSession), Cut: new(core.CutTextForTest(cut.Time())), Scopes: []string{"person", "read"}}},
		"read-only-personal": {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Scopes: []string{"read"}}},
		"writing-personal":   {want: api.MeV2ForTest{Kind: "agent", Person: new(apitest.BrokerTestPerson), Scopes: []string{"person"}}},
		"shared-agent":       {want: api.MeV2ForTest{Kind: "agent"}},
		"service-token":      {want: api.MeV2ForTest{Kind: "agent", Service: new(apitest.ServiceTokenSubject)}},
	}
	for _, class := range testserver.CredentialClasses(t, issuer, cut, rig) {
		credential, named := expected[class.Name]
		if !named {
			t.Fatalf("no answer of GET /api/v2/me is named for the class %s", class.Name)
		}
		t.Run(class.Name, func(t *testing.T) {
			me := rig.Serve(class.Request(t, http.MethodGet, "/api/v2/me", nil))
			if credential.refusal != "" {
				if why := apitest.NotTheGatesRefusal(me, credential.refusal, ""); why != "" {
					t.Fatalf("GET /api/v2/me %s, want 403 %s", why, credential.refusal)
				}
			} else {
				requireCaller(t, me, credential.want)
			}
			switch class.Name {
			case "cut":
				response := rig.Serve(class.Request(t, http.MethodGet, "/api/v2/block-schema", nil))
				if why := apitest.NotTheGatesRefusal(response, "AS_OF_TOKEN_NOT_SERVED", core.CutTextForTest(cut.Time())); why != "" {
					t.Fatalf("GET /api/v2/block-schema %s, want 403 AS_OF_TOKEN_NOT_SERVED", why)
				}
			case "service-broker":
				response := rig.Serve(class.Request(t, http.MethodPost, "/api/v2/issues", nil))
				if response.Code != http.StatusForbidden || apitest.GateRefusalOf(response).Code != "SIGN_IN_REQUIRED" {
					t.Fatalf("POST /api/v2/issues = %d %s, want 403 SIGN_IN_REQUIRED", response.Code, response.Body)
				}
			}
			for _, route := range routes {
				assertIntrospectionAdmits(t, rig.Served, route, class.Request(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), testserver.RouteProbeBodyValue(route)))
			}
		})
	}
	t.Run("anonymous", func(t *testing.T) {
		route := routes[0]
		assertIntrospectionAdmits(t, rig.Served, route, apitest.BrokerRequest(t, route.Method, route.Pattern, nil, "", ""))
	})
}

func requireCaller(t *testing.T, me *httptest.ResponseRecorder, want api.MeV2ForTest) {
	t.Helper()
	if me.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/me = %d %s, want 200", me.Code, me.Body)
	}
	got := apitest.DecodeBody[api.MeV2ForTest](t, me)
	if got.Kind != want.Kind || !core.StringPointersEqualForTest(got.Person, want.Person) ||
		!core.StringPointersEqualForTest(got.Service, want.Service) || !core.StringPointersEqualForTest(got.Session, want.Session) ||
		!core.StringPointersEqualForTest(got.Cut, want.Cut) || got.SignInRequired != want.SignInRequired ||
		got.Admin != want.Admin ||
		(want.Scopes != nil && !slices.Equal(got.Scopes, want.Scopes)) {
		t.Fatalf("GET /api/v2/me = %s, want kind=%s person=%v service=%v session=%v cut=%v scopes=%v sign_in_required=%t admin=%t",
			me.Body, want.Kind, apitest.PtrText(want.Person), apitest.PtrText(want.Service), apitest.PtrText(want.Session), apitest.PtrText(want.Cut), want.Scopes, want.SignInRequired, want.Admin)
	}
}

func assertIntrospectionAdmits(t *testing.T, served *api.ServerForTest, route core.ApiRouteForTest, request *http.Request) {
	t.Helper()
	name := route.Method + " " + route.Pattern
	recorder := &apitest.CutRecorder{}
	route.Handler = recorder.Handler
	mux := http.NewServeMux()
	mux.Handle(name, api.ServerRouteHandlerForTest(served, route))
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	if response.Code != http.StatusNoContent || !slices.Equal(recorder.Runs, []string{""}) || response.Header().Get(contracts.DispatchAsOfHeader) != "" {
		t.Errorf("%s answered %d %s, handler saw cuts %q, %s header %q; want one handler run with no cut and 204",
			name, response.Code, strings.TrimSpace(response.Body.String()), recorder.Runs,
			contracts.DispatchAsOfHeader, response.Header().Get(contracts.DispatchAsOfHeader))
	}
}
