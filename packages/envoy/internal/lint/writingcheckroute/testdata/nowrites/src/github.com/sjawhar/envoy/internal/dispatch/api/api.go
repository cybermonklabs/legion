// Package api stands in for a package api whose route table holds no write: the rule would pass
// by seeing nothing.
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

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Handler: (*server).listComments, Writing: writingRoute{Reader: readerComment}})

func (s *server) writingCheck(r *http.Request, input any) {}

func (s *server) listComments(w http.ResponseWriter, r *http.Request) { s.writingCheck(r, nil) }
