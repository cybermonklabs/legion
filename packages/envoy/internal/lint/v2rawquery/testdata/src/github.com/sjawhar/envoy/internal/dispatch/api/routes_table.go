// Package api stands in for the server's package api: its route table, as the route reader reads
// one, and its handlers.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	TestHook bool
}

type routeRow struct {
	Method     string
	Pattern    string
	Handler    http.HandlerFunc
	Versions   routeVersions
	OfINFRA979 bool
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/issues", Handler: (*server).listIssues})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/_test/clock", Handler: (*server).setClock, TestHook: true})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "", Handler: s.getRouteIndexV2, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/users", Handler: s.listUsersV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/marks", Handler: s.listMarks, OfINFRA979: true}
})

// A row whose function runs a statement before its return, which the rule reads as any other.
var _ = declareRow(func(s *server) routeRow {
	const forms = "/forms"
	return routeRow{Method: http.MethodGet, Pattern: forms, Handler: s.readFormsV2}
})
