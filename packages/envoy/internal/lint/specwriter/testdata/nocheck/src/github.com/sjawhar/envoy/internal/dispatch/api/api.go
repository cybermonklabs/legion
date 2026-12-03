// Package api declares no refuseSpecWriter, the check of a spec's writer, and no declareRow, so
// the route reader can read none of the rows it would declare; and it declares one route twice.
package api

import "net/http"

type server struct{}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/read", Handler: (*server).read})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/read", Handler: (*server).read})

func (s *server) read(w http.ResponseWriter, r *http.Request) {}
