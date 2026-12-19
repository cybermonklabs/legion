// Package api stands in for a package api one of whose routes holds its prose policy in a
// variable, which the route reader does not read: the rule cannot tell whether that route writes
// prose, and says so rather than passing it over.
package api

import "net/http"

type server struct{}

type readerRule string

const readerComment readerRule = "comment"

type writingRoute struct {
	Reader readerRule
	DryRun string
}

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
	Writing writingRoute
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) bool) bool { return true }

// commentWriting is a prose policy a variable holds.
var commentWriting = writingRoute{Reader: readerComment}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment, Writing: commentWriting})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/messages", Handler: (*server).postMessage, Writing: writingRoute{Reader: readerComment}})

func (s *server) writingCheck(r *http.Request, input any) {}

// postComment checks nothing, but the rule cannot read its policy to judge it.
func (s *server) postComment(w http.ResponseWriter, r *http.Request) {}

func (s *server) postMessage(w http.ResponseWriter, r *http.Request) { s.writingCheck(r, nil) }
