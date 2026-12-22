package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row GET "" (*api.server).listUsers unread=Pattern in route_api_v2_two+get.go | \E$`
	pattern := "/two"
	return routeRow{Method: http.MethodGet, Pattern: pattern, Handler: s.listUsers} // want `^\Qprobe: unknown Pattern: a Pattern that is neither a string literal nor a string constant\E$`
})
