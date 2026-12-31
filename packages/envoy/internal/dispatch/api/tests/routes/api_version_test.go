//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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
		LayerCodes: apicode.NewSet(), CheckLayer: true, Report: ignore,
	}
	inner := &apirefusal.RoutePolicy{
		Route: "POST /api/v2/inner", HandlerCodes: apicode.NewSet(apicode.InternalError),
		LayerCodes: apicode.NewSet(apicode.OriginRefused), CheckLayer: true, Report: ignore,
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
			nested := api.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Policy: row.policy}), func(w http.ResponseWriter, r *http.Request) {
				apirefusal.Write(w, r, refusalform.V2, row.code, "m")
			})
			served := api.WithMountForTest(core.NewMountForTest(core.MountFieldsForTest{Version: core.ApiV2ForTest, Policy: outer}), api.WithinHandlerScopeForTest(func(w http.ResponseWriter, r *http.Request) {
				nested(w, r.WithContext(apirefusal.WithViolationReport(r.Context(), func(v apirefusal.Violation) { heard = append(heard, v) })))
			}))
			served(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/v2/outer", nil))
			if !reflect.DeepEqual(heard, row.want) {
				t.Errorf("the nested write of %s reported %+v, want %+v", row.code, heard, row.want)
			}
		})
	}
}
