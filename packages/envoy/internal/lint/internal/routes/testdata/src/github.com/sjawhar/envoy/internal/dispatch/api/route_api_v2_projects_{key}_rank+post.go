package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/projects/{key}/rank" (*api.server).listUsers nokey in route_api_v2_projects_{key}_rank+post.go | POST /api/v1/projects/{key}/rank, POST /api/v2/projects/{key}/rank v2bound\E$`
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/rank", Handler: s.listUsers, NoRequestKey: true}
})
