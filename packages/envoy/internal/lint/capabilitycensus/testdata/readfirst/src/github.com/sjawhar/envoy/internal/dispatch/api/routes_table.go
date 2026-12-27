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
	HidesRow func(id string) error
}

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	HidesRow func(id string) error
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
	return routeRow{Method: http.MethodPatch, Pattern: "/comments/{id}", Handler: s.editCommentV2, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/comments/{id}", Handler: s.deleteCommentV2, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/asks/{id}/state", Handler: s.putAskStateV2, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/asks/{id}", Handler: s.editAskV2, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/comments/{id}", Handler: (*server).editComment, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/reopen", Handler: (*server).reopenComment, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/messages/{id}", Handler: (*server).editMessage, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/answer", Handler: (*server).answerAsk, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/asks/{id}", Handler: (*server).editAsk, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPut, Pattern: "/api/v1/asks/{id}/asked-of", Handler: (*server).handAskOn, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/decline", Handler: (*server).declineAsk, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/checks/{id}/retract", Handler: (*server).retractCheck, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/results/{id}/retract", Handler: (*server).retractCheckResult, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve", Handler: (*server).resolveAsk, HidesRow: missingRow})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/asks/{id}/resolved-state", Handler: s.putResolvedAskState, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/asks/{id}/resolve", Handler: s.resolveAskCorrectly, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/messages/{id}", Handler: s.deleteMessageV2, Versions: onlyV2, HidesRow: missingRow}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-unchecked", Handler: (*server).resolveAskWithoutWorkerCheck, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-chain", Handler: (*server).resolveAskThroughWorker, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-before-check", Handler: (*server).resolveAskBeforeReadCheck, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-in-check", Handler: (*server).resolveAskInCheck, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-in-check-literal", Handler: (*server).resolveAskInCheckLiteral, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-in-helper-check", Handler: (*server).resolveAskInHelperCheck, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-in-check-plain", Handler: (*server).resolveAskInCheckPlain, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-in-guarded-helper", Handler: (*server).resolveAskInGuardedHelper, HidesRow: missingRow})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks/{id}/resolve-in-refusing-helper", Handler: (*server).resolveAskInRefusingHelper, HidesRow: missingRow})
