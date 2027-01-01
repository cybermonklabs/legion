package api

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

// RouteDeclarations is each route /api/v2 serves on a server without test hooks, read from the
// table alone, in the order GET /api/v2 lists them. `envoy-dispatch route-declarations` prints it,
// so the docs site's API reference names the routes that take no Idempotency-Key, the
// caller-introspection routes, the routes that answer as_of and the routes whose key releases each
// 4xx answer from the table rather than from a list of its own.
func RouteDeclarations() []requestkit.RouteDeclaration {
	served := requestkit.ServedAt(core.ApiV2, (&server{Server: &core.Server{}}).routes())
	declarations := make([]requestkit.RouteDeclaration, len(served))
	for index, route := range served {
		answering := slices.Collect(core.AnsweringRoutes(served[index : index+1]))
		declarations[index] = requestkit.RouteDeclaration{
			Method:              route.Method,
			Path:                route.Pattern,
			NoRequestKey:        !slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return !held.NoRequestKey }),
			CallerIntrospection: !slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return !held.CallerIntrospection }),
			AnswersAsOf:         slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return answersAtACut(*held) }),
			ReleasesRefusals:    slices.ContainsFunc(answering, func(held *core.ApiRoute) bool { return held.ReleasesRefusals() }),
		}
	}
	return declarations
}
