//go:build testhooks

package routes_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/testcall"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type probe struct {
	Answer string `json:"answer"`
}

func probeRow(path string, ended routing.Ended) func(*core.Server) core.RouteRow {
	return func(*core.Server) core.RouteRow {
		return core.RouteRow{
			Method: http.MethodGet, Pattern: path, Ended: ended,
			Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Sight: core.SightOwnForAPI, Read: core.ReadNoHistory,
			Description: "Read a made-up probe.", Resource: "made-up-probes", Kind: core.KindReportForAPI,
			Shape: core.RouteShape{Status: http.StatusOK, Response: probe{}},
			Handler: func(w http.ResponseWriter, _ *http.Request) {
				core.WriteJSON(w, http.StatusOK, probe{Answer: "the old handler"})
			},
		}
	}
}

func servedAt(versions routing.Versions, build func(*core.Server) core.RouteRow) func(*core.Server) core.RouteRow {
	return func(s *core.Server) core.RouteRow {
		row := build(s)
		row.Versions = versions
		return row
	}
}

func sent(t *testing.T, server *httptest.Server, request *http.Request) (int, []byte) {
	t.Helper()
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body
}

func withInternalAddress(build func(*core.Server) core.RouteRow) func(*core.Server) core.RouteRow {
	return func(s *core.Server) core.RouteRow {
		row := build(s)
		row.Internal = core.InternalAddress{Programs: []core.Program{core.SecretsBroker}}
		return row
	}
}

// TestOnlyARequestThatATestWroteReachesAnEndedRoute serves made-up rows, each with another side ended,
// and sends each address what a test sends and what a program does. An end of version 2 leaves the
// address of the row under /api/internal, and the link of its /api/v1 answers names no ended route.
// The served probes-ended-both/{probe} matches the address of the ended probes-ended-both/known.
func TestOnlyARequestThatATestWroteReachesAnEndedRoute(t *testing.T) {
	t.Parallel()
	register, _ := apptest.WithRows(
		probeRow("/_test/probes-served", 0), probeRow("/_test/probes-ended-v1", routing.EndedV1),
		probeRow("/_test/probes-ended-v2", routing.EndedV2), probeRow("/_test/probes-ended-both", routing.EndedBoth),
		withInternalAddress(probeRow("/_test/probes-internal", routing.EndedV2)), servedAt(routing.OnlyV1, probeRow("/_test/probes-only-v1", 0)),
		probeRow("/_test/probes-ended-both/{probe}", 0), probeRow("/_test/probes-ended-both/known", routing.EndedBoth),
	)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: register, TestHooks: true})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	server := httptest.NewServer(rig.Handler)
	t.Cleanup(server.Close)
	overTheNetwork := func(method, address, mark string) (int, string) {
		request, err := http.NewRequestWithContext(t.Context(), method, server.URL+address, nil)
		if err != nil {
			t.Fatal(err)
		}
		if mark != "" {
			request.Header.Set(testcall.Header, mark)
		}
		status, body := sent(t, server, apitest.WithPerson(request, apitest.BrokerTestPerson))
		return status, string(body)
	}
	for path, ended := range map[string][]string{
		"/_test/probes-served": nil, "/_test/probes-ended-v1": {"/api/v1"}, "/_test/probes-ended-v2": {"/api/v2"}, "/_test/probes-ended-both": {"/api/v1", "/api/v2"},
		"/_test/probes-internal": {"/api/v2"}, "/_test/probes-ended-both/one": nil, "/_test/probes-ended-both/known": {"/api/v1", "/api/v2"},
	} {
		for root, code := range map[string]string{"/api/v1": "API_V1_ENDED", "/api/v2": "API_ROUTE_ENDED", "/api/internal": ""} {
			address := root + path
			if root == "/api/internal" && path != "/_test/probes-internal" {
				continue
			}
			inProcess := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, address, nil), apitest.BrokerTestPerson))
			if inProcess.Code != http.StatusOK || !strings.Contains(inProcess.Body.String(), "the old handler") {
				t.Errorf("a test's request in the process for %s answered %d %s, want the old handler's answer", address, inProcess.Code, inProcess.Body.String())
			}
			successor := "/api/v2" + path
			if slices.Contains(ended, "/api/v2") {
				successor = "/api/v2"
			}
			if link := inProcess.Header().Get("Link"); root == "/api/v1" && link != apitest.SuccessorLinkOf(successor) {
				t.Errorf("the answer of %s has the link %q, want %q", address, link, apitest.SuccessorLinkOf(successor))
			}
			if status, body := overTheNetwork(http.MethodGet, address, testcall.Value); status != http.StatusOK || !strings.Contains(body, "the old handler") {
				t.Errorf("a marked request for %s answered %d %s, want the old handler's answer", address, status, body)
			}
			for _, mark := range []string{"", "0", "true"} {
				status, body := overTheNetwork(http.MethodGet, address, mark)
				if slices.Contains(ended, root) {
					if status != http.StatusGone || apitest.RefusalCode([]byte(body)) != code {
						t.Errorf("a program's request for the ended %s with the mark %q answered %d %s, want 410 %s", address, mark, status, body, code)
					}
				} else if status != http.StatusOK || !strings.Contains(body, "the old handler") {
					t.Errorf("a program's request for %s, which is served, answered %d %s, want the old handler's answer", address, status, body)
				}
			}
		}
	}
	onlyV1 := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, "/api/v1/_test/probes-only-v1", nil), apitest.BrokerTestPerson))
	if link := onlyV1.Header().Get("Link"); onlyV1.Code != http.StatusOK || link != apitest.SuccessorLinkOf("/api/v2") {
		t.Errorf("a row that only /api/v1 serves answered %d with the link %q, want 200 and the index of /api/v2, since nothing serves its address there", onlyV1.Code, link)
	}
	if status, _ := overTheNetwork(http.MethodHead, "/api/v1/_test/probes-ended-v1", ""); status != http.StatusGone {
		t.Errorf("a program's HEAD of an ended address answered %d, want 410", status)
	}
}

