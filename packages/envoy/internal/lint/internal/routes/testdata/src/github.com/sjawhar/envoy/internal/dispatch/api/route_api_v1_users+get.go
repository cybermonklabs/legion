package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: GET "/api/v1/users" (*api.server).listUsers query=api.usersQuery scopes=person in route_api_v1_users+get.go | GET /api/v1/users\E$`
	Method:      http.MethodGet,
	Pattern:     "/api/v1/users",
	Description: "Everyone who has signed in.",
	Handler:     (*server).listUsers,
	OAuthScopes: routeScopeSet{scopePerson},
	Shape:       routeShape{Status: http.StatusOK, Params: usersQuery{}},
})
