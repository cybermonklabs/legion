// Package api stands in for the server's package api: its route table, as the route reader reads
// one, its request types and its handlers.
package api

import "net/http"

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
	bodyStateUnion
	bodyKindUnion
)

type routeShape struct{ Request any }

type requestBody struct {
	Kind bodyKind
	Type any
	Arms map[string]any
}

type routeDecl struct {
	Method              string
	Pattern             string
	Handler             func(*server, http.ResponseWriter, *http.Request)
	TestHook            bool
	Shape               routeShape
	DecisionBlockExempt string
}

type routeRow struct {
	Method                   string
	Pattern                  string
	Handler                  http.HandlerFunc
	Versions                 routeVersions
	OfINFRA979, NoRequestKey bool
	Body                     requestBody
	DecisionBlockExempt      string
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment, Shape: routeShape{Request: commentInput{}}})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/messages", Handler: s.postMessage, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPatch, Pattern: "/comments/{id}", Handler: s.editComment, Body: requestBody{Kind: bodyJSON, Type: editCommentInput{}}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/broadcasts", Handler: s.postBroadcast, Body: requestBody{Kind: bodyJSON, Type: &broadcastInput{}}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/asks/{id}/state", Handler: s.putAskState, Body: requestBody{Kind: bodyStateUnion, Arms: map[string]any{
		"answered": answerInput{},
		"resolved": resolveInput{},
	}}}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/marks/{id}", Handler: s.putMark, Body: requestBody{Kind: bodyKindUnion, Arms: markArms}}
})

var markArms = map[string]any{"note": noteInput{}}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/reasons", Handler: (*server).postReason, Shape: routeShape{Request: reasonInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/lists", Handler: (*server).postList, Shape: routeShape{Request: listInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/asks", Handler: (*server).postAsk, Shape: routeShape{Request: commentInput{}}, DecisionBlockExempt: askExemption})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/handoffs", Handler: s.postHandoff, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}, DecisionBlockExempt: "a handoff's body is " + "JSON"}
})

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Handler: (*server).getComments, Shape: routeShape{Request: commentInput{}}, DecisionBlockExempt: "a read"})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/drafts/{id}", Handler: s.deleteDraft, OfINFRA979: true, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/_test/seed", Handler: (*server).seed, TestHook: true, Shape: routeShape{Request: commentInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/notes", Handler: (*server).postNote, Shape: routeShape{Request: commentInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/wordings", Handler: (*server).postWording, Shape: routeShape{Request: commentInput{}}})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodDelete, Pattern: "/notes/{id}", Handler: s.deleteNote, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/nested", Handler: (*server).postNested, Shape: routeShape{Request: nestedInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/replies", Handler: (*server).postReply, Shape: routeShape{Request: commentInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/drafts", Handler: (*server).postDraft, Shape: routeShape{Request: commentInput{}}})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/pins", Handler: (*server).postPin})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/projects/{key}/rank", Handler: s.postRank, NoRequestKey: true, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/exempt-reasons", Handler: (*server).postExemptReason, Shape: routeShape{Request: reasonInput{}}, DecisionBlockExempt: "a reason is left alone"})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPut, Pattern: "/exempt-marks/{id}", Handler: s.putExemptMark, Body: requestBody{Kind: bodyJSON, Type: commentInput{}}, DecisionBlockExempt: "an exempt mark"}
})

// askExemption is why the ask route leaves an ask block in its body unrefused.
const askExemption = "asks are left alone"
