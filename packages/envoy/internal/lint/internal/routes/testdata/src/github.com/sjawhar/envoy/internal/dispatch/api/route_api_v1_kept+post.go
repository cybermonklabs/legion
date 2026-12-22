package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: POST "/api/v1/kept"  unread=Handler in route_api_v1_kept+post.go | POST /api/v1/kept keyed\E$`
	Method:   http.MethodPost,
	Pattern:  "/api/v1/kept",
	Recovery: func(s *server) recoveryRoute { return heldBinding }, // want `^\Qprobe: unknown Handler: a Recovery the reader cannot read\E`
})
