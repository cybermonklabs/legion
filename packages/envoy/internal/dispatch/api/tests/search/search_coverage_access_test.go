//go:build testhooks

package search_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var coveragePaths = []string{"/api/v1/search/coverage", "/api/v2/search-coverage"}

const closeTheCoverageSources = `do $close$
declare
	closed text;
begin
	foreach closed in array array['search_coverage_counts', 'search_coverage_deltas', 'embedding_queue', 'search_upkeep_counts',
		'search_upkeep_issues', 'search_upkeep_marks', 'search_upkeep_mark_texts', 'search_upkeep_state', 'search_upkeep_window_ages'] loop
		execute format('revoke select, insert, update, delete on public.%I from dispatch_app', closed);
		execute format('alter table public.%I enable row level security', closed);
		execute format('create policy coverage_closed_to_requests on public.%I to dispatch_app using (false)', closed);
	end loop;
	revoke execute on function public.search_upkeep_issue_classes(text[]) from public, dispatch_app;
	revoke execute on function public.search_upkeep_kept_triggers_stand() from public, dispatch_app;
end $close$`

func coverageOnRequests(t *testing.T, f testserver.AccessFixture, served *api.ServerForTest, requests *store.Store) http.Handler {
	t.Helper()
	deps := f.Deps
	deps.Store = requests
	routes := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(testserver.DirectServer(deps)) {
		routes[route.Method+" "+route.Pattern] = route
	}
	mux := http.NewServeMux()
	mux.Handle("/", f.Handler)
	found := 0
	for _, route := range api.ServerRoutesForTest(served) {
		if route.Method != http.MethodGet || !slices.Contains(coveragePaths, route.Pattern) {
			continue
		}
		request := routes[route.Method+" "+route.Pattern]
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			viewer, err := served.CallerViewer(r)
			if err != nil {
				t.Errorf("read what the caller of %s sees: %v", route.Pattern, err)
				return
			}
			request.Handler(w, r.WithContext(store.WithViewer(r.Context(), store.Viewer{
				Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
			})))
		}
		mux.HandleFunc(route.Method+" "+route.Pattern, api.ServerRouteHandlerForTest(served, route))
		found++
	}
	if found != len(coveragePaths) {
		t.Fatalf("found %d of the coverage routes %v", found, coveragePaths)
	}
	return mux
}

func coverageBody(t *testing.T, handler http.Handler, path string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, apitest.AccessOwner)
	if response.Code != http.StatusOK {
		t.Fatalf("%s as the owner of every project: status=%d body=%s, want 200", path, response.Code, response.Body.String())
	}
	return response.Body.String()
}

func TestSearchCoverageAnswersThroughTheRequestRoleUnderItsOwnerRule(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Admins: []string{apitest.AccessAdmin}})
	for _, email := range []string{apitest.AccessOwner, apitest.AccessFull} {
		testserver.SeedMember(t, database, deps, email, "full", "")
	}
	f := testserver.AccessFixture{Handler: handler, Database: database, Deps: deps}
	f.Project(t, "SHOWN")
	f.Project(t, "HIDDEN")
	requestStore := storetest.Request(t, database)
	storetest.RequireRoleOf(t, requestStore, "before the coverage reads", store.RequestRole)
	requests := coverageOnRequests(t, f, served, requestStore)
	apitest.SeedExec(t, database, "close the report's sources to requests", closeTheCoverageSources)

	for _, stage := range []string{"every project public", "HIDDEN private"} {
		if stage == "HIDDEN private" {
			f.MakePrivate(t, "HIDDEN")
		}
		for _, path := range coveragePaths {
			answered := false
			for range 5 {
				before := coverageBody(t, handler, path)
				got := coverageBody(t, requests, path)
				if after := coverageBody(t, handler, path); before != after {
					continue
				}
				answered = true
				if got != before {
					t.Errorf("%s, %s: the request role's report differs from the owner's:\n%s\nwant:\n%s", stage, path, got, before)
				}
				break
			}
			if !answered {
				t.Fatalf("%s, %s: the owner's report changed between its two reads in each of 5 tries", stage, path)
			}
		}
	}
	for _, path := range coveragePaths {
		refused := apitest.DispatchRequest(t, requests, http.MethodGet, path, nil, apitest.AccessFull)
		if refused.Code != http.StatusNotFound || !strings.Contains(refused.Body.String(), "this credential may not read every project") {
			t.Errorf("%s for a member who does not see HIDDEN: status=%d body=%s, want 404 NOT_FOUND", path, refused.Code, refused.Body.String())
		}
	}

	apitest.SeedExec(t, database, "drop the kept count triggers", kepttriggers.DropSQL)
	apitest.ApplySearchUpkeep(t, database)
	for _, path := range coveragePaths {
		coverageBody(t, handler, path)
		response := apitest.DispatchRequest(t, requests, http.MethodGet, path, nil, apitest.AccessOwner)
		if response.Code != http.StatusServiceUnavailable || !strings.Contains(response.Body.String(), `"SEARCH_COVERAGE_NOT_FILLED"`) {
			t.Errorf("%s through the request role with no kept rows: status=%d body=%s, want 503 SEARCH_COVERAGE_NOT_FILLED", path, response.Code, response.Body.String())
		}
	}
}
