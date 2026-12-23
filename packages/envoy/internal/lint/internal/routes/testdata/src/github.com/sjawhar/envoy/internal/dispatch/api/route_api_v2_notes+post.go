package api

import "net/http"

// The server serves a row with a Recovery binding with what the binding gives, whatever its
// Handler names.
var _ = declareRow(func(s *server) routeRow { // want `^\Qprobe: row POST "/notes" (*api.server).listUsers onlyV2 in route_api_v2_notes+post.go | POST /api/v2/notes keyed v2bound\E$`
	return routeRow{
		Method: http.MethodPost, Pattern: "/notes", Versions: onlyV2,
		Handler:  s.getIndexV2,
		Recovery: bindRecoveryRoute[commentPoint](recoveryHandle[commentPoint]{}, s.createNote, s.replayComment, nil),
	}
})
