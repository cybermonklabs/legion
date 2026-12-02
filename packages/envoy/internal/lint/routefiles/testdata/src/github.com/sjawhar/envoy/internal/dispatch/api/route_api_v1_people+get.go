package api

import "net/http"

// The plant: the file of GET /api/v1/people declares GET /api/v1/people2.
var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/people2", // want `^routefiles: GET /api/v1/people2 is declared in route_api_v1_people\+get\.go, and route_api_v1_people2\+get\.go, the file its name names, declares no route: declare it in route_api_v1_people2\+get\.go alone$`
	Handler: (*server).serve,
})
