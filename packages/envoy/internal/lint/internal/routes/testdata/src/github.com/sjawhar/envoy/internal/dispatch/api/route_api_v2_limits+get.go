package api

import (
	"net/http"
	"strconv"
)

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row GET "/limits" (*api.server).listUsers query=api.usersQuery in route_api_v2_limits+get.go | GET /api/v1/limits, GET /api/v2/limits v2bound\E$`
	least, most := pageLimits()
	words := func(n int) string { return strconv.Itoa(n) }
	return routeRow{
		Method: http.MethodGet, Pattern: "/limits",
		Description: "limit " + words(least) + " to " + words(most),
		Handler:     s.listUsers,
		Query:       usersQuery{},
	}
})
