//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func takeHeldV2RefusalsOf(method, pattern string) map[testserver.HeldV2Refusal]int {
	testserver.HeldV2Refusals.Lock()
	defer testserver.HeldV2Refusals.Unlock()
	taken := map[testserver.HeldV2Refusal]int{}
	for refusal, count := range testserver.HeldV2Refusals.Bodies {
		if refusal.Method == method && refusal.Pattern == pattern {
			taken[refusal] = count
			delete(testserver.HeldV2Refusals.Bodies, refusal)
		}
	}
	return taken
}

// TestTheV2GuardHoldsAProblemFormRoutesRefusalToItsDocument: the guard the test binary puts around
// every /api/v2 route (heldV2Answers) keeps each refusal body a route in the problem form answers,
// and the check that ends the run (takeHeldV2Refusals) fails on a body that holds to no schema the
// route's operation declares at its status, naming the route, its status and its code, and passes
// a body that holds to one. A route in the plain form is not held, so its body is kept nowhere.
// The probe routes copy a bound GET row at paths of their own, the document is rendered with the
// problem-form probe in it, and the test takes the probes' bodies back so the run's own check never
// sees them.
func TestTheV2GuardHoldsAProblemFormRoutesRefusalToItsDocument(t *testing.T) {
	t.Parallel()
	routes := api.OpenAPIRoutesForTest(core.ApiV2ForTest)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return core.ApiRouteDecodedForTest(route) && route.Method == http.MethodGet && !strings.Contains(route.Pattern, "{")
	})
	if index < 0 {
		t.Fatal("the /api/v2 table has no bound GET row without a path parameter to copy")
	}
	problem, plain := routes[index], routes[index]
	problem.Pattern, problem.RefusalForm = "/api/v2/refusal-guard-probe", core.RefusalProblem
	plain.Pattern, plain.RefusalForm = "/api/v2/refusal-guard-probe-plain", core.RefusalPlain
	rendered, err := api.RenderV2OpenAPIDocumentForTest([]core.ApiRouteForTest{problem}, false)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := testserver.TourContractOf("https://dispatch.test/refusal-guard-probe.json", rendered)
	if err != nil {
		t.Fatal(err)
	}
	const malformed = `{"code":"INTERNAL","error":"the probe's malformed problem"}`
	answer := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("body") == "malformed" {
			w.Header().Set("Content-Type", apirefusal.ProblemContentType)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(malformed))
			return
		}
		core.WriteErrorForTest(w, r, apicode.InternalError, "the probe's own fault")
	}
	for _, route := range []core.ApiRouteForTest{problem, plain} {
		served := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, answer)
		for _, body := range []string{"malformed", "well-formed"} {
			served(httptest.NewRecorder(), httptest.NewRequest(route.Method, route.Pattern+"?body="+body, nil))
		}
	}
	if kept := takeHeldV2RefusalsOf(plain.Method, plain.Pattern); len(kept) != 0 {
		t.Errorf("the guard kept %d bodies of a route in the plain form, want none", len(kept))
	}
	held := takeHeldV2RefusalsOf(problem.Method, problem.Pattern)
	if len(held) != 2 {
		t.Fatalf("the guard kept %d bodies of the route in the problem form, want its two", len(held))
	}
	load := func() (*testserver.TourContract, error) { return contract, nil }
	for refusal, count := range held {
		report, failed := testserver.HeldV2Report(map[testserver.HeldV2Refusal]int{refusal: count}, load)
		named := fmt.Sprintf("%s %s %d INTERNAL", problem.Method, problem.Pattern, http.StatusInternalServerError)
		switch {
		case refusal.Body == malformed && (!failed || !strings.Contains(report, named)):
			t.Errorf("the guard's check of the malformed problem failed=%t, want a failure naming %q:\n%s", failed, named, report)
		case refusal.Body != malformed && failed:
			t.Errorf("the guard's check of the well-formed problem %s failed:\n%s", refusal.Body, report)
		}
	}
}
