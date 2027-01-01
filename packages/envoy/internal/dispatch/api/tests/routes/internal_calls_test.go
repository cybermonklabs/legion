//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	internalRoutesDir  = "../../testdata/internal-routes"
	internalCallsLimit = 31
)

// TestTheInternalCallsAreFewAndEachNamesItsPrograms holds the routes under /api/internal to the files
// of testdata/internal-routes/, one empty file for each, named as those of testdata/v1-routes/, so that
// two pull requests that add different calls change different files. The document of the calls is beside
// the limit.
func TestTheInternalCallsAreFewAndEachNamesItsPrograms(t *testing.T) {
	t.Parallel()
	listed, served := listedRoutes(t, routeList{dir: internalRoutesDir, root: core.InternalPrefix}), servedRoutes(t, core.InternalPrefix)
	for _, name := range served {
		if !slices.Contains(listed, name) {
			t.Errorf("%s is served and no file lists it: add the empty file testdata/internal-routes/%s", name, url.PathEscape(name))
		}
	}
	for _, name := range listed {
		if !slices.Contains(served, name) {
			t.Errorf("%s is listed and not served: delete testdata/internal-routes/%s", name, url.PathEscape(name))
		}
	}
	calls := slices.DeleteFunc(slices.Clone(served), func(name string) bool { return name == "GET "+api.OpenAPIInternalPath })
	if len(calls) == 0 || len(calls) > internalCallsLimit {
		t.Errorf("/api/internal holds %d calls, want 1 to %d: a new call takes the place of one that goes", len(calls), internalCallsLimit)
	}
	for _, route := range composed(t, apptest.WithoutTestHooks()) {
		if !route.Route.AtInternal() {
			continue
		}
		call := route.Method() + " " + route.Pattern()
		if len(route.Route.Internal.Programs) == 0 {
			t.Errorf("%s names no program that it is for", call)
		}
		if held, want := core.PatternWildcards(route.Pattern()), core.PatternWildcards(route.Route.RowAddress().Pattern); !slices.Equal(held, want) {
			t.Errorf("%s holds the path values %v, want those of its row, by which its project, its sight and its digest are found: %v", call, held, want)
		}
	}
}

var otherMethod = map[string]string{
	http.MethodGet: http.MethodGet, http.MethodPost: http.MethodPut, http.MethodPut: http.MethodPatch,
	http.MethodPatch: http.MethodDelete, http.MethodDelete: http.MethodPost,
}

func respelled(pattern string) string {
	segments := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	for at, segment := range segments {
		if !strings.HasPrefix(segment, "{") {
			segments[at] = "moved-" + segment
		}
	}
	return "/" + strings.Join(segments, "/")
}

// TestARowKeepsItsRulesAtItsInternalAddress gives each row of /api/v2 an internal address of another
// method and spelling, and holds the rules that Dispatch finds by a route's address to the same answers there.
// It leaves out the one that stands at a public address alone: the kept answer of a document's own remover.
func TestARowKeepsItsRulesAtItsInternalAddress(t *testing.T) {
	t.Parallel()
	served := api.RegisterForTest(http.NewServeMux(), t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
	var table []core.ApiRouteForTest
	moved := map[string]string{}
	for _, row := range api.ServerRouteRowsForTest(served) {
		if row.Versions == core.OnlyInternal || row.CallerIntrospection {
			continue
		}
		row.Internal = core.InternalAddress{Programs: []core.Program{"a program of the test"}, Method: otherMethod[row.Method], Pattern: respelled(row.Pattern)}
		mounts := requestkit.MountRowForTest(row)
		public, internal := mounts[len(mounts)-2], mounts[len(mounts)-1]
		public.Ref, internal.Ref = core.RouteRef{Index: len(moved)}, core.RouteRef{Index: len(moved)}
		name := row.Method + " " + row.Pattern
		if want := core.InternalPrefix + respelled(row.Pattern); internal.Pattern != want || internal.Method != otherMethod[row.Method] || internal.Version != core.ApiV2ForTest {
			t.Fatalf("%s stands at %s %s of version %d, want %s %s of version 2", name, internal.Method, internal.Pattern, internal.Version, otherMethod[row.Method], want)
		}
		moved[internal.Method+" "+internal.Pattern] = public.Method + " " + public.Pattern
		table = append(table, public, internal)

		one := []core.ApiRouteForTest{internal}
		for what, refused := range map[string][]string{
			"its sight class":               usecases.SightClassRefusalsForTest(one),
			"the issue that it targets":     requestkit.MisplacedIssueTargetsForTest(one),
			"what its kept answer names":    api.UnstatedKeptAnswersForTest(one),
			"the id that its path resolves": api.UndecidedIDRoutesForTest(one),
		} {
			if len(refused) > 0 {
				t.Errorf("%s loses %s at its internal address: %s", name, what, strings.Join(refused, "; "))
			}
		}
		if got, want := usecases.KeptAnswerOf(internal), usecases.KeptAnswerOf(public); got != want {
			t.Errorf("%s names %v in its kept answer at its internal address, want %v", name, got, want)
		}
		if got, want := api.ServerHeldByTheHiddenTargetCheckForTest(served, internal), api.ServerHeldByTheHiddenTargetCheckForTest(served, public); got != want {
			t.Errorf("%s hides a row that its caller may not see: %t at its internal address, want %t", name, got, want)
		}
		if got, want := usecases.DocumentRowOfForTest(internal), usecases.DocumentRowOfForTest(public); got != want {
			t.Errorf("%s holds its document by %v at its internal address, want %v", name, got, want)
		}
		if internal.ProjectOf != public.ProjectOf {
			t.Errorf("%s finds its project by %v at its internal address, want %v", name, internal.ProjectOf, public.ProjectOf)
		}
	}
	brokers := api.ServerMountBrokerReplaysForTest(served, table)
	relayed := 0
	for internal, public := range moved {
		if brokers[public] {
			relayed++
		}
		if brokers[internal] != brokers[public] {
			t.Errorf("%s keeps the broker's refusals: %t at its internal address, want %t", public, brokers[internal], brokers[public])
		}
	}
	if relayed == 0 {
		t.Error("no row of the table relays the broker, so its rule was not compared")
	}
}

func (mount callerMount) targetAt(pattern, target string) string {
	values := mount.pathValues(target)
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		if name, wildcard := strings.CutPrefix(segment, "{"); wildcard {
			segments[at] = url.PathEscape(values[strings.TrimSuffix(name, "}")])
		}
	}
	moved := strings.Join(segments, "/")
	if _, query, asked := strings.Cut(target, "?"); asked {
		moved += "?" + query
	}
	return moved
}

