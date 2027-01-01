//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

// TestANestedMountIsHeldToItsOwnPolicyInItsLayersScope: a route served from inside another route's
// handler, as the command bar's undo serves its nested write (serveGoingWrite), is held to its own
// policy, in its layers' scope until its own handler is marked. A code its layers declare and its
// handler does not is no violation, a code it declares nowhere is reported in the layers' scope,
// and a mount with no policy holds its route to none, not to the outer route's.
func TestANestedMountIsHeldToItsOwnPolicyInItsLayersScope(t *testing.T) {
	t.Parallel()
	ignore := func(apirefusal.Violation) {}
	outer := &apirefusal.RoutePolicy{
		Route: "GET /api/v2/outer", HandlerCodes: apicode.NewSet(apicode.InternalError),
		LayerCodes: apicode.NewSet(), CheckLayer: true, Hooks: apirefusal.PolicyHooks{Report: ignore},
	}
	inner := &apirefusal.RoutePolicy{
		Route: "POST /api/v2/inner", HandlerCodes: apicode.NewSet(apicode.InternalError),
		LayerCodes: apicode.NewSet(apicode.OriginRefused), CheckLayer: true, Hooks: apirefusal.PolicyHooks{Report: ignore},
	}
	for _, row := range []struct {
		name   string
		policy *apirefusal.RoutePolicy
		code   apicode.Code
		want   []apirefusal.Violation
	}{
		{"a code the nested route's layers declare", inner, apicode.OriginRefused, nil},
		{"a code the nested route declares nowhere", inner, apicode.PriorityInput, []apirefusal.Violation{{
			Route: inner.Route, Scope: apirefusal.ScopeLayer, Code: apicode.PriorityInput, Detail: "the code is not declared by its route",
		}}},
		{"a nested mount with no policy", nil, apicode.PriorityInput, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var heard []apirefusal.Violation
			nested := requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Policy: row.policy}), func(w http.ResponseWriter, r *http.Request) {
				apirefusal.Write(w, r, refusalform.V2, row.code, "m")
			})
			served := requestkit.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Policy: outer}), api.WithinHandlerScopeForTest(func(w http.ResponseWriter, r *http.Request) {
				nested(w, r.WithContext(apirefusal.WithViolationReport(r.Context(), func(v apirefusal.Violation) { heard = append(heard, v) })))
			}))
			served(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/outer", nil))
			if !reflect.DeepEqual(heard, row.want) {
				t.Errorf("the nested write of %s reported %+v, want %+v", row.code, heard, row.want)
			}
		})
	}
}

func TestEveryV2RouteAnswersItsRefusalsAsProblems(t *testing.T) {
	t.Parallel()
	handler, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	refusesWithAProblem := func(route core.ApiRouteForTest) bool {
		return route.Version == core.ApiV2ForTest && !strings.HasPrefix(route.Pattern, "/api/v2/_test/")
	}
	visits := apptest.VisitsOf(t, api.ServerDepsForTest(served).TestHooks.Enabled, refusesWithAProblem)
	for _, route := range testserver.ServedRoutes(served) {
		if !refusesWithAProblem(route) {
			continue
		}
		t.Run(route.Method+" "+route.Pattern, func(t *testing.T) {
			login := "alice"
			if route.Undecoded {
				login = ""
			}
			response := apitest.DispatchRequest(t, handler, route.Method, testserver.ReadOnlyProbePath(route.Pattern)+"?unknown_parameter=1", nil, login)
			body := apitest.DecodeBody[struct {
				Type   string `json:"type"`
				Title  string `json:"title"`
				Status int    `json:"status"`
				Detail string `json:"detail"`
				Code   string `json:"code"`
				Error  string `json:"error"`
			}](t, response)
			if response.Code < 400 || response.Header().Get("Content-Type") != "application/problem+json" ||
				body.Status != response.Code || body.Type == "" || body.Title == "" || body.Code == "" ||
				body.Error == "" || body.Detail != body.Error {
				t.Errorf("refusal = %d %s %s, want a problem describing the refusal",
					response.Code, response.Header().Get("Content-Type"), response.Body.String())
			}
			visits.Add(route)
		})
	}
	hooked := api.ServerRoutesForTest(api.NewServerForTest(core.ServerFieldsForTest{Deps: core.Deps{TestHooks: core.TestHooks{Enabled: true}}}))
	index := slices.IndexFunc(hooked, func(route core.ApiRouteForTest) bool {
		return route.TestHook.Marked() && route.Version == core.ApiV2ForTest && route.Method == http.MethodGet && !strings.Contains(route.Pattern, "{")
	})
	if index < 0 {
		t.Fatal("no test hook is a GET under /api/v2 without a path parameter to answer a plain refusal")
	}
	hook := hooked[index]
	for _, control := range []struct {
		path    string
		handler http.Handler
	}{
		{"/api/v1/broadcasts", handler},
		{hook.Pattern, api.WithMountedRouteForTest(hook, core.LoneCRWarnerForTest{}, writesCode(apicode.InternalError))},
	} {
		response := apitest.DispatchRequest(t, control.handler, http.MethodGet, control.path+"?unknown_parameter=1", nil, "")
		if response.Code < 400 || response.Header().Get("Content-Type") != "application/json" {
			t.Errorf("%s = %d %s %s, want a plain refusal",
				control.path, response.Code, response.Header().Get("Content-Type"), response.Body.String())
		}
	}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2", nil, "alice")
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/json" {
		t.Errorf("the index = %d %s, want its successful JSON answer", response.Code, response.Body.String())
	}
}
