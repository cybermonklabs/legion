//go:build testhooks

package routes_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type listedReadQuery struct {
	Project *string `query:"project"`
	Issue   *string `query:"issue"`
}

type listedHoldQuery struct {
	Hold      string  `query:"hold" enum:"claim,subscription"`
	Issue     *string `query:"issue"`
	SessionID *string `query:"session_id"`
}

func listedReadRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/made-up-reads", Versions: core.OnlyV2ForAPI, Description: "Read one of two things.",
		Resource: "made-up-reads", Kind: core.KindReportForAPI, Query: listedReadQuery{}, By: core.CaseChoice{Sent: []string{"project", "issue"}},
		Cases: core.Cases{
			"project": {Entry: testserver.RegisteredRow(s, http.MethodGet, "/projects/{key}/labels"), Path: map[string]string{"key": "project"}},
			"issue":   {Entry: testserver.RegisteredRow(s, http.MethodGet, "/issues/{key}/role-holder-set"), Path: map[string]string{"key": "issue"}},
		},
		Shape: core.RouteShape{Status: http.StatusOK, Response: map[string]any{}}, RefusalForm: core.RefusalProblem,
	}
}

func listedHoldRow(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/made-up-holds", Versions: core.OnlyV2ForAPI, Description: "End one of two holds.",
		Resource: "made-up-holds", Kind: core.KindSingletonForAPI, Query: listedHoldQuery{}, By: core.CaseChoice{Value: "hold"},
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Cases: core.Cases{
			"claim": {Entry: testserver.RegisteredRow(s, http.MethodDelete, "/issues/{key}/claim"), Path: map[string]string{"key": "issue"}},
			"subscription": {Entry: testserver.RegisteredRow(s, http.MethodDelete, "/issues/{key}/subscribers/{session_id}"),
				Path: map[string]string{"key": "issue", "session_id": "session_id"}},
		},
		Shape: core.RouteShape{Status: http.StatusOK, Response: core.ClaimAnswer{}}, RefusalForm: core.RefusalProblem,
	}
}

func registerBeside(rows ...func(*core.Server) core.RouteRow) testserver.RegisterServer {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) *api.ServerForTest {
		return api.RegisterWithForTest(mux, lifetime, deps, testserver.RegistriesWithRows(rows...))
	}
}

type runAnswer struct {
	status            int
	body, contentType string
	etag              string
}

func askedByARun(t *testing.T, calls http.Handler, method, target string) runAnswer {
	t.Helper()
	answer := httptest.NewRecorder()
	calls.ServeHTTP(answer, apitest.NewDispatchRequest(t, method, target, nil, "alice"))
	return runAnswer{status: answer.Code, body: answer.Body.String(), contentType: answer.Header().Get("Content-Type"), etag: answer.Header().Get("ETag")}
}

type listedCase struct {
	name                       string
	method, public             string
	listed, entry              string
	neighbour, neighbourBroken string
	outside                    string
	entryAddress, caseAddress  goingtools.Address
	calls                      func(*api.ServerForTest) http.Handler
}

