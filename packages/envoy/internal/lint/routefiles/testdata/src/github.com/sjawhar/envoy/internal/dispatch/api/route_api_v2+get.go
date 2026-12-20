package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "", Handler: s.serve} // allowed: the index row, GET /api/v2
})
