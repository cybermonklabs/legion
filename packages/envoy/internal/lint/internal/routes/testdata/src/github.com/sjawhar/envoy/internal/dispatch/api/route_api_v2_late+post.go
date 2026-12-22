package api

import "net/http"

var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/late"  onlyV2 unread=Handler in route_api_v2_late+post.go | POST /api/v2/late keyed v2bound\E$`
	return routeRow{
		Method: http.MethodPost, Pattern: "/late", Versions: onlyV2,
		Recovery: bindRecoveryRoute(recoveryHandle[commentPoint]{}, s.createLate, s.replayComment, nil), // want `^\Qprobe: unknown Handler: a Recovery the reader cannot read: it knows a Recovery as a call of bindRecoveryRoute\E`
	}
})