func listedCases(issue string) []listedCase {
	return []listedCase{
		{
			name: "a read", method: http.MethodGet, public: "/api/v2/made-up-reads",
			listed: "/api/v2/made-up-reads?project=LISTS", entry: "/api/v2/projects/LISTS/labels",
			neighbour: "/api/v2/made-up-reads?issue=" + issue, neighbourBroken: "/api/v2/made-up-reads?issue=",
			outside:      "/api/v2/issues/" + issue + "/role-holder-set",
			entryAddress: goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/projects/{key}/labels"},
			caseAddress:  goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/made-up-reads", Case: "project"},
			calls:        func(served *api.ServerForTest) http.Handler { return *api.ServerAgentReadsForTest(served) },
		},
		{
			name: "a write", method: http.MethodDelete, public: "/api/v2/made-up-holds",
			listed: "/api/v2/made-up-holds?hold=claim&issue=" + issue, entry: "/api/v2/issues/" + issue + "/claim",
			neighbour:       "/api/v2/made-up-holds?hold=subscription&session_id=ses_1&issue=" + issue,
			neighbourBroken: "/api/v2/made-up-holds?hold=subscription&issue=" + issue,
			outside:         "/api/v2/issues/" + issue + "/subscribers/ses_1",
			entryAddress:    goingtools.Address{Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim"},
			caseAddress:     goingtools.Address{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim"},
			calls:           func(served *api.ServerForTest) http.Handler { return *api.ServerGoingWritesForTest(served) },
		},
	}
}

// A run of the command bar reaches the case of an address that its list names, by the entry or by
// the address with the case. Another case of that address answers it as an address outside the
// list does, whatever else is wrong with the request.
func TestARunOfTheCommandBarReachesTheListedCaseAlone(t *testing.T) {
	t.Parallel()
	server, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: registerBeside(listedReadRow, listedHoldRow)})
	issue := testserver.CreateTestIssue(t, server, "LISTS", "Listed calls")
	for _, tc := range listedCases(issue) {
		route := routeServedAt(t, served, tc.method, tc.public)
		handler := api.ServerRouteHandlerForTest(served, route)
		lists := map[string]http.Handler{"the lists of the server": tc.calls(served)}
		for form, address := range map[string]goingtools.Address{"a list with the entry": tc.entryAddress, "a list with the address and the case": tc.caseAddress} {
			mux := http.NewServeMux()
			going.CallList{address: true}.Mount(mux, route, handler)
			lists[form] = mux
		}
		for form, calls := range lists {
			t.Run(tc.name+" by "+form, func(t *testing.T) {
				want := askedByARun(t, server, tc.method, tc.entry)
				if got := askedByARun(t, calls, tc.method, tc.listed); got != want || got.status != http.StatusOK {
					t.Errorf("%s %s answered %+v, want what its entry answers, %+v", tc.method, tc.listed, got, want)
				}
				outside := askedByARun(t, calls, tc.method, tc.outside)
				if outside.status != http.StatusNotFound {
					t.Fatalf("%s %s answered %+v, so it is no address outside the list", tc.method, tc.outside, outside)
				}
				for _, neighbour := range []string{tc.neighbour, tc.neighbourBroken} {
					if got := askedByARun(t, calls, tc.method, neighbour); got != outside {
						t.Errorf("%s %s answered %+v, want what an address outside the list answers, %+v", tc.method, neighbour, got, outside)
					}
				}
			})
		}
		for _, neighbour := range []string{tc.neighbour, tc.neighbourBroken} {
			if got := askedByARun(t, handler, tc.method, neighbour); got.contentType == "text/plain; charset=utf-8" {
				t.Errorf("%s %s answered a caller who is no run %+v, which only a run's list may", tc.method, neighbour, got)
			}
		}
		mux := http.NewServeMux()
		going.CallList{goingtools.Address{Method: tc.method, Pattern: tc.public}: true}.Mount(mux, route, handler)
		if got := askedByARun(t, mux, tc.method, tc.listed); got.status != http.StatusNotFound {
			t.Errorf("a list with %s %s and no case answered its case %+v, want it unreached", tc.method, tc.public, got)
		}
	}
}