// TestASecondAddressAnswersEachCallerAsThePublicOne sends the valid request of each row that has both
// addresses to the internal one, as each kind of caller, and holds the answer to the one that is
// recorded for the public address.
func TestASecondAddressAnswersEachCallerAsThePublicOne(t *testing.T) {
	t.Parallel()
	if *captureCallerAnswers {
		t.Skip("a capture is the walk of TestTheRouterRefusesEveryCallerItsRuleDoesNotAdmit alone")
	}
	mounts, requests, want := sharedCallerParts(t)
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	compared := 0
	for _, route := range apptest.ReadOnlyTable() {
		if !route.AtSecondAddress() {
			continue
		}
		method, pattern := route.KeyedAddress()
		at := slices.IndexFunc(mounts, func(mount callerMount) bool { return mount.method == method && mount.pattern == pattern })
		if at < 0 {
			t.Fatalf("no server mounts %s %s, the public address of %s %s", method, pattern, route.Method, route.Pattern)
		}
		public := mounts[at]
		for _, server := range callerServers {
			if !server.sends(public) {
				continue
			}
			compared++
			t.Run(route.Method+" "+route.Pattern+", "+server.String(), func(t *testing.T) {
				t.Parallel()
				newWorld := newCallerWrites
				if method == http.MethodGet {
					newWorld = newCallerReads
				}
				world := newWorld(t, server, service, iap, callerQuiet)
				run := &callerRun{want: want, held: map[callerRow]bool{}, failures: map[string][]string{}, counts: map[string]map[string]int{},
					reached: map[callerReach]bool{}, moved: func(send callerSend) callerSend {
						send.method, send.target = route.Method, public.targetAt(route.Pattern, send.target)
						return send
					}}
				run.Answers(t, world, public, requests[public.Name()](t, world, public))
				for pass, failures := range run.failures {
					for _, failure := range failures {
						t.Errorf("at the internal address, %s: %s", pass, failure)
					}
				}
				if len(run.held) == 0 {
					t.Error("no answer was compared")
				}
			})
		}
	}
	if compared == 0 {
		t.Error("no row has an internal address beside its public one")
	}
}

func readDocument(t *testing.T, mux http.Handler, path string) map[string]map[string]map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s answered %d %s", path, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}](t, response).Paths
}

