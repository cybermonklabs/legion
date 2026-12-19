// Package api has lost blockBoundError, the helper that words the shared check's answer: its
// comment write words the answer itself.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type server struct{}

type routeShape struct{ Request any }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
	Shape   routeShape
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

type commentInput struct {
	Body string `json:"body"`
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/comments", Handler: (*server).postComment, Shape: routeShape{Request: commentInput{}}})

func (s *server) postComment(w http.ResponseWriter, r *http.Request) {
	if err := itemblocks.Check("body", r.FormValue("body")); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
	}
}
