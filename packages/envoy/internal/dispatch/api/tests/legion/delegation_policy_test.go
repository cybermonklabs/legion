//go:build testhooks

package legion_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

var delegationOperationRows = map[string]bool{
	"POST /api/v1/issues/{key}/comments":   true,
	"POST /api/v2/issues/{key}/comments":   true,
	"POST /api/v1/artifacts/{id}/comments": true,
	"POST /api/v2/artifacts/{id}/comments": true,
	"POST /api/v1/comments/{id}/reply":     true,
	"POST /api/v2/comments/{id}/replies":   true,
	"POST /api/v1/issues/{key}/messages":   true,
	"POST /api/v2/issues/{key}/messages":   true,
	"POST /api/v1/messages/{id}/reply":     true,
	"POST /api/v2/messages/{id}/replies":   true,
	"POST /api/v1/comments/{id}/resolve":   true,
	"PUT /api/v2/comments/{id}/state":      true,
}

var delegationComputationRows = map[string]bool{
	"POST /api/v1/markdown/round-trip":             true,
	"POST /api/v2/markdown-round-trips":            true,
	"POST /api/v1/markdown/file-round-trip":        true,
	"POST /api/v2/markdown-file-round-trips":       true,
	"POST /api/v1/projects/{key}/related":          true,
	"POST /api/v2/projects/{key}/related-searches": true,
	"POST /api/v1/projects/{key}/delivery-rank":    true,
	"POST /api/v2/projects/{key}/delivery-rank":    true,
	"POST /api/v1/issues/{key}/results/dry-run":    true,
	"POST /api/v2/issues/{key}/results/dry-run":    true,
	"POST /api/v1/delivery-rank":                   true,
	"POST /api/v2/delivery-rank":                   true,

	"POST /api/v2/issues/{key}/artifact-dry-runs":        true,
	"POST /api/v2/projects/{key}/artifact-dry-runs":      true,
	"POST /api/v2/agents/{session_id}/artifact-dry-runs": true,
	"POST /api/v2/artifact-dry-runs":                     true,
}

func delegationInventoryRead(route core.ApiRouteForTest) bool {
	read := testserver.DeclaredClass(route)
	return route.Method == http.MethodGet && read.Writes == core.ReadWritesNothingForTest
}

func delegationInventoryNeedsScope(route core.ApiRouteForTest) bool {
	if len(requestkit.CallerRuleScopesForTest(route.Caller)) != 0 {
		return true
	}
	for _, rule := range route.Authorities {
		if requestkit.HoldsForForTest(rule, &core.V2RequestForTest{}) && len(rule.Scopes) != 0 {
			return true
		}
	}
	return false
}

func delegationInventoryProbe(t *testing.T, caller *testserver.BrokerCaller, route core.ApiRouteForTest, scene apitest.DelegationScene, token, key string) *http.Request {
	t.Helper()
	route.Ref.Entry = false
	return delegationInventoryProbeAt(t, caller, nil, route, scene, token, key)
}

