package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/broadcasts" (*api.server).listUsers scope=deployment replay@7 in route_api_v2_broadcasts+post.go | POST /api/v1/broadcasts keyed, POST /api/v2/broadcasts keyed v2bound\E$`
	return routeRow{Method: http.MethodPost, Pattern: "/broadcasts", Handler: s.listUsers, Scope: scopeDeployment,
		Replay: replayRecovered(s, s.replayBroadcast)}
})
