package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: GET "/api/v1/users" (*api.server).listUsers query=api.usersQuery in route_api_v1_users+get.go | GET /api/v1/users\E$`
	Method:      http.MethodGet,
	Pattern:     "/api/v1/users",
	Sight:       sightPath,
	Description: "Everyone who has signed in.",
	Handler:     (*server).listUsers,
	Caller:      callerRule{Kind: callerSignedIn},
	Shape:       routeShape{Status: http.StatusOK, Params: usersQuery{}},
})
