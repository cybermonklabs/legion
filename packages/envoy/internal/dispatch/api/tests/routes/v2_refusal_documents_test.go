//go:build testhooks

package routes_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// TestTheV2GuardHoldsEachRoutesRefusalToItsDocument: the guard the test binary puts around
// every /api/v2 route (heldV2Answers) keeps each refusal body a route of either form answers,
// and the check that ends the run (takeHeldV2Refusals) fails on a body that holds to no schema the
// route's operation declares at its status, naming the route, its status and its code, and passes
// a body that holds to one. The probe routes copy a bound GET row at paths of their own, one of
// them in the plain form, the document is rendered with both in it, and the test takes the probes'
// bodies back so the run's own check never sees them.
func TestTheV2GuardHoldsEachRoutesRefusalToItsDocument(t *testing.T) {
	t.Parallel()
	routes := api.OpenAPIRoutesForTest(core.ApiV2ForTest)
	index := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return core.ApiRouteDecodedForTest(route) && route.Method == http.MethodGet && !strings.Contains(route.Pattern, "{")
	})
	if index < 0 {
		t.Fatal("the /api/v2 table has no bound GET row without a path parameter to copy")
	}
	problem, plain := routes[index], routes[index]
	problem.Pattern = "/api/v2/refusal-guard-probe"
	plain.Pattern, plain.OfINFRA979, plain.Query = "/api/v2/refusal-guard-probe-plain", true, nil
	rendered, err := api.RenderV2OpenAPIDocumentForTest([]core.ApiRouteForTest{problem, plain}, false)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := testserver.TourContractOf("https://dispatch.test/refusal-guard-probe.json", rendered)
	if err != nil {
		t.Fatal(err)
	}
	const malformed = `{"code":"INTERNAL","error":"the probe's malformed refusal","undeclared":true}`
	answer := func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("body") == "malformed" {
			w.Header().Set("Content-Type", r.URL.Query().Get("type"))
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(malformed))
			return
		}
		core.WriteErrorForTest(w, r, apicode.InternalError, "the probe's own fault")
	}
	load := func() (*testserver.TourContract, error) { return contract, nil }
	for _, probe := range []struct {
		route       core.ApiRouteForTest
		contentType string
	}{{problem, apirefusal.ProblemContentType}, {plain, "application/json"}} {
		route := probe.route
		served := api.WithMountedRouteForTest(route, core.LoneCRWarnerForTest{}, answer)
		for _, body := range []string{"malformed", "well-formed"} {
			query := url.Values{"body": {body}, "type": {probe.contentType}}
			served(httptest.NewRecorder(), httptest.NewRequest(route.Method, route.Pattern+"?"+query.Encode(), nil))
		}
		held := testserver.TakeHeldV2RefusalsOf(route.Method, route.Pattern)
		if len(held) != 2 {
			t.Fatalf("the guard kept %d bodies of %s, want its two", len(held), route.Pattern)
		}
		for refusal, count := range held {
			report, failed := testserver.HeldV2Report(map[testserver.HeldV2Refusal]int{refusal: count}, load)
			named := fmt.Sprintf("%s %s %d INTERNAL", route.Method, route.Pattern, http.StatusInternalServerError)
			switch {
			case refusal.Body == malformed && (!failed || !strings.Contains(report, named)):
				t.Errorf("the guard's check of the malformed refusal failed=%t, want a failure naming %q:\n%s", failed, named, report)
			case refusal.Body != malformed && failed:
				t.Errorf("the guard's check of the well-formed refusal %s failed:\n%s", refusal.Body, report)
			}
		}
	}
}
