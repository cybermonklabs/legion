package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/pair", // want `^routefiles: GET /api/v1/pair is declared in route_api_v1_pair\+get\.go, which declares 2 routes \(GET /api/v1/pair, GET /api/v1/pair/second\), and a route file declares one route alone: declare it in route_api_v1_pair\+get\.go alone$`
	Handler: (*server).serve,
})

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/pair/second", // want `^routefiles: GET /api/v1/pair/second is declared in route_api_v1_pair\+get\.go, which declares 2 routes .*: declare it in route_api_v1_pair_second\+get\.go alone$`
	Handler: (*server).serve,
})
