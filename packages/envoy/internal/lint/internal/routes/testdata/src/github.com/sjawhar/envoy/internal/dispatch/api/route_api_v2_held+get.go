package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: unknown declaration: a declaration whose argument the reader cannot read; \E`
	row := routeRow{Method: http.MethodGet, Pattern: "/held", Handler: s.listUsers}
	return row
})