// TestTheServerRefusesAnEndThatEndsNothing ends a route at each version in turn. An end at a version
// that does not serve the route would leave it served in production and named by every list.
func TestTheServerRefusesAnEndThatEndsNothing(t *testing.T) {
	t.Parallel()
	row := func(versions routing.Versions, ended routing.Ended) core.RouteRegistriesForTest {
		return testserver.RegistriesWithRows(servedAt(versions, withInternalAddress(probeRow("/probes", ended))))
	}
	frozen := func(ended routing.Ended) core.RouteRegistriesForTest {
		registries := testserver.RegistriesWithRows()
		(*core.RouteRegistryDeclsForTest(registries.V1Legacy))[0].Ended = ended
		return registries
	}
	for name, one := range map[string]struct {
		registries core.RouteRegistriesForTest
		want       string
	}{
		"a row of both versions at both":       {row(0, routing.EndedBoth), ""},
		"a row of /api/v1 alone at /api/v1":    {row(routing.OnlyV1, routing.EndedV1), ""},
		"a row of /api/v1 alone at /api/v2":    {row(routing.OnlyV1, routing.EndedV2), "GET /api/v1/probes states EndedV2"},
		"a row of /api/v1 alone at both":       {row(routing.OnlyV1, routing.EndedBoth), "GET /api/v1/probes states EndedV2"},
		"a row of /api/v2 alone at /api/v1":    {row(routing.OnlyV2, routing.EndedV1), "GET /api/v2/probes states EndedV1"},
		"a row of /api/internal alone":         {row(routing.OnlyInternal, routing.EndedV2), "GET /api/internal/probes states EndedV2"},
		"a frozen route of /api/v1 at /api/v1": {frozen(routing.EndedV1), ""},
		"a frozen route of /api/v1 at /api/v2": {frozen(routing.EndedV2), " states EndedV2, and it is not served there"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if refusal := apptest.StartRefusal(t, app.ModulesForTest(one.registries), core.Deps{}); (refusal == "") != (one.want == "") || !strings.Contains(refusal, one.want) {
				t.Errorf("the server's start refused %q, want %q", refusal, one.want)
			}
		})
	}
}

