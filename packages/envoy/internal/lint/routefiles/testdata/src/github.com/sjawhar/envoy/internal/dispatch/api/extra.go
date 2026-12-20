package api

import "net/http"

// A declaration outside any route file, which the registry holds all the same.
var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/extra", // want `^routefiles: GET /api/v1/extra is declared in extra\.go, which is no route file, so the registries hold a route no route file declares: declare it in route_api_v1_extra\+get\.go alone$`
	Handler: (*server).serve,
})
