package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/replies" the function literal at recovery.go:35:9 onlyV2 in route_api_v2_replies+post.go | POST /api/v2/replies keyed v2bound\E$`
	return routeRow{
		Method: http.MethodPost, Pattern: "/replies", Versions: onlyV2,
		Recovery: bindRecoveryRoute(recoveryHandle[commentPoint]{}, s.createReply, s.replayComment, nil).
			onlyWhen(hasBody),
	}
})