// TestAnOperationOfAModuleCanEndAtOneVersion ends a made-up operation under /api/v1, where a program gets
// the 410 and no list names the operation. Its address under /api/v2 stays as it is.
func TestAnOperationOfAModuleCanEndAtOneVersion(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	paints := routing.Bind(testserver.PaintOperation(func(operation *routing.Operation[testserver.PaintInput, testserver.PaintOutput]) {
		operation.Policy.Ended = routing.EndedV1
	}), testserver.Paints, routing.Hooks{
		Project: func(context.Context, routing.PathValues) (string, bool, error) {
			return apitest.BrokerTestProject, false, nil
		},
	})
	composition := app.Build(append(app.Modules(), apptest.Serving("scratch", paints)), rig.Deps())
	mux := http.NewServeMux()
	testcleanup.Add(t, composition.Mount(mux, t.Context()).Wait)
	serve := func(request *http.Request) *httptest.ResponseRecorder {
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, request)
		return answer
	}
	for version, want := range map[int]int{1: http.StatusGone, 2: http.StatusOK} {
		root := fmt.Sprintf("/api/v%d", version)
		address, name := root+"/projects/"+apitest.BrokerTestProject+"/paints", "POST "+root+"/projects/{key}/paints"
		if answer := serve(rig.Request(t, http.MethodPost, address, testserver.Paint{})); answer.Code != http.StatusOK {
			t.Errorf("%s answered a test %d %s, want the handler's 200", address, answer.Code, answer.Body)
		}
		request := rig.Request(t, http.MethodPost, address, testserver.Paint{})
		if answer := serve(request.WithContext(context.WithValue(request.Context(), http.ServerContextKey, &http.Server{}))); answer.Code != want {
			t.Errorf("%s answered a program %d %s, want %d", address, answer.Code, answer.Body, want)
		}
		if listed := slices.Contains(indexedRoutes(t, serve(rig.Request(t, http.MethodGet, root, nil)).Body.Bytes()), name); listed != (want == http.StatusOK) {
			t.Errorf("GET %s names %s: %t", root, name, listed)
		}
		stated := slices.ContainsFunc(api.StampedOperations(api.OpenAPIFile{Path: api.OpenAPIDocumentPathOfForTest(core.ApiVersionForTest(version))}, routesOf(composition)), func(operation humaserve.StampedOperation) bool {
			return "POST "+operation.Route().Pattern == name
		})
		if stated != (want == http.StatusOK) {
			t.Errorf("the document of %s states %s: %t", root, name, stated)
		}
	}
}

func routesOf(composition app.Composition) []core.Route {
	routes := make([]core.Route, len(composition.Routes))
	for index, route := range composition.Routes {
		routes[index] = route.Route
	}
	return routes
}

func ending(names ...string) core.RouteRegistriesForTest {
	ends := func(name string) bool { return len(names) == 0 || slices.Contains(names, name) }
	var rows []func(*core.Server) core.RouteRow
	for _, build := range core.RouteRegistryRowBuildersForTest(core.ApiRegistryForTest) {
		rows = append(rows, func(s *core.Server) core.RouteRow {
			row := build(s)
			for _, route := range requestkit.MountRowForTest(row) {
				switch {
				case !ends(route.Method + " " + route.Pattern):
				case strings.HasPrefix(route.Pattern, "/api/v1"):
					row.Ended |= routing.EndedV1
				case strings.HasPrefix(route.Pattern, "/api/v2"):
					row.Ended |= routing.EndedV2
				}
			}
			return row
		})
	}
	registries := testserver.RegistriesWithRows(rows...)
	declared := *core.RouteRegistryDeclsForTest(registries.V1Legacy)
	for index, route := range declared {
		if ends(route.Method + " " + route.Pattern) {
			declared[index].Ended = routing.EndedV1
		}
	}
	return registries
}

// TestTheDocumentsNameEachServedRouteAndNoEndedOne holds the documents that
// packages/contracts/schemas keeps to the routes of the package: an ended route is in none of them, and
// its address under /api/internal stays.
func TestTheDocumentsNameEachServedRouteAndNoEndedOne(t *testing.T) {
	t.Parallel()
	files, err := testserver.RenderedOpenAPI()
	if err != nil {
		t.Fatal(err)
	}
	named := map[string][]string{}
	for _, file := range files {
		named[file.Path] = documentedRoutes(t, file.Bytes)
	}
	for _, composed := range app.Build(app.Modules(), core.Deps{}).Routes {
		route := composed.Route.Route
		if document := testserver.OpenAPIPathOf(route); slices.Contains(named[document], composed.Key()) == route.HasEnded() {
			t.Errorf("%s names %s: %t, and the route has ended: %t", document, composed.Key(), route.HasEnded(), route.HasEnded())
		}
	}
}

// TestTheAPINamesNoEndedRoute holds each list that a server gives of its own routes to the routes that
// have not ended. It reads each list two times: as it is today, where it names routes of the package, and
// with every route of the package ended, where it names none of them.
func TestTheAPINamesNoEndedRoute(t *testing.T) {
	t.Parallel()
	ended := endedNames(app.Build(app.ModulesForTest(ending()), core.Deps{}).Routes)
	left := func(name string) bool { return !ended[name] }
	today := routesNamed(t, core.PackageRegistriesForTest())
	for list, names := range routesNamed(t, ending()) {
		if names = slices.DeleteFunc(names, left); len(names) > 0 {
			t.Errorf("%s names %d ended routes, %q among them", list, len(names), names[0])
		}
		if len(slices.DeleteFunc(today[list], left)) == 0 {
			t.Errorf("%s names no route of the package today, so it cannot show that an ended one leaves it", list)
		}
	}
}

