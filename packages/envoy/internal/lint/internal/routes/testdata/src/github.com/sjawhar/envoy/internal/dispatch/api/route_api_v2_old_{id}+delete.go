package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row DELETE "/old/{id}" (*api.server).deleteItemV2 979 in route_api_v2_old_{id}+delete.go | DELETE /api/v1/old/{id}, DELETE /api/v2/old/{id}\E$`
	return routeRow{
		Method:     http.MethodDelete,
		Pattern:    "/old/{id}",
		OfINFRA979: true,
		Handler:    s.deleteItemV2,
	}
})
