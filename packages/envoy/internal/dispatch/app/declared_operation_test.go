//go:build testhooks

package app_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/app"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestEachListReadFromTheRoutesNamesAnOperation holds each list that is read from a server's routes
// beside serving them to an operation on Huma: the words of the access log, the methods and the dry runs
// of the request metrics, the docs site's declarations of the routes and the conditions of its problem
// types.
func TestEachListReadFromTheRoutesNamesAnOperation(t *testing.T) {
	t.Parallel()
	type input struct {
		routing.Chain
		DryRun bool `query:"dry_run"`
	}
	refusal := apicode.Refusal{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit}
	operation := routing.Declare(routing.NewSet("scratch", routing.Policy{}), routing.Operation[input, struct{}]{
		Huma: huma.Operation{Method: http.MethodPost, Path: "/scratch-trials", Description: "Try a paint."},
		Policy: routing.Policy{
			Versions: routing.OnlyV2, Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightDeployment,
			Resource: "scratch-trials", Kind: routing.KindComputation, Scope: routing.ScopeNoWrite, Refusals: []apicode.Refusal{refusal},
		},
	})
	modules := append(app.Modules(), apptest.Serving("scratch", routing.Bind(operation, func(context.Context, *input) (*struct{}, error) {
		return nil, nil
	}, routing.Hooks{})))
	background := app.MountModules(modules)(http.NewServeMux(), t.Context(), core.Deps{})
	testcleanup.Add(t, background.Wait)
	var routes []core.Route
	for _, route := range app.Build(modules, core.Deps{}).Routes {
		routes = append(routes, route.Route)
	}
	want := api.MountedRoute{Method: http.MethodPost, Pattern: "/api/v2/scratch-trials"}
	for list, named := range map[string][]api.MountedRoute{
		"the words of the access log":        background.DeclaredRoutes,
		"the methods of the request metrics": api.DeclaredRoutes(routes),
		"the dry runs of the metrics":        api.DryRunRoutes(routes),
	} {
		if !slices.Contains(named, want) {
			t.Errorf("%s leave out %v", list, want)
		}
	}
	if !slices.ContainsFunc(api.RouteDeclarations(routes), func(declared requestkit.RouteDeclaration) bool {
		return declared.Method == want.Method && declared.Path == want.Pattern
	}) {
		t.Errorf("route-declarations does not list %v", want)
	}
	if !slices.Contains(api.V2RowRefusals(routes), refusal) {
		t.Errorf("problem-types names no condition %+v of %v", refusal, want)
	}
}
