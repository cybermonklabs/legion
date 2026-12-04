package api

import "net/http"

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/users", // allowed: route_api_v1_users+get.go declares it alone; a second declaration of one route is TestNoRouteIsDeclaredTwice's to refuse
	Handler: (*server).serve,
})
