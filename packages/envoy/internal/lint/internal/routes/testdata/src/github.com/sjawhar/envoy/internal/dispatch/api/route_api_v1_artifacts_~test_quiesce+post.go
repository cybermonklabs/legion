package api

import "net/http"

var _ = declareRoute(routeDecl{ // want `^\Qprobe: POST "/api/v1/artifacts/_test/quiesce" (*api.server).quiesce hook multipart dryrun request=api.quiesceInput in route_api_v1_artifacts_~test_quiesce+post.go | POST /api/v1/artifacts/_test/quiesce keyed, POST /api/v2/_test/artifacts/quiesce keyed\E$`
	Method:   http.MethodPost,
	Pattern:  "/api/v1/artifacts/_test/quiesce",
	Handler:  (*server).quiesce,
	TestHook: true,
	Shape:    routeShape{Status: http.StatusNoContent, Request: quiesceInput{}, Multipart: true},
	Writing:  writingRoute{DryRun: quiesceDryRun},
})
