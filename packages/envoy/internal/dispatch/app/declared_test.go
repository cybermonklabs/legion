//go:build testhooks

package app_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachListReadFromTheRoutesNamesTheOperations holds each list that is read from a server's routes
// beside serving them to the operations on Huma: the words of the access log, the methods of the
// request metrics, the docs site's declarations of the routes and the conditions of its problem types.
func TestEachListReadFromTheRoutesNamesTheOperations(t *testing.T) {
	t.Parallel()
	background := app.MountAPI(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, background.Wait)
	words, metrics := background.DeclaredRoutes, app.DeclaredRoutes()
	declarations, refusals := app.RouteDeclarations(), app.V2RowRefusals()
	var operations []routing.OperationFacts
	for _, set := range humadoc.Sets() {
		if len(set.Operations()) == 0 {
			t.Errorf("a set of the document holds no operation: %+v", set)
		}
		operations = append(operations, set.Operations()...)
	}
	for _, operation := range operations {
		route := api.MountedRoute{Method: operation.Ref.Method, Pattern: core.VersionPrefix(core.ApiV2) + operation.Ref.Path}
		if !slices.Contains(words, route) {
			t.Errorf("the access log takes no words from %v", route)
		}
		if !slices.Contains(metrics, route) {
			t.Errorf("the request metrics take no method from %v", route)
		}
		if !slices.ContainsFunc(declarations, func(declared requestkit.RouteDeclaration) bool {
			return declared.Method == route.Method && declared.Path == route.Pattern
		}) {
			t.Errorf("route-declarations does not list %v", route)
		}
		for _, refusal := range operation.Policy.Refusals {
			if !slices.Contains(refusals, refusal) {
				t.Errorf("problem-types names no condition %+v of %v", refusal, route)
			}
		}
	}
}
