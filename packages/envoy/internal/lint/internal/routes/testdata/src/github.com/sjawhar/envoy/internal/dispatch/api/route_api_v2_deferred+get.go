package api

import "net/http"

var _ = declareRow(func(s *server) (row routeRow) { // want `^\Qprobe: unknown declaration: a declaration whose argument the reader cannot read; \E`
	defer func() { row.Pattern = "/changed" }()
	return routeRow{Method: http.MethodGet, Pattern: "/deferred", Handler: s.listUsers}
})
