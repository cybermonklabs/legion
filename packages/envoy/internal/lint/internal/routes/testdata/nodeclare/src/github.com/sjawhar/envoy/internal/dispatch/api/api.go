package api // want `^\Qprobe: unknown declaration: package api declares no function declareRow, so the reader finds none of the routes it would declare\E`

import "net/http"

type server struct{}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

func (s *server) listUsers(w http.ResponseWriter, r *http.Request) {}

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/users", Handler: (*server).listUsers}) // want `^\Qprobe: GET "/api/v1/users" (*api.server).listUsers in api.go | GET /api/v1/users\E$`
