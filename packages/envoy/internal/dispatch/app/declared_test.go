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
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachListReadFromTheRoutesNamesEachOperation holds each list that is read from a server's routes
// beside serving them to the operations on Huma of every module: the words of the access log, the routes
// that the request metrics time, the docs site's declarations of the routes and the conditions of its
// problem types. The last two are of /api/v2 alone.
func TestEachListReadFromTheRoutesNamesEachOperation(t *testing.T) {
	t.Parallel()
	background := app.MountAPI(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, background.Wait)
	words, timed := background.DeclaredRoutes, app.DeclaredRoutes()
	declarations, refusals := app.RouteDeclarations(), app.V2RowRefusals()
	for _, set := range humadoc.Sets() {
		for _, operation := range set.Operations() {
			for _, version := range []core.ApiVersion{core.ApiV1, core.ApiV2} {
				registered, served := operation.Registration(int(version))
				if !served {
					continue
				}
				route := api.MountedRoute{Method: registered.Method, Pattern: registered.Path}
				if !slices.Contains(words, route) {
					t.Errorf("the access log takes no words from %v", route)
				}
				if !slices.Contains(timed, route) {
					t.Errorf("the request metrics do not time %v", route)
				}
				if version == core.ApiV1 {
					continue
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
	}
}
