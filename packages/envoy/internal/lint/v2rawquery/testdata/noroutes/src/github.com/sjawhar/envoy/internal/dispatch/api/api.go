// Package api declares no declareRow, so the route reader can read none of the rows it would
// declare, and the rule reads no /api/v2 handler.
package api

import "net/http"

type server struct{}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

func declareRoute(route routeDecl) routeDecl { return route }

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/issues", Handler: (*server).listIssues})

func (s *server) listIssues(w http.ResponseWriter, r *http.Request) {}