func delegationInventoryProbeAt(t *testing.T, caller *testserver.BrokerCaller, table []core.ApiRouteForTest, route core.ApiRouteForTest, scene apitest.DelegationScene, token, key string) *http.Request {
	t.Helper()
	path := testserver.ReadOnlyProbePath(route.Pattern)
	body := testserver.RouteProbePayload(route)
	name := route.Method + " " + route.Pattern
	if name == apitest.OutsideTaskGrantsReadRow {
		path = strings.Replace(path, "/projects/TEST", "/projects/"+scene.Key, 1)
	}
	if delegationOperationRows[name] || delegationComputationRows[name] {
		path = strings.ReplaceAll(path, "TEST-1", scene.Issue)
		path = strings.ReplaceAll(path, "/projects/TEST", "/projects/ACME")
		path = strings.ReplaceAll(path, "/artifacts/00000000-0000-0000-0000-000000000001", "/artifacts/"+scene.Document)
		path = strings.ReplaceAll(path, "/comments/00000000-0000-0000-0000-000000000001", "/comments/"+scene.Mentioned)
		path = strings.ReplaceAll(path, "/messages/00000000-0000-0000-0000-000000000001", "/messages/"+scene.Delivered)
		switch {
		case strings.HasSuffix(route.Pattern, "/state"):
			body = json.RawMessage(`{"state":"resolved"}`)
		case strings.HasSuffix(route.Pattern, "/resolve"):
			body = json.RawMessage(`{}`)
		case strings.HasSuffix(route.Pattern, "/reply"), strings.HasSuffix(route.Pattern, "/replies"):
			body = json.RawMessage(`{"attempt":1,"body":"A text reply."}`)
		case route.Pattern == "/api/v1/delivery-rank", route.Pattern == "/api/v2/delivery-rank":
			body = json.RawMessage(`{"issues":[]}`)
		case strings.HasSuffix(route.Pattern, "/delivery-rank"):
			body = json.RawMessage(`{"returned":[],"starting":[]}`)
		case strings.HasSuffix(route.Pattern, "/results/dry-run"):
			body = json.RawMessage(`{"check":"k1","commit":"` + apitest.HeadCommit + `","verdict":"pass"}`)
		case delegationComputationRows[route.Method+" "+route.Pattern]:
			body = json.RawMessage(`{}`)
		default:
			body = json.RawMessage(`{"body":"Text alone."}`)
		}
	}
	asked := testserver.AtPublicAddress(t, table, route, path, body)
	request := caller.Presenting(t, asked.Method, asked.Target, token, asked.Body)
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	return request
}

