package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: POST "/api/v1/classed" (*api.server).listUsers scope=deployment in route_api_v1_classed+post.go | POST /api/v1/classed keyed\E$`
	Method:     http.MethodPost,
	Pattern:    "/api/v1/classed",
	Handler:    (*server).listUsers,
	WriteClass: scopeDeployment,
})

var _ = declareRoute(routeDecl{ // want `^\Qprobe: POST "/api/v1/unclassed" (*api.server).listUsers unread=WriteClass in route_api_v1_classed+post.go | POST /api/v1/unclassed keyed\E$`
	Method:     http.MethodPost,
	Pattern:    "/api/v1/unclassed",
	Handler:    (*server).listUsers,
	WriteClass: classVar, // want `^\Qprobe: unknown WriteClass: a WriteClass that is no string constant\E$`
})
