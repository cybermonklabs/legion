package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/unread/writes" (*api.server).listUsers unread=Scope unread=RaisesFence unread=Replay in route_api_v2_unread_writes+post.go | POST /api/v1/unread/writes keyed, POST /api/v2/unread/writes keyed v2bound\E$`
	return routeRow{Method: http.MethodPost, Pattern: "/unread/writes", Handler: s.listUsers,
		Scope:       classVar,  // want `^\Qprobe: unknown Scope: a Scope that is no string constant\E$`
		RaisesFence: hookVar,   // want `^\Qprobe: unknown RaisesFence: a RaisesFence that is no constant\E$`
		Replay:      replayVar} // want `^\Qprobe: unknown Replay: a Replay that is no method of package api, as s.name writes one, no call that builds one and no function literal\E$`
})