func TestDelegationPolicyInventory(t *testing.T) {
	t.Parallel()
	listenerURL, sends := apitest.DelegationListener(t, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, EnvoyURL: listenerURL, Register: apptest.RegisterModules}, apitest.ServeDelegationForTest)
	caller := testserver.NewBrokerCaller(t)
	const token = "delegation-policy-population"
	rig.Broker.SaysRaw(token, apitest.DelegationWireAnswer(t, caller.Jkt, "s1"))
	project := testserver.SeedProject(t, rig, "ACME", "Delegated answer inventory")
	api := &testserver.DelegationAPIRig{BrokerTokenRig: rig, Caller: caller, Token: token, Subject: "s1", Person: "alice", Sends: sends}
	scene := api.Scene(t, project)
	t.Run("ordinary-token-regression", func(t *testing.T) {
		const ordinary = "ordinary-inventory-control"
		answer := apitest.LiveNamedToken(caller.Jkt)
		answer.Session, answer.Projects, answer.Scope = "s1", []string{"ACME"}, ""
		rig.Broker.Says(ordinary, answer)
		for _, route := range apptest.ReadOnlyTable() {
			name := route.Method + " " + route.Pattern
			if name != "GET /api/v1/whoami" && name != "POST /api/v1/issues/{key}/comments" {
				continue
			}
			ran := 0
			route.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			mux := http.NewServeMux()
			mux.Handle(name, dispatchapi.ServerRouteHandlerForTest(rig.Served, route))
			response := httptest.NewRecorder()
			mux.ServeHTTP(response, delegationInventoryProbe(t, caller, route, scene, ordinary, "ordinary-control-"+route.Method))
			if response.Code != http.StatusNoContent || ran != 1 {
				t.Fatalf("%s ordinary control = %d %s, ran=%d; want sentinel once", name, response.Code, response.Body.String(), ran)
			}
		}
	})

	table := apptest.ReadOnlyTable()
	for index, route := range core.RoutesAndEntries(table) {
		name := route.Method + " " + route.Pattern
		t.Run(name, func(t *testing.T) {
			outsideRoster := name == apitest.OutsideTaskGrantsReadRow
			admitted := route.CallerIntrospection || delegationInventoryRead(route) || delegationComputationRows[name] || delegationOperationRows[name]
			var callerRefusal apicode.Code
			key := fmt.Sprintf("delegation-inventory-%d", index)
			beforeKeys := delegationKeyCount(t, rig.Database, key)
			ran := 0
			probeRoute := route
			probeRoute.Handler = func(w http.ResponseWriter, _ *http.Request) {
				ran++
				w.WriteHeader(http.StatusNoContent)
			}
			switch route.Caller.Kind {
			case core.CallerBrowserForTest, core.CallerBrowserSignInForTest:
				if admitted {
					callerRefusal = core.CallerRuleRefusalCodeForTest(route.Caller)
				}
			case core.CallerProjectRepositoryReaderForTest, core.CallerServiceAloneForTest, core.CallerUnscopedForTest, core.CallerExclusionRosterReaderForTest,
				core.CallerAccessAccountForTest, core.CallerSessionMoveConsumerForTest, core.CallerBoxSessionForTest, core.CallerProvenSessionForTest, core.CallerPrivacyStoreForTest, core.CallerReportSessionForTest, core.CallerWorkflowWaitSessionForTest,
				core.CallerReportDaemonForTest, core.CallerNamedSessionForTest:
				if admitted && !outsideRoster {
					probeRoute.Caller = core.CallerRuleForTest{Kind: core.CallerSignedInForTest}
				}
			case core.CallerAdminForTest:
				probeRoute.Caller = core.CallerRuleForTest{Kind: core.CallerPersonForTest}
			case core.CallerAdminApproveForTest:
				probeRoute.Caller = core.CallerRuleForTest{Kind: core.CallerPersonApproveForTest}
			}
			if outsideRoster {
				callerRefusal = apicode.RunReportForbidden
			}
			response := httptest.NewRecorder()
			probe := delegationInventoryProbe(t, caller, route, scene, token, key)
			if delegationOperationRows[name] || delegationComputationRows[name] || outsideRoster {
				mux := http.NewServeMux()
				mux.Handle(name, dispatchapi.ServerRouteHandlerForTest(rig.Served, probeRoute))
				mux.ServeHTTP(response, probe)
			} else {
				dispatchapi.ServerRouteHandlerForTest(rig.Served, probeRoute).ServeHTTP(response, probe)
			}
			if !admitted || !callerRefusal.IsZero() {
				if ran != 0 {
					t.Fatalf("refused chain ran its handler %d times; want none", ran)
				}
				requireRefusal := func(what string, response *httptest.ResponseRecorder) {
					t.Helper()
					if callerRefusal.IsZero() {
						requireDelegationRefusal(t, what, response)
						return
					}
					code := callerRefusal.Name()
					if why := apitest.NotTheGatesRefusal(response, code, ""); why != "" {
						t.Fatalf("%s %s, want its caller rule's 403 %s", what, why, code)
					}
				}
				requireRefusal("chain "+name, response)
				if delegationKeyCount(t, rig.Database, key) != beforeKeys {
					t.Fatal("forbidden chain claimed a key")
				}
				mounted := rig.Serve(delegationInventoryProbeAt(t, caller, table, route, scene, token, key))
				requireRefusal("mounted "+name, mounted)
				if delegationKeyCount(t, rig.Database, key) != beforeKeys {
					t.Fatal("mounted forbidden route claimed a key")
				}
				if outsideRoster {
					const daemon = "outside-task-grants-daemon"
					rig.Broker.Says(daemon, testserver.LiveDaemonTokenOf(caller.Jkt, scene.Key))
					own := rig.Serve(delegationInventoryProbeAt(t, caller, table, route, scene, daemon, key))
					apitest.RequireDelegationStatus(t, "mounted roster for its proven daemon", own, http.StatusOK)
				}
			} else {
				wantScope := delegationInventoryNeedsScope(route)
				if wantScope {
					if response.Code != http.StatusForbidden || apitest.GateRefusalOf(response).Code != apitest.ReadWalkScopeCode || ran != 0 {
						t.Fatalf("session read's ordinary authority = %d %s, ran=%d; want scope refusal", response.Code, response.Body.String(), ran)
					}
				} else if response.Code != http.StatusNoContent || ran != 1 {
					t.Fatalf("admitted chain = %d %s, ran=%d; want its sentinel once", response.Code, response.Body.String(), ran)
				}
			}
		})
	}

	opened := 0
	live := httptest.NewRecorder()
	dispatchapi.ServerLiveSocketHandlerForTest(rig.Served, func(http.ResponseWriter, *http.Request) { opened++ }).ServeHTTP(live,
		caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil))
	requireDelegationRefusal(t, "live socket chain", live)
	if opened != 0 {
		t.Fatal("delegated token opened a live socket")
	}
	requireDelegationRefusal(t, "mounted live socket", rig.Serve(caller.Presenting(t, http.MethodGet, core.LiveSocketPatternForTest, token, nil)))
	requireDelegationRefusal(t, "mounted document socket", rig.Serve(caller.Presenting(t, http.MethodGet, "/ws/doc/"+scene.Document, token, nil)))
}

