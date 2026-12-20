package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row GET "" (*api.server).getIndexV2 onlyV2 query=api.indexQuery in route_api_v2+get.go | GET /api/v2 v2bound\E$`
	return routeRow{
		Method: http.MethodGet, Pattern: "", Versions: onlyV2,
		Handler: s.getIndexV2,
		Query:   indexQuery{},
	}
})
