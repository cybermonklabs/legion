package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeRow struct {
	Method   string
	Pattern  string
	Handler  http.HandlerFunc
	Versions routeVersions
}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

var routeDecls []routeDecl

func declareRoute(route routeDecl) bool {
	routeDecls = append(routeDecls, route)
	return true
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/comments/{id}", Handler: s.editCommentV2, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/comments/{id}", Handler: s.deleteCommentV2, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/asks/{id}/state", Handler: s.putAskStateV2, Versions: onlyV2}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/asks/{id}", Handler: s.editAskV2, Versions: onlyV2}
})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/comments/{id}", Handler: (*server).editComment})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/reopen", Handler: (*server).reopenComment})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/messages/{id}", Handler: (*server).editMessage})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/answer", Handler: (*server).answerAsk})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/asks/{id}", Handler: (*server).editAsk})

var _ = declareRoute(routeDecl{Method: http.MethodPut, Pattern: "/api/v1/asks/{id}/asked-of", Handler: (*server).handAskOn})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/decline", Handler: (*server).declineAsk})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/checks/{id}/retract", Handler: (*server).retractCheck})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/results/{id}/retract", Handler: (*server).retractCheckResult})
