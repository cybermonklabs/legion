package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: unknown declaration: a declaration whose argument the reader cannot read; \E`
	defer func() { _ = recover() }()
	if s == nil {
		panic("no server")
	}
	return routeRow{Method: http.MethodGet, Pattern: "/recovered", Handler: s.listUsers}
})
