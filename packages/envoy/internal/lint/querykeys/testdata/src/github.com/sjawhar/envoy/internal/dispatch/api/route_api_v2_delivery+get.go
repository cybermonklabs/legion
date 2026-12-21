package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/delivery", Handler: s.listDelivery, Query: deliveryQuery{}}
})
