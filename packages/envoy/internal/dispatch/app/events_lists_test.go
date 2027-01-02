//go:build testhooks

package app_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/events"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachListReadFromTheRoutesNamesTheEventLog looks for the event log's operation in each list that is
// read from a server's routes beside serving them: the words of the access log, the methods of the request
// metrics, the docs site's declarations of the routes and the conditions of its problem types.
func TestEachListReadFromTheRoutesNamesTheEventLog(t *testing.T) {
	t.Parallel()
	background := app.MountAPI(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, background.Wait)
	route := api.MountedRoute{Method: http.MethodGet, Pattern: core.VersionPrefix(core.ApiV2) + events.List.Ref().Path}
	if !slices.Contains(background.DeclaredRoutes, route) {
		t.Errorf("the access log takes no words from %v", route)
	}
	if !slices.Contains(app.DeclaredRoutes(), route) {
		t.Errorf("the request metrics take no method from %v", route)
	}
	if !slices.ContainsFunc(app.RouteDeclarations(), func(declared requestkit.RouteDeclaration) bool {
		return declared.Method == route.Method && declared.Path == route.Pattern
	}) {
		t.Errorf("route-declarations does not list %v", route)
	}
	refusals := app.V2RowRefusals()
	for _, refusal := range events.List.Policy.Refusals {
		if !slices.Contains(refusals, refusal) {
			t.Errorf("problem-types names no condition %+v of %v", refusal, route)
		}
	}
}
