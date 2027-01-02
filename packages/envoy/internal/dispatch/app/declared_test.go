//go:build testhooks

package app_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/dispatchops/priorities"
	"github.com/sjawhar/envoy/dispatchops/sessionmoves"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachListReadFromTheRoutesNamesTheOperations holds each list that is read from a server's routes
// beside serving them to the operations on Huma: the words of the access log and the routes that the
// request metrics time name every one, and the docs site's declarations of the routes and the conditions
// of its problem types name those of /api/v2 alone.
func TestEachListReadFromTheRoutesNamesTheOperations(t *testing.T) {
	t.Parallel()
	background := app.MountAPI(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, background.Wait)
	words, timed := background.DeclaredRoutes, app.DeclaredRoutes()
	declarations, refusals := app.RouteDeclarations(), app.V2RowRefusals()
	for _, set := range []struct {
		name       string
		operations []routing.OperationFacts
		internal   bool
	}{
		{"the priorities", priorities.Operations.Operations(), false},
		{"the session moves", sessionmoves.Operations.Operations(), true},
	} {
		if len(set.operations) == 0 {
			t.Errorf("%s are no operations", set.name)
		}
		for _, operation := range set.operations {
			route := api.MountedRoute{Method: operation.Ref.Method, Pattern: operation.Ref.Path}
			if !set.internal {
				route.Pattern = core.VersionPrefix(core.ApiV2) + route.Pattern
			}
			if !slices.Contains(words, route) {
				t.Errorf("the access log takes no words from %v", route)
			}
			if !slices.Contains(timed, route) {
				t.Errorf("the request metrics do not time %v", route)
			}
			if declares := slices.ContainsFunc(declarations, func(declared requestkit.RouteDeclaration) bool {
				return declared.Method == route.Method && declared.Path == route.Pattern
			}); declares == set.internal {
				t.Errorf("route-declarations lists %v: %t, want %t", route, declares, !set.internal)
			}
			if set.internal {
				continue
			}
			for _, refusal := range operation.Policy.Refusals {
				if !slices.Contains(refusals, refusal) {
					t.Errorf("problem-types names no condition %+v of %v", refusal, route)
				}
			}
		}
	}
}
