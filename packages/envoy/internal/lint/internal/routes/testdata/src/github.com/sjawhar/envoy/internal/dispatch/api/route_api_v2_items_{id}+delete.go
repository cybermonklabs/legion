package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row DELETE "/items/{id}" (*api.server).deleteItemV2 multipart request=api.quiesceInput in route_api_v2_items_{id}+delete.go | DELETE /api/v1/items/{id}, DELETE /api/v2/items/{id} keyed v2bound\E$`
	return routeRow{
		Method:  http.MethodDelete,
		Pattern: "/items/{id}",
		Handler: s.deleteItemV2,
		Shape:   routeShape{Request: quiesceInput{}, Multipart: true},
	}
})
