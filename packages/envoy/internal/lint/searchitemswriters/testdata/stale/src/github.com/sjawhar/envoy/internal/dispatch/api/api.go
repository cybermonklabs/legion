// Package api stands in for the server's package api, whose stops the census names have gone
// stale: one is gone, one no route reaches, and one stops no write of search_items.
package api

import (
	"context"
	"net/http"
)

type server struct{ tx tx }

type tx interface {
	Exec(ctx context.Context, sql string) error
}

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

var _ = declareRoute(routeDecl{Method: http.MethodGet, Pattern: "/api/v1/search", Handler: (*server).search})

func (s *server) search(w http.ResponseWriter, r *http.Request) {
	s.drainsNothing(r.Context())
}

// drainsNothing is a stop a route reaches, past which no write of search_items lies.
func (s *server) drainsNothing(ctx context.Context) {
	s.tx.Exec(ctx, "select pg_advisory_xact_lock(1)")
}

// unreached is a stop no route reaches.
func (s *server) unreached(ctx context.Context) {
	s.tx.Exec(ctx, "select pg_advisory_xact_lock(2)")
}
