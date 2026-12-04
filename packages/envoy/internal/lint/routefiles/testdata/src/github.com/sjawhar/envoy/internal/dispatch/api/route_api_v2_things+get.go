package api

import "net/http"

// A row of the file of GET /api/v2/things that declares GET /api/v2/stuff.
var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/stuff", Handler: s.serve} // want `^routefiles: GET /api/v2/stuff is declared in route_api_v2_things\+get\.go, and route_api_v2_stuff\+get\.go, the file its name names, declares no route`
})
