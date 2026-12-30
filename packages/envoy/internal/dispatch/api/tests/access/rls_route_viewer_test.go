//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestEveryRouteResolvesItsViewer(t *testing.T) {
	t.Parallel()
	const caller = "alice"
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: apitest.RouteViewerTracer{}})
	resolutions := func(handler http.Handler, request *http.Request) (*httptest.ResponseRecorder, int, []int) {
		census := &apitest.RouteViewerCensus{}
		ctx := context.WithValue(request.Context(), apitest.RouteViewerCensusKey{}, census)
		answer := apitest.ServeAnswer(t, handler, request.WithContext(ctx))
		census.Mu.Lock()
		open := len(census.Active)
		census.Mu.Unlock()
		if open != 0 {
			t.Errorf("%s %s left %d counted snapshots open", request.Method, request.URL.Path, open)
		}
		ordinary, snapshots := census.Resolutions()
		return answer, ordinary, snapshots
	}

	routes := api.ServerRoutesForTest(served)
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		request := apitest.NewDispatchRequest(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), nil, caller)
		_, ordinary, snapshots := resolutions(handler, request)
		if ordinary > 1 {
			t.Errorf("%s resolved its caller's ordinary viewer %d times for one request, want once at most", name, ordinary)
		}
		for index, resolved := range snapshots {
			if resolved != 1 {
				t.Errorf("%s resolved its caller's viewer %d times in snapshot %d of %d, want once", name, resolved, index+1, len(snapshots))
			}
		}
	}

	fixture := testserver.BuildFullIssueRead(t, handler)
	exercisedSnapshots := 0
	for _, target := range []string{
		"/api/v1/issues?project=BATCH",
		"/api/v2/issues?project=BATCH",
		"/api/v2/projects/BATCH/issues",
		"/api/v1/issues/" + fixture.Key,
		apitest.IssueRowReadPath(fixture.Key),
		"/api/v2/issues/" + fixture.Key + "/map",
		"/api/v2/issues/" + fixture.Key + "/tree",
	} {
		request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, caller)
		answer, ordinary, snapshots := resolutions(handler, request)
		if answer.Code != http.StatusOK {
			t.Fatalf("count the successful read %s: %d %s", target, answer.Code, answer.Body)
		}
		if ordinary != 1 {
			t.Errorf("%s resolved its ordinary viewer %d times, want once", target, ordinary)
		}
		for index, count := range snapshots {
			if count != 1 {
				t.Errorf("%s snapshot %d of %d resolved %d times, want its shared boundary's once", target, index+1, len(snapshots), count)
			}
		}
		exercisedSnapshots += len(snapshots)
	}
	if exercisedSnapshots == 0 {
		t.Fatal("the successful issue reads opened no counted content snapshot")
	}

	ran := 0
	for index, route := range routes {
		name := route.Method + " " + route.Pattern
		var role, person string
		var failed error
		reached := false
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			reached = true
			for range 2 {
				if failed = api.ServerDepsForTest(served).Store.Pool.QueryRow(r.Context(), `select current_user::text, coalesce(dispatch_viewer_person(), '')`).
					Scan(&role, &person); failed != nil {
					break
				}
			}
			w.WriteHeader(http.StatusNoContent)
		}
		chain := http.NewServeMux()
		chain.HandleFunc(name, api.ServerRouteHandlerForTest(served, route))
		var body any
		if route.Method != http.MethodGet {
			body = testserver.RouteProbePayload(route)
		}
		request := apitest.NewDispatchRequest(t, route.Method, testserver.ReadOnlyProbePath(route.Pattern), body, caller)
		request.Header.Set(contracts.IdempotencyKeyHeader, "route-viewer-"+strconv.Itoa(index))
		_, resolved, snapshots := resolutions(chain, request)
		for _, snapshot := range snapshots {
			resolved += snapshot
		}
		wantPerson, wantResolved := model.CanonicalLogin(caller), 1
		if core.CallerKindFactsNoCredentialOfForTest(core.CallerKindFactsOfForTest(route.Caller.Kind)) {
			wantPerson, wantResolved = "", 0
		}
		switch {
		case !reached:
			continue
		case failed != nil:
			t.Errorf("%s: a statement of its handler failed: %v", name, failed)
		case role != store.RequestRole || person != wantPerson:
			t.Errorf("%s ran its handler's statements as %q for %q, want %s for %q", name, role, person, store.RequestRole, wantPerson)
		case resolved != wantResolved:
			t.Errorf("%s resolved its caller's viewer %d times for one request, want %d", name, resolved, wantResolved)
		}
		ran++
	}
	if ran < len(routes)/3 {
		t.Errorf("%d of %d rows ran their handler, so the walk proves too few: a layer refuses the probes of the others", ran, len(routes))
	}
}
