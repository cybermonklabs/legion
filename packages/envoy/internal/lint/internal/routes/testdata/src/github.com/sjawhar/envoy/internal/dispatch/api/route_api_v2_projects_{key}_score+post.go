package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/projects/{key}/score" (*api.server).listUsers unread=NoRequestKey in route_api_v2_projects_{key}_score+post.go | POST /api/v1/projects/{key}/score keyed, POST /api/v2/projects/{key}/score keyed v2bound\E$`
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/score", Handler: s.listUsers, NoRequestKey: hookVar} // want `^\Qprobe: unknown NoRequestKey: a NoRequestKey that is no constant\E$`
})
