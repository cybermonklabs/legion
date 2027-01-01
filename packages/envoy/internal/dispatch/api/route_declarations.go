package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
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
