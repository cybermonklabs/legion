package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row GET "/nested" (*api.server).listUsers in route_api_v2_nested+get.go | GET /api/v1/nested, GET /api/v2/nested v2bound\E$`
	declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/inner", Handler: (*server).listUsers}) // want `^\Qprobe: unknown declaration: a call of declareRoute that is no package-level variable's value\E`
	return routeRow{Method: http.MethodGet, Pattern: "/nested", Handler: s.listUsers}
})
