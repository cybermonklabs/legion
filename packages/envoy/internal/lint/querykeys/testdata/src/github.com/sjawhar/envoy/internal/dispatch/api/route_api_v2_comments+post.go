package api

import "net/http"

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/comments", Query: commentQuery{},
		Recovery: bindRecoveryRoute(recoveryHandle[commentPoint]{}, s.createComment, s.replayComment, nil),
	}
})
