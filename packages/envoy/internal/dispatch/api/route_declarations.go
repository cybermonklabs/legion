package api

import (
	"cmp"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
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
		answering := slices.Collect(core.AnsweringRoutes(served[index : index+1]))
		declarations[index] = requestkit.RouteDeclaration{
			Method:              route.Method,
			Path:                route.Pattern,
			NoRequestKey:        !slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return !held.NoRequestKey }),
			CallerIntrospection: !slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return !held.CallerIntrospection }),
			AnswersAsOf:         slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return answersAtACut(*held) }),
			ReleasesRefusals:    slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return held.ReleasesRefusals() || held.Hooks.WithholdsStoredSuccess != nil }),
		}
	}
	return declarations
}
