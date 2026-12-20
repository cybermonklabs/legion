package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: unknown declaration: a declaration whose argument the reader cannot read; \E`
	if s == nil {
		return routeRow{Method: http.MethodGet, Pattern: "/either", Handler: s.listUsers}
	}
	return routeRow{Method: http.MethodPost, Pattern: "/either", Handler: s.listUsers}
})