// A case that the route looked up is outside the list too where the caller may not have it: a run gets
// the answer of an address outside the list, and not the refusal that its token gets at the route.
func TestARunIsToldOfNoLookedUpCaseOutsideItsList(t *testing.T) {
	t.Parallel()
	rig := newLookUpRig(t)
	const address = "/api/v2/made-up-posts"
	listed := requestkit.MountRowForTest(core.RouteRowForTest{Method: http.MethodPost, Pattern: "/made-up-posts", Versions: core.OnlyV2ForAPI,
		Cases: core.Cases{"note": {Entry: rig.entries[0]}, "vote": {Entry: rig.entries[1]}}})[0]
	calls := http.NewServeMux()
	going.CallList{goingtools.Address{Method: http.MethodPost, Pattern: address, Case: "note"}: true}.Mount(calls, listed, rig.Handler.ServeHTTP)
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	rig.Broker.Says(token, apitest.ResultsOnlyToken(caller.Jkt, repeatsOpen))
	send := func(handler http.Handler, id string) *httptest.ResponseRecorder {
		t.Helper()
		request := caller.Presenting(t, http.MethodPost, address, token, map[string]any{"id": id, "text": "Hello."})
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		return answer
	}
	requireRefused(t, "a token for results at a vote of the route", send(rig.Handler, openVote), http.StatusForbidden, "RESULTS_ONLY_TOKEN")
	if answer := send(calls, openNote); answer.Code != http.StatusOK {
		t.Errorf("a run at the listed case: answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	outside := httptest.NewRecorder()
	http.NotFound(outside, httptest.NewRequest(http.MethodPost, address, nil))
	if answer := send(calls, openVote); answer.Code != outside.Code || answer.Body.String() != outside.Body.String() {
		t.Errorf("a run at a case outside its list: answered %d %s, want what an address outside the list answers, %d %s",
			answer.Code, answer.Body.String(), outside.Code, outside.Body.String())
	}
}

// A plan that an issue has moved past is refused at a case as at the entry's own address, and a case
// outside the list with no code, as an address outside it is.
func TestAPlansWriteAtACaseIsAnsweredAsAtItsEntry(t *testing.T) {
	t.Parallel()
	server, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: registerBeside(listedReadRow, listedHoldRow)})
	issue := testserver.CreateTestIssue(t, server, "PLANS", "Planned calls")
	write := func(path string) (agentwire.CallAnswer, apicode.Code) {
		t.Helper()
		caller := core.ResolvedCaller{Actor: model.BrowserActor("alice"), Human: true}
		answer, code, busy := going.Of(served.Server).ServeGoingWrite(t.Context(), caller, goingplan.Call{Method: http.MethodDelete, Path: path},
			&core.GoingRouteMutation{Item: issue, Fields: []string{"claim"}, Sequence: new(0)})
		if busy != 0 {
			t.Fatalf("DELETE %s is to be sent again in %s", path, busy)
		}
		return answer, code
	}
	for _, row := range []struct {
		name, at, own string
		status        int
		code          apicode.Code
	}{
		{"the listed case", "/api/v2/made-up-holds?hold=claim&issue=" + issue, "/api/v2/issues/" + issue + "/claim", http.StatusConflict, apicode.IssueChanged},
		{"its neighbour", "/api/v2/made-up-holds?hold=subscription&session_id=ses_1&issue=" + issue, "/api/v2/issues/" + issue + "/subscribers/ses_1", http.StatusNotFound, apicode.Code{}},
	} {
		got, code := write(row.at)
		want, wantCode := write(row.own)
		if got.Status != want.Status || string(got.Body) != string(want.Body) || code != wantCode {
			t.Errorf("%s answered %d %s %s, want what its entry's own address answers, %d %s %s",
				row.name, got.Status, code.Name(), got.Body, want.Status, wantCode.Name(), want.Body)
		}
		if got.Status != row.status || code != row.code {
			t.Errorf("%s answered %d %s, want %d %s", row.name, got.Status, code.Name(), row.status, row.code.Name())
		}
	}
}

func routeServedAt(t *testing.T, served *api.ServerForTest, method, pattern string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range testserver.ServedRoutes(served) {
		if route.Method == method && route.Pattern == pattern {
			return route
		}
	}
	t.Fatalf("the server serves no %s %s", method, pattern)
	return core.ApiRouteForTest{}
}

