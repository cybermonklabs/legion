// Package api stands in for a package api whose writing check is gone: a write whose prose
// policy names a reader rule calls a function of another name.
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

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment, Writing: writingRoute{Reader: readerComment}})

// readProse is what the check was renamed to.
func (s *server) readProse(r *http.Request, input any) {}

func (s *server) postComment(w http.ResponseWriter, r *http.Request) { s.readProse(r, nil) }
