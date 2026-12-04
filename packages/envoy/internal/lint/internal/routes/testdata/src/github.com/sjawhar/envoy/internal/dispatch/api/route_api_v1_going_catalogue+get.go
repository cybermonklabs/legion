package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: GET "/api/v1/going/catalogue" (*api.server).getCatalogue in route_api_v1_going_catalogue+get.go | GET /api/v1/going/catalogue\E$`
	Method:  http.MethodGet,
	Pattern: goingCataloguePath,
	Handler: (*server).getCatalogue,
})