// An entry that a list names holds the plan's own refusals, so it needs to be known by each name
// that the list may give it, and a neighbour by none.
func TestAnEntryIsInACallListByEachOfItsNames(t *testing.T) {
	t.Parallel()
	route := requestkit.MountRowForTest(listedHoldRow(&core.Server{}))[0]
	for _, entry := range route.Entries {
		for list, want := range map[goingtools.Address]bool{
			{Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim"}:              entry.Name == "claim",
			{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim"}:    entry.Name == "claim",
			{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds"}:                   false,
			{Method: http.MethodPost, Pattern: "/api/v2/made-up-holds", Case: "claim"}:      false,
			{Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim", Case: "one"}: false,
		} {
			if got := (going.CallList{list: true}).Holds(entry.Route); got != want {
				t.Errorf("a list with %s holds the entry of %s: %t, want %t", list, entry.Name, got, want)
			}
		}
	}
}

// A route can stand under /api/internal too, where only the programs of Dispatch call it. A list that
// names a case at /api/v2 gives a run nothing there.
func TestACallListReachesNoCaseAtASecondAddress(t *testing.T) {
	t.Parallel()
	row := listedHoldRow(&core.Server{})
	row.Internal = core.InternalAddress{Programs: []core.Program{"a program of the test"}}
	routes := requestkit.MountRowForTest(row)
	if len(routes) != 2 || routes[0].AtInternal() || !routes[1].AtSecondAddress() {
		t.Fatalf("the row stands at %d addresses, want one at /api/v2 and one under /api/internal", len(routes))
	}
	public, internal := http.MethodDelete+" /api/v2/made-up-holds", http.MethodDelete+" /api/internal/made-up-holds"
	for address, want := range map[goingtools.Address]string{
		{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim"}:       public,
		{Method: http.MethodDelete, Pattern: "/api/v2/issues/{key}/claim"}:                 public,
		{Method: http.MethodDelete, Pattern: "/api/internal/made-up-holds", Case: "claim"}: internal,
	} {
		calls := http.NewServeMux()
		var reached []string
		for _, route := range routes {
			going.CallList{address: true}.Mount(calls, route, http.NotFound)
			if _, pattern := calls.Handler(httptest.NewRequest(route.Method, route.Pattern, nil)); pattern != "" {
				reached = append(reached, pattern)
			}
		}
		if !slices.Equal(reached, []string{want}) {
			t.Errorf("a list with %s reaches %q, want %s alone", address, reached, want)
		}
	}
}

// The server starts with no list of calls that names one which no route serves.
func TestTheServerStartsWithNoListThatNamesAnUnservedCall(t *testing.T) {
	t.Parallel()
	routes := testserver.ServedRoutes(api.NewServerForTest(core.ServerFieldsForTest{Lifetime: t.Context()}))
	routes = slices.Concat(routes, requestkit.MountRowForTest(listedReadRow(&core.Server{})), requestkit.MountRowForTest(listedHoldRow(&core.Server{})))

	t.Run("a tool's call", func(t *testing.T) {
		for _, tc := range []struct {
			row  goingtools.Route
			want string
		}{
			{goingtools.Route{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "claim"}, ""},
			{goingtools.Route{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds"},
				"DELETE /api/v2/made-up-holds is a route with cases (claim, subscription), and the row names none"},
			{goingtools.Route{Method: http.MethodDelete, Pattern: "/api/v2/made-up-holds", Case: "lease"},
				"DELETE /api/v2/made-up-holds (case lease) is no row of the route table"},
			{goingtools.Route{Method: http.MethodPost, Pattern: "/api/v2/projects", Case: "open"},
				"POST /api/v2/projects (case open) is no row of the route table"},
			{goingtools.Route{Method: http.MethodGet, Pattern: "/api/v2/made-up-reads", Case: "project"},
				"GET /api/v2/made-up-reads (case project) is no write of the route table"},
		} {
			tc.row.Path = map[string]string{}
			table := maps.Clone(goingtools.WritesV2())
			table["dispatch_claim"] = []goingtools.Route{tc.row}
			_, err := going.BuildGoingCatalogueWithForTest(routes, table)
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), "dispatch_claim: "+tc.want)) {
				t.Errorf("a catalogue with %s was built with %v, want %q", tc.row.Address(), err, tc.want)
			}
		}
	})
	t.Run("an entry whose own address is gone", func(t *testing.T) {
		gone := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRouteForTest) bool {
			return route.Method == http.MethodDelete && route.Pattern == "/api/v2/issues/{key}/claim"
		})
		if got := going.GoingWriteRoutes.Uncallable(gone); !slices.Equal(got, []string{"DELETE /api/v2/issues/{key}/claim"}) {
			t.Errorf("the calls that no route answers are %q, want the one whose address is gone", got)
		}
		if got := going.GoingWriteRoutes.Uncallable(routes); len(got) > 0 {
			t.Errorf("no route answers %q of the writes that a run may make", got)
		}
		_, err := going.BuildGoingCatalogueWithForTest(gone, goingtools.WritesV2())
		if want := "dispatch_claim: DELETE /api/v2/issues/{key}/claim is no row of the route table"; err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("a catalogue that calls the address of an entry alone was built with %v, want %q", err, want)
		}
	})
	t.Run("an address whose one case is the entry of that address", func(t *testing.T) {
		inPlace := func(entry string) []core.ApiRouteForTest {
			row := core.RouteRow{Method: http.MethodDelete, Pattern: "/issues/{key}/claim", Versions: core.OnlyV2ForAPI,
				Cases: core.Cases{"one": {Entry: testserver.RegisteredRow(&core.Server{}, http.MethodDelete, entry)}}}
			others := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRouteForTest) bool {
				return route.Method == http.MethodDelete && route.Pattern == "/api/v2/issues/{key}/claim"
			})
			return append(others, requestkit.MountRowForTest(row)...)
		}
		asBefore := inPlace("/issues/{key}/claim")
		if got := going.GoingWriteRoutes.Uncallable(asBefore); len(got) > 0 {
			t.Errorf("no route answers %q, though the one case of each address is the call that it was", got)
		}
		if _, err := going.BuildGoingCatalogueWithForTest(asBefore, goingtools.WritesV2()); err != nil {
			t.Errorf("a catalogue that calls an address with one case, its own entry, was not built: %v", err)
		}
		if got := going.GoingWriteRoutes.Uncallable(inPlace("/issues/{key}/subscribers/{session_id}")); !slices.Equal(got, []string{"DELETE /api/v2/issues/{key}/claim"}) {
			t.Errorf("the calls that no route answers are %q, want the address whose one case is another call", got)
		}
	})
	t.Run("a read of an agent", func(t *testing.T) {
		if unserved := going.GoingAgentReadRoutes.Unserved(routes); len(unserved) > 0 {
			t.Errorf("no route serves %q of the reads that a run may make", unserved)
		}
		for _, tc := range []struct {
			address goingtools.Address
			want    string
		}{
			{goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/made-up-reads", Case: "issue"}, ""},
			{goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/projects/{key}/labels"}, ""},
			{goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/made-up-reads"}, "GET /api/v2/made-up-reads"},
			{goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/made-up-reads", Case: "agent"}, "GET /api/v2/made-up-reads (case agent)"},
			{goingtools.Address{Method: http.MethodGet, Pattern: "/api/v2/nowhere"}, "GET /api/v2/nowhere"},
		} {
			withoutLabels := slices.DeleteFunc(slices.Clone(routes), func(route core.ApiRouteForTest) bool {
				return route.Pattern == "/api/v2/projects/{key}/labels"
			})
			if got := strings.Join(going.CallList{tc.address: true}.Unserved(withoutLabels), "; "); got != tc.want {
				t.Errorf("a list with %s names the unserved calls %q, want %q", tc.address, got, tc.want)
			}
		}
	})
	t.Run("the whole server", func(t *testing.T) {
		if refusal := testserver.RegisterRefusalOf(t, testserver.RegistriesWithRows(listedReadRow, listedHoldRow)); refusal != "" {
			t.Errorf("a server with two routes whose cases stand in the lists did not start: %s", refusal)
		}
		registries := testserver.RegistriesInPlaceOf([]string{"GET /projects/{key}/labels"})
		if refusal, want := testserver.RegisterRefusalOf(t, registries), "GET /api/v2/projects/{key}/labels"; !strings.Contains(refusal, "a run of the command bar") || !strings.Contains(refusal, want) {
			t.Errorf("a server that serves no labels started with the refusal %q, want %s named", refusal, want)
		}
	})
}
