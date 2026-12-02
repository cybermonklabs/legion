package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: unknown declaration: a declaration whose argument the reader cannot read\E`
	pattern := "/two"
	return routeRow{Method: http.MethodGet, Pattern: pattern, Handler: s.listUsers}
})
