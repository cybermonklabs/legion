// Package api declares one route of each field the rule reads that the route reader cannot read,
// beside an index and a /api/v1 reader the rule reaches.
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

// Values the reader cannot read: none is a constant, nor a method of package api.
var (
	method   = http.MethodGet
	pattern  = "/api/v1/held"
	handler  = (*server).listIssues
	hook     = false
	versions = bothVersions
	marked   = false
)

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/issues", Handler: (*server).listIssues})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "", Handler: s.getRouteIndexV2, Versions: onlyV2}
})

var _ = declareRoute(routeDecl{Method: method, Pattern: "/api/v1/method", Handler: (*server).listIssues})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: pattern, Handler: (*server).listIssues})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/handler", Handler: handler})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/hook", Handler: (*server).listIssues, TestHook: hook})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/versions", Handler: s.getRouteIndexV2, Versions: versions}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/marked", Handler: s.getRouteIndexV2, OfINFRA979: marked}
})