// TestNoRefusalOfAnEndedRouteAloneExplainsItsCode gives a made-up row a refusal that no other row has.
// `envoy-dispatch problem-types` explains each code from these refusals.
func TestNoRefusalOfAnEndedRouteAloneExplainsItsCode(t *testing.T) {
	t.Parallel()
	own := apicode.Refusal{Condition: apicode.InterruptTurnInvalid, Code: apicode.SessionIDInput}
	for ended, want := range map[routing.Ended]bool{0: true, routing.EndedV1: true, routing.EndedV2: false} {
		registries := testserver.RegistriesWithRows(func(s *core.Server) core.RouteRow {
			row := probeRow("/probes", ended)(s)
			row.Refusals = []apicode.Refusal{own}
			return row
		})
		refusals := api.V2RowRefusals(routesOf(app.Build(app.ModulesForTest(registries), core.Deps{})))
		if slices.Contains(refusals, own) != want {
			t.Errorf("the refusals of a server name that of a row with Ended %d: %t, want %t", ended, !want, want)
		}
	}
}

var namedRoute = regexp.MustCompile(`\b(GET|POST|PUT|PATCH|DELETE) (/api/v[12]/[^\s,;)]*[^\s,;.)])`)

func routesNamed(t *testing.T, registries core.RouteRegistriesForTest) map[string][]string {
	t.Helper()
	lists := map[string][]string{}
	routes := routesOf(app.Build(app.ModulesForTest(registries), core.Deps{}))
	for _, version := range []int{1, 2} {
		var printed bytes.Buffer
		if err := api.WriteRouteIndexOf(&printed, version, routes); err != nil {
			t.Fatal(err)
		}
		lists[fmt.Sprintf("envoy-dispatch routes of version %d", version)] = indexedRoutes(t, printed.Bytes())
	}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Register: app.MountTableForTest(registries)})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.BrokerTestPerson, "full", "")
	read := func(address string) []byte {
		answer := rig.Serve(apitest.WithPerson(httptest.NewRequest(http.MethodGet, address, nil), apitest.BrokerTestPerson))
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s answered %d %s", address, answer.Code, answer.Body.String())
		}
		return answer.Body.Bytes()
	}
	lists["GET /api/v1"], lists["GET /api/v2"] = indexedRoutes(t, read("/api/v1")), indexedRoutes(t, read("/api/v2"))
	lists["GET /api/v2/openapi"] = documentedRoutes(t, read("/api/v2/openapi"))
	for _, action := range apitest.DecodeAnswer[core.PageForTest[core.GoingActionV2ForTest]](t, read("/api/v2/going-actions")).Items {
		for _, route := range action.Routes {
			lists["GET /api/v2/going-actions"] = append(lists["GET /api/v2/going-actions"], route.Method+" "+route.Pattern)
		}
	}
	for list, refusal := range map[string]string{
		"the refusal of a results token": rig.Served.ResultsRefusal, "the refusal of a deploys token": rig.Served.DeploysRefusal,
		"the refusal of an approve token": rig.Served.ApproveRefusal, "the refusal of a read-only token": rig.Served.ReadOnlyRefusal,
		"the refusal of Legion's publisher": rig.Served.PublisherRefusal,
	} {
		for _, route := range namedRoute.FindAllStringSubmatch(refusal, -1) {
			lists[list] = append(lists[list], route[1]+" "+route[2])
		}
	}
	return lists
}

func indexedRoutes(t *testing.T, body []byte) []string {
	t.Helper()
	var index struct {
		Routes, Items []struct{ Method, Path string }
	}
	if err := json.Unmarshal(body, &index); err != nil {
		t.Fatalf("decode the index of the API: %v", err)
	}
	var names []string
	for _, route := range slices.Concat(index.Routes, index.Items) {
		names = append(names, route.Method+" "+route.Path)
	}
	return names
}

func documentedRoutes(t *testing.T, document []byte) []string {
	t.Helper()
	var described struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(document, &described); err != nil {
		t.Fatalf("decode the document of the API: %v", err)
	}
	var names []string
	for path, item := range described.Paths {
		for method := range item {
			names = append(names, strings.ToUpper(method)+" "+path)
		}
	}
	return names
}