func TestDelegationPolicyHoldsRowReadsToComputations(t *testing.T) {
	t.Parallel()
	marked := func(row core.RouteRowForTest) []core.ApiRouteForTest {
		mounted := requestkit.MountRowForTest(row)
		for at := range mounted {
			mounted[at].DelegationRead = true
		}
		return mounted
	}
	rank := core.RouteRowForTest{Method: http.MethodPost, Pattern: "/widget-ranks", Caller: core.CallerRuleForTest{Kind: core.CallerSignedInForTest}, Resource: "widget-ranks", Kind: core.KindComputationForTest}
	t.Run("a computation at both versions", func(t *testing.T) {
		table := marked(rank)
		if faults := access.DelegationPolicyFaults(table); len(faults) != 0 {
			t.Fatalf("faults = %q; want none", faults)
		}
		for _, route := range table {
			if !core.AdmitsDelegationForTest(core.ApiRoutePolicyForTest(route), route.Method) {
				t.Fatalf("%s %s is refused to a delegated token; want it admitted", route.Method, route.Pattern)
			}
		}
	})

	collection := rank
	collection.Pattern, collection.Resource, collection.Kind, collection.Versions = "/widgets", "widgets", core.KindCollectionForTest, core.OnlyV2ForTest
	state := rank
	state.Method, state.Pattern, state.Kind, state.Versions = http.MethodPut, "/widgets/{id}/state", core.KindStateForTest, core.OnlyV2ForTest
	for _, refused := range []struct {
		name, route string
		table       []core.ApiRouteForTest
	}{
		{"a POST collection", "POST /api/v2/widgets", marked(collection)},
		{"a PUT state", "PUT /api/v2/widgets/{id}/state", marked(state)},
	} {
		t.Run(refused.name, func(t *testing.T) {
			faults := access.DelegationPolicyFaults(refused.table)
			if len(faults) != 1 || !strings.HasPrefix(faults[0], refused.route+" ") {
				t.Fatalf("faults = %q; want one naming %s", faults, refused.route)
			}
		})
	}
}

