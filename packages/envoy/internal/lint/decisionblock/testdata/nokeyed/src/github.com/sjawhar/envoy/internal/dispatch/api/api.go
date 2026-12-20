// Package api serves no keyed route: its table holds a GET alone, so the rule would pass by
// seeing nothing.
package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

type server struct{}

type apiError struct{}

func blockBoundError(err error) *apiError { return nil }

type routeDecl struct {
	Method  string
	Pattern string
	Handler func(*server, http.ResponseWriter, *http.Request)
}

type routeRow struct {
	Method  string
	Pattern string
	Handler http.HandlerFunc
}

func declareRoute(route routeDecl) routeDecl { return route }

func declareRow(row func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/comments", Handler: (*server).getComments})

func (s *server) getComments(w http.ResponseWriter, r *http.Request) {
	_ = blockBoundError(itemblocks.Check("body", r.FormValue("body")))
}
