// Package api stands in for the server's package api: its route table, as the route reader reads
// one, and its handlers.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type routeDecl struct {
	Method   string
	Pattern  string
	Handler  func(*server, http.ResponseWriter, *http.Request)
	Recovery func(*server) recoveryRoute
	TestHook bool
}

type routeRow struct {
	Method     string
	Pattern    string
	Handler    http.HandlerFunc
	Recovery   recoveryRoute
	Versions   routeVersions
	OfINFRA979 bool
}

var routeRegistry []routeDecl

func declareRoute(route routeDecl) routeDecl {
	routeRegistry = append(routeRegistry, route)
	return route
}

var rowRegistry []func(*server) routeRow

func declareRow(row func(*server) routeRow) bool {
	rowRegistry = append(rowRegistry, row)
	return true
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Handler: (*server).getComments})

var _ = declareRoute(routeDecl{Method: http.MethodPut, Pattern: "/api/v1/notes", Handler: (*server).putNoteV1})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/_test/reset", Handler: (*server).reset, TestHook: true})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/notes/{id}", Handler: s.putNote}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/marks/{id}", OfINFRA979: true, Handler: s.deleteMark}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/messages", Handler: s.postMessage, Versions: onlyV2}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/spec-results", Handler: (*server).recordSpecCheckResult})

var _ = declareRoute(routeDecl{Method: http.MethodPatch, Pattern: "/api/v1/notes/{id}", Handler: (*server).patchNote})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/notes/{id}", Handler: s.deleteNote}
})

var _ = declareRoute(routeDecl{Method: http.MethodPut, Pattern: "/api/v1/_test/clock", Handler: (*server).setClock, TestHook: true})

var _ = declareRoute(routeDecl{Method: http.MethodDelete, Pattern: "/api/v1/_test/clock", Handler: (*server).clearClock, TestHook: true})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/replies", Recovery: func(s *server) recoveryRoute {
	return bindRecoveryRoute(recoveryHandle[replyPoint]{}, s.createReply, s.replayReply, nil)
}})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/replies", Versions: onlyV2,
		Recovery: bindRecoveryRoute(recoveryHandle[replyPoint]{}, s.createReplyV2, s.replayReply, nil).onlyWhen(hasReply),
	}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/notes", Versions: onlyV2,
		Recovery: bindRecoveryRoute(recoveryHandle[notePoint]{}, s.createNoteV2, s.replayNote, nil),
	}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/pins", Recovery: func(s *server) recoveryRoute {
	return bindRecoveryRoute[pinPoint](recoveryHandle[pinPoint]{}, s.createPin, s.replayPin, nil)
}})

// The binding of /api/v1/drafts is no single return, so the reader cannot read what serves it.
var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/drafts", Recovery: func(s *server) recoveryRoute {
	route := bindRecoveryRoute(recoveryHandle[replyPoint]{}, s.createReply, s.replayReply, nil)
	return route
}})