func TestTheDelegationPolicyRefusesAGrantItsRouteCannotHold(t *testing.T) {
	t.Parallel()
	const comments, state, routeFile = "POST /api/v2/widgets/{id}/comments", "PUT /api/v2/widgets/{id}/state", "POST /api/v1/widgets/{id}/comment"
	mounted := func(change func(*core.RouteRowForTest)) core.ApiRouteForTest {
		row := core.RouteRowForTest{
			Method: http.MethodPost, Pattern: "/widgets/{id}/comments", Versions: core.OnlyV2ForTest, Delegation: core.DelegationIssueCommentForTest,
			Body: core.RequestBodyForTest{Kind: core.BodyJSONForTest},
		}
		change(&row)
		return requestkit.MountRowForTest(row)[0]
	}
	resolving := func(change func(*core.RouteRowForTest)) core.ApiRouteForTest {
		return mounted(func(row *core.RouteRowForTest) {
			row.Method, row.Pattern, row.Delegation, row.DelegationState = http.MethodPut, "/widgets/{id}/state", core.DelegationResolveForTest, "resolved"
			row.Body = core.RequestBodyForTest{Kind: core.BodyStateUnionForTest, Arms: map[string]reflect.Type{"open": reflect.TypeFor[struct{}](), "resolved": reflect.TypeFor[struct{}]()}}
			change(row)
		})
	}
	ofRouteFile := func(change func(*core.ApiRouteForTest)) core.ApiRouteForTest {
		route := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v1/widgets/{id}/comment"}, Version: core.ApiV1ForTest}
		change(&route)
		return route
	}
	asStated := func(*core.RouteRowForTest) {}
	for _, test := range []struct {
		name, fault string
		route       core.ApiRouteForTest
	}{
		{"a text answer", "", mounted(asStated)},
		{"a state of several", "", resolving(asStated)},
		{"a route file's text answer", "", ofRouteFile(func(route *core.ApiRouteForTest) { route.Delegation = core.DelegationIssueCommentForTest })},
		{"a route file's computation read", "", ofRouteFile(func(route *core.ApiRouteForTest) { route.DelegationRead, route.StoresNothing = true, true })},
		{"an operation the gate does not know", comments, mounted(func(row *core.RouteRowForTest) { row.Delegation = "widget-comment" })},
		{"a state with no operation", state, resolving(func(row *core.RouteRowForTest) { row.Delegation = "" })},
		{"a write that states a read too", comments, mounted(func(row *core.RouteRowForTest) { row.Kind, row.DelegationRead = core.KindComputationForTest, true })},
		{"a row the decoder does not read", comments, mounted(func(row *core.RouteRowForTest) { row.OfINFRA979 = true })},
		{"no state for a route that takes several", state, resolving(func(row *core.RouteRowForTest) { row.DelegationState = "" })},
		{"a state the route does not declare", state, resolving(func(row *core.RouteRowForTest) { row.DelegationState = "settled" })},
		{"a state for a route that takes none", comments, mounted(func(row *core.RouteRowForTest) { row.DelegationState = "resolved" })},
		{"a route with no JSON body", comments, mounted(func(row *core.RouteRowForTest) { row.Body = core.RequestBodyForTest{} })},
		{"a route file's operation the gate does not know", routeFile, ofRouteFile(func(route *core.ApiRouteForTest) { route.Delegation = "widget-comment" })},
		{"a route file's read of what stores something", routeFile, ofRouteFile(func(route *core.ApiRouteForTest) { route.DelegationRead = true })},
	} {
		t.Run(test.name, func(t *testing.T) {
			faults := access.DelegationPolicyFaults([]core.ApiRouteForTest{test.route})
			if test.fault == "" {
				if len(faults) != 0 {
					t.Fatalf("faults = %q; want none", faults)
				}
				return
			}
			if len(faults) != 1 || !strings.HasPrefix(faults[0], test.fault+" ") {
				t.Fatalf("faults = %q; want one naming %s", faults, test.fault)
			}
		})
	}
}

func TestADelegatedWriteWithTwoForbiddenMembersIsRefusedForTheFirstByName(t *testing.T) {
	t.Parallel()
	data := []byte(`{"target":"role:planner","mentions":[],"body":"A note."}`)
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		err := usecases.DelegationBodyRefusalForTest(core.ApiRouteForTest{Delegation: core.DelegationIssueCommentForTest}, members, data)
		if err == nil || !strings.Contains(err.Error(), `member "mentions" `) {
			t.Fatalf("the refusal of a delegated comment that sends mentions and target = %v, want it to name mentions", err)
		}
	}
}
