package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method:  http.MethodPost,
		Pattern: "/items/{id}", // allowed: a row at /api/v2 and its version-free pattern
		Handler: s.serve,
	}
})
