// Package api declares one route of each field the rule reads that the route reader cannot read,
// beside a keyed route that checks its body.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type routeVersions int

const (
	bothVersions routeVersions = iota
	onlyV2
)

type bodyKind int

const (
	bodyNone bodyKind = iota
	bodyJSON
)

type routeShape struct{ Request any }

type requestBody struct {
	Kind bodyKind
	Type any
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
	Method     string
	Pattern    string
	Handler    http.HandlerFunc
	Versions   routeVersions
	OfINFRA979 bool
	Body       requestBody
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

// Values the reader cannot read: none is a constant, a literal, nor a method of package api.
var (
	method   = http.MethodPost
	pattern  = "/api/v1/held"
	handler  = (*server).postComment
	hook     = false
	versions = bothVersions
	marked   = false
	body     = requestBody{Kind: bodyJSON, Type: commentInput{}}
	shape    = routeShape{Request: commentInput{}}
	reason   = "left alone"
)

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment, Shape: routeShape{Request: commentInput{}}})

var _ = declareRoute(routeDecl{Method: method, Pattern: "/api/v1/method", Handler: (*server).postComment})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: pattern, Handler: (*server).postComment})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/handler", Handler: handler})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/hook", Handler: (*server).postComment, TestHook: hook})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/shape", Handler: (*server).postComment, Shape: shape})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/versions", Handler: s.postComment, Versions: versions}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/marked", Handler: s.postComment, OfINFRA979: marked}
})

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/body", Handler: s.postComment, Body: body}
})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/reason", Handler: (*server).postComment, DecisionBlockExempt: reason})

type server struct{}

type apiError struct{}

func blockBoundError(err error) *apiError { return nil }

type commentInput struct {
	Body string `json:"body"`
}

func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	_ = blockBoundError(itemblocks.Check("body", r.FormValue("body")))
}