// TestAReadOfSeveralRecordsThatNamesAnEndedReadEndsWhole sends what a program sends and what a test does.
// An open page of an older build offers a reload when the whole answer is a 410, and takes a refused
// member for a record that is gone.
func TestAReadOfSeveralRecordsThatNamesAnEndedReadEndsWhole(t *testing.T) {
	t.Parallel()
	const (
		summary, issue  = "GET /api/v1/issues/{key}/summary", "GET /api/v2/issues/{key}"
		served, unknown = "/api/v1/projects/SEEN/architecture", "/api/v1/no-such-route"
	)
	rig := testserver.NewOperationRig(t)
	mux := http.NewServeMux()
	background := api.ServerBackgroundForTest(app.MountTableForTest(ending(summary, issue))(mux, t.Context(), rig.Deps()))
	testcleanup.Add(t, background.Wait)
	get := func(byAProgram bool, version string, reads ...string) (*httptest.ResponseRecorder, []graph.ReferenceReadForTest) {
		request := apitest.WithPerson(httptest.NewRequest(http.MethodGet, apitest.ReferenceReadsOf(version, reads...)+"&limit=1", nil), "alice")
		if byAProgram {
			request = request.WithContext(context.WithValue(request.Context(), http.ServerContextKey, &http.Server{}))
		}
		answer := httptest.NewRecorder()
		mux.ServeHTTP(answer, request)
		var page core.PageForTest[graph.ReferenceReadForTest]
		if err := json.Unmarshal(answer.Body.Bytes(), &page); err != nil || len(page.Items) == 0 {
			page.Items = make([]graph.ReferenceReadForTest, 1)
		}
		return answer, page.Items
	}
	for _, tc := range []struct{ version, code, route, read string }{
		{"v1", "API_V1_ENDED", summary, "/api/v1/issues/SEEN-1/summary"},
		{"v2", "API_ROUTE_ENDED", summary, "/api/v1/issues/SEEN-1/summary"},
		{"v2", "API_ROUTE_ENDED", issue, "/api/v2/issues/SEEN-1?exclude=artifacts"},
	} {
		for _, reads := range [][]string{{tc.read}, {served, tc.read}} {
			if answer, _ := get(true, tc.version, reads...); answer.Code != http.StatusGone || apitest.RefusalCode(answer.Body.Bytes()) != tc.code ||
				!strings.Contains(answer.Body.String(), tc.route) || answer.Header().Get("Cache-Control") != "no-store" {
				t.Errorf("%s: a program's read of %q answered %d %s with the header Cache-Control %q, want 410 %s that names %s, and no-store",
					tc.version, reads, answer.Code, answer.Body, answer.Header().Get("Cache-Control"), tc.code, tc.route)
			}
		}
		if answer, members := get(false, tc.version, tc.read); members[0].Status != http.StatusOK || !strings.Contains(string(members[0].Body), `"SEEN-1"`) {
			t.Errorf("%s: a test's read of %s answered %d %s, want the issue SEEN-1", tc.version, tc.read, answer.Code, answer.Body)
		}
		answer, members := get(true, tc.version, unknown, served)
		if members[0].Status != http.StatusBadRequest || strings.Contains(string(members[0].Body), tc.route+",") || !strings.Contains(string(members[0].Body), "GET /api/v1/comments/{id},") {
			t.Errorf("%s: a program's read of %s answered %d %s, want a 400 of that member that names the served reads and not %s", tc.version, unknown, answer.Code, answer.Body, tc.route)
		}
	}
}

// TestAnEndedRouteStillAnswersInsideTheServer ends the routes of an issue that the command bar calls.
func TestAnEndedRouteStillAnswersInsideTheServer(t *testing.T) {
	t.Parallel()
	rig := testserver.NewOperationRig(t)
	serve := func(registries core.RouteRegistriesForTest) testserver.GoingRun {
		background := api.ServerBackgroundForTest(app.MountTableForTest(registries)(http.NewServeMux(), t.Context(), rig.Deps()))
		testcleanup.Add(t, background.Wait)
		return testserver.NewGoingRun(t, background)
	}
	before, after := serve(core.PackageRegistriesForTest()), serve(ending("GET /api/v2/issues/{key}", "PATCH /api/v2/issues/{key}"))
	for method, body := range map[string]string{http.MethodGet: "", http.MethodPatch: `{"title":"Renamed"}`} {
		answer, want := after.Call(t.Context(), method, "/api/v2/issues/SEEN-1", body), before.Call(t.Context(), method, "/api/v2/issues/SEEN-1", body)
		if answer.Status == http.StatusNotFound || answer.Status != want.Status || string(answer.Body) != string(want.Body) {
			t.Errorf("the command bar's %s of the issue answered %d %s, want %d %s, as before the route ended", method, answer.Status, answer.Body, want.Status, want.Body)
		}
	}
}
