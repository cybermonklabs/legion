// Package api stands in for the server's package api: a keyed route that takes a spec root's terms
// lock through a queryer the route hands the pool.
package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/specs", Handler: (*server).postSpec})

type server struct{ pool *store.Pool }

// queryer is what a function that runs inside a transaction or on the pool takes.
type queryer interface {
	Exec(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (s *server) postSpec(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = lockSpecTerms(ctx, s.pool, "ACME-1")
	_ = lockSpecTermsWriting(ctx, s.pool, "ACME-1")
	tx, _ := s.pool.Begin(ctx)
	_ = lockInTransaction(ctx, tx, "ACME-1")
	_ = lockLater("ACME-1")
}
