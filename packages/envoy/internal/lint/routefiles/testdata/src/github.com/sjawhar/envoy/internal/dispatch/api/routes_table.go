// Package api declares its routes as the Dispatch server's package does, each in a file whose
// name the route's method and pattern give, or not.
package api

import "net/http"

type server struct{}

type routeDecl struct {
	Method      string
	Pattern     string
	Description string
	Handler     func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

var routeRegistry []routeDecl

func declareRoute(route routeDecl) routeDecl {
	routeRegistry = append(routeRegistry, route)
	return route
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

func (s *server) serve(w http.ResponseWriter, r *http.Request) {}

const goingCataloguePath = "/api/v1/going/catalogue"

// held is a declaration a variable holds, which the rule cannot read.
var held = routeDecl{Method: http.MethodGet, Pattern: "/api/v1/held", Handler: (*server).serve}

var _ = declareRoute(held) // want `^routefiles: a route declaration whose route the rule cannot read: a declaration whose argument the reader cannot read`
