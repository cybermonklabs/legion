package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// RouteDeclaration is one route /api/v2 serves, with four declarations of its row that GET /api/v2
// does not carry.
type RouteDeclaration struct {
	Method              string `json:"method"`
	Path                string `json:"path"`
	NoRequestKey        bool   `json:"no_request_key"`
	CallerIntrospection bool   `json:"caller_introspection"`
	AnswersAsOf         bool   `json:"answers_as_of"`
	ReleasesRefusals    bool   `json:"releases_refusals"`
}

// RouteDeclarations is each route /api/v2 serves on a server without test hooks, read from the
// table alone, in the order GET /api/v2 lists them. `envoy-dispatch route-declarations` prints it,
// so the docs site's API reference names the routes that take no Idempotency-Key, the
// caller-introspection routes, the routes that answer as_of and the routes whose key releases each
// 4xx answer from the table rather than from a list of its own.
func RouteDeclarations() []RouteDeclaration {
	served := servedAt(core.ApiV2, (&server{Server: &core.Server{}}).routes())
	declarations := make([]RouteDeclaration, len(served))
	for index, route := range served {
		declarations[index] = RouteDeclaration{
			Method:              route.Method,
			Path:                route.Pattern,
			NoRequestKey:        route.NoRequestKey,
			CallerIntrospection: route.CallerIntrospection,
			AnswersAsOf:         route.Read.AsOf == core.AsOfAnswersForAPI,
			ReleasesRefusals:    route.ReleasesRefusals(),
		}
	}
	return declarations
}
