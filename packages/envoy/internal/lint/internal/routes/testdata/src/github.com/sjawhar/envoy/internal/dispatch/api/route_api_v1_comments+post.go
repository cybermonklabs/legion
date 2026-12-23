package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: POST "/api/v1/comments" the function literal at recovery.go:31:9 in route_api_v1_comments+post.go | POST /api/v1/comments keyed\E$`
	Method:  http.MethodPost,
	Pattern: "/api/v1/comments",
	Recovery: func(s *server) recoveryRoute {
		return bindRecoveryRoute(recoveryHandle[commentPoint]{}, s.createComment, s.replayComment, nil)
	},
})
