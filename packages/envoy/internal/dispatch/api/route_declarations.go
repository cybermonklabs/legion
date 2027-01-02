package api

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RouteDeclarations is each route /api/v2 serves of routes, the composed routes of a server without
// test hooks, in the order GET /api/v2 lists them. `envoy-dispatch route-declarations` prints it,
// so the docs site's API reference names the routes that take no Idempotency-Key, the
// caller-introspection routes, the routes that answer as_of and the routes whose key releases each
// 4xx answer from the routes rather than from a list of its own.
func RouteDeclarations(routes []core.Route) []requestkit.RouteDeclaration {
	served := requestkit.ServedAt(core.ApiV2, composedRoutes(routes, nil))
	slices.SortFunc(served, func(left, right core.ApiRoute) int {
		return cmp.Or(cmp.Compare(left.Pattern, right.Pattern), cmp.Compare(left.Method, right.Method))
	})
	declarations := make([]requestkit.RouteDeclaration, len(served))
	for index, route := range served {
		declarations[index] = requestkit.RouteDeclaration{
			Method:              route.Method,
			Path:                route.Pattern,
			NoRequestKey:        route.NoRequestKey,
			CallerIntrospection: route.CallerIntrospection,
			AnswersAsOf:         route.Read.AsOf == routing.AsOfAnswers,
			ReleasesRefusals:    route.ReleasesRefusals(),
		}
	}
	return declarations
}
