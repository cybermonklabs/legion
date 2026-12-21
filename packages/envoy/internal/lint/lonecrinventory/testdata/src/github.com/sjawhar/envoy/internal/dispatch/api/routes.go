package api

import "net/http"

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/require", Handler: (*server).postRequire})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/from", Handler: (*server).postFrom})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/recorded", Handler: (*server).postRecorded})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/writer", Handler: (*server).postWriter})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/daemon", Handler: (*server).postDaemon})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/correction", Handler: (*server).postCorrection})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/remover", Handler: (*server).postRemover})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/follower", Handler: (*server).postFollower})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/direct", Handler: (*server).postDirect})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/actors/system", Handler: (*server).postSystem})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodGet, Pattern: "/people", Handler: s.listPeople}
})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/issues", Handler: (*server).listIssues})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/claims", Handler: (*server).postClaim})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/acts", Handler: (*server).postAct})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/asks/{id}/state", Handler: s.putAskState, Versions: onlyV2, Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
		"answered": answerInput{},
		"declined": &declineInput{},
		"noted":    noteInput{},
	}}}
})

var markArms = map[string]any{"pin": pinInput{}, "flag": flagInput{}}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/marks", Handler: s.postMark, Body: requestBody{Kind: bodyKindUnion, Arms: markArms}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/agents/{session_id}/interrupts", Handler: (*server).postInterrupt})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/deliveries", Handler: (*server).postDelivery})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/labels", Handler: (*server).postLabels})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/_test/peek", Handler: (*server).listPeek, TestHook: true})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/pins/{id}", Handler: s.deletePin}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/notes", Handler: s.postNote, NoRequestKey: true}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/checks", Handler: (*server).postCheck})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/deploys", Handler: (*server).postDeploy})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/groups", Handler: (*server).postGroup})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/groups/{id}/sessions", Handler: (*server).postGroupSessions})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/groups/{id}/rename", Handler: (*server).postGroupRename})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/catalogue", Handler: (*server).listCatalogue})
