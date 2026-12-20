// Package api declares no onlyV2, so the reader cannot tell which versions a row is served at.
package api

import "net/http"

type server struct{}

type routeVersions int

const bothVersions routeVersions = 0

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Versions routeVersions
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return row != nil }

func (s *server) getThings(w http.ResponseWriter, r *http.Request) {}

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row GET "/things" (*api.server).getThings unread=Versions in api.go | GET /api/v1/things, GET /api/v2/things v2bound\E$`
	return routeRow{
		Method:   http.MethodGet,
		Pattern:  "/things",
		Handler:  s.getThings,
		Versions: bothVersions, // want `^\Qprobe: unknown Versions: Versions that are no constant, or a package api that declares no constant onlyV2 to compare them with\E$`
	}
})
