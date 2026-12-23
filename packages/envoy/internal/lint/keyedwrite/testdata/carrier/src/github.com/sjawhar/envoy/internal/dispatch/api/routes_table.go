// Package api stands in for the server's package api: a keyed route that takes a spec root's terms
// lock on a transaction, beside a type whose QueryRow sends the statement it is handed on the pool.
package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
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

func (s *server) postSpec(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, _ := s.pool.Begin(ctx)
	_ = lockSpecTerms(ctx, tx, "ACME-1")
}

// lockSpecTerms takes root's terms lock on tx, which runs it inside itself.
func lockSpecTerms(ctx context.Context, tx pgx.Tx, root string) error {
	return advisorystore.LockSpecTerms(root).Scan(ctx, tx, nil)
}

// dialed sends each statement it is handed on the pool: a carrier of the SQL its QueryRow takes,
// which an interface's QueryRow resolves to.
type dialed struct{ pool *store.Pool }

func (d dialed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.pool.QueryRow(ctx, sql, args...)
}
