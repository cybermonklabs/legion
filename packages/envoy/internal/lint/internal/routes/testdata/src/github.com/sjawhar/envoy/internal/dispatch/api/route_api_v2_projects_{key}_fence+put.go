package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row PUT "/projects/{key}/fence" (*api.server).listUsers raises scope=project replay=(*api.server).replayFence in route_api_v2_projects_{key}_fence+put.go | PUT /api/v1/projects/{key}/fence, PUT /api/v2/projects/{key}/fence keyed v2bound\E$`
	return routeRow{Method: http.MethodPut, Pattern: "/projects/{key}/fence", Handler: s.listUsers, Scope: scopeProject, Replay: s.replayFence, RaisesFence: true}
})