func TestTheInternalCallsStandInTheirOwnDocumentAlone(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	served := api.RegisterForTest(mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}})
	const document = core.InternalPrefix + "/openapi"
	programs := map[string][]string{}
	for path, operations := range readDocument(t, mux, document) {
		for method, operation := range operations {
			call := strings.ToUpper(method) + " " + path
			programs[call] = nil
			named, _ := operation["x-programs"].([]any)
			for _, program := range named {
				programs[call] = append(programs[call], fmt.Sprint(program))
			}
		}
	}
	for _, call := range servedRoutes(t, core.InternalPrefix) {
		if named, entry := programs[call]; !entry || len(named) == 0 {
			t.Errorf("%s is served, and its entry in GET %s (there: %t) names the programs %q, want an entry with one at least: "+
				"a row states them in Internal, a mount in api/internal_mounts.go", call, document, entry, named)
		}
	}
	for _, route := range api.ServerRoutesForTest(served) {
		if call := route.Method + " " + route.Pattern; route.AtInternal() && fmt.Sprint(programs[call]) != fmt.Sprint(route.Internal.Programs) {
			t.Errorf("GET %s names the programs %q for %s, want those of its row: %q", document, programs[call], call, route.Internal.Programs)
		}
	}
	if served := servedRoutes(t, core.InternalPrefix); len(programs) != len(served) {
		t.Errorf("GET %s describes %v, want each address that is served and no other: %v", document, slices.Sorted(maps.Keys(programs)), served)
	}

	public := readDocument(t, mux, requestkit.OpenAPIV2Path)
	for path := range public {
		if strings.HasPrefix(path, core.InternalPrefix) {
			t.Errorf("the public document describes %s", path)
		}
	}
	if _, advertised := public["/api/v2/issues/{key}/runs/{run}/reports"]["put"]; !advertised {
		t.Error("the public document leaves out PUT /api/v2/issues/{key}/runs/{run}/reports, which a daemon looks for there before it starts a worker")
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v2", nil))
	var index struct {
		Items []struct {
			Path string `json:"path"`
		} `json:"items"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &index); err != nil || len(index.Items) == 0 {
		t.Fatalf("GET /api/v2 answered %d %s (%v)", response.Code, response.Body.String(), err)
	}
	for _, entry := range index.Items {
		if strings.HasPrefix(entry.Path, core.InternalPrefix) {
			t.Errorf("GET /api/v2 lists %s", entry.Path)
		}
	}
}

var oldDaemonCalls = []string{
	"GET /api/v1/artifacts/{id}",
	"GET /api/v1/artifacts/{id}/changes",
	"GET /api/v1/artifacts/{id}/reviews",
	"GET /api/v1/artifacts/{id}/versions/{number}",
	"GET /api/v1/asks/{id}",
	"GET /api/v1/comments/{id}",
	"GET /api/v1/events/log",
	"GET /api/v1/github/app-installation/{owner}/{repo}",
	"GET /api/v1/issues",
	"GET /api/v1/issues/{key}",
	"GET /api/v1/issues/{key}/artifacts",
	"GET /api/v1/issues/{key}/artifacts/{slug}/text",
	"GET /api/v1/issues/{key}/events",
	"GET /api/v1/issues/{key}/handoffs/{phase}/latest",
	"GET /api/v1/issues/{key}/messages/{id}",
	"GET /api/v1/issues/{key}/results",
	"GET /api/v1/projects",
	"GET /api/v1/projects/{key}/legion/daemon",
	"GET /api/v1/whoami",
	"DELETE /api/v1/issues/{key}/claim",
	"PATCH /api/v1/issues/{key}",
	"POST /api/v1/comments/{id}/reply",
	"POST /api/v1/issues/{key}/artifacts",
	"POST /api/v1/issues/{key}/comments",
	"POST /api/v1/issues/{key}/handoffs/{phase}",
	"POST /api/v1/issues/{key}/messages",
	"POST /api/v1/messages/{id}/reply",
	"POST /api/v1/projects/{key}/delivery-rank",
	"PUT /api/v1/issues/{key}/attestations/{generation}/{task}/{attester}/{place}",
	"PUT /api/v1/issues/{key}/design-gates",
	"PUT /api/v1/issues/{key}/plans/{id}",
	"PUT /api/v1/issues/{key}/steps/{id}",
	"PUT /api/v1/issues/{key}/steps/{id}/commit-set",
	"PUT /api/v1/issues/{key}/steps/{id}/experiment",
	"PUT /api/v1/issues/{key}/steps/{id}/rating",
	"PUT /api/v1/projects/{key}/controller",
	"PUT /api/v1/projects/{key}/gated-steps",
	"GET /api/v2/issues/{key}",
	"GET /api/v2/legion/admission-blocks",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge",
	"POST /api/v2/issues/{key}/status-writes",
	"POST /api/v2/projects/{key}/legion-outages",
	"PUT /api/v2/issues/{key}/role-holder-session-set",
}

// TestTheOldDaemonsCallsAreServed holds the server to every route that the four builds of the daemons
// from before the new workflow call, read from their source. A route leaves the list when none of these
// daemons runs.
func TestTheOldDaemonsCallsAreServed(t *testing.T) {
	t.Parallel()
	var served []string
	for _, route := range composed(t, apptest.WithoutTestHooks()) {
		served = append(served, route.Method()+" "+route.Pattern())
	}
	for _, row := range routing.All() {
		served = append(served, row.Method+" "+row.Pattern)
	}
	for _, call := range oldDaemonCalls {
		if !slices.Contains(served, call) {
			t.Errorf("%s is not served, and a daemon from before the new workflow calls it", call)
		}
	}
}
