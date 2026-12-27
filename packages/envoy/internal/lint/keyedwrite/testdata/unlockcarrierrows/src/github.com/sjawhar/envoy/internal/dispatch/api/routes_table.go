package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

type server struct{ pool *store.Pool }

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
func declareRow(func(*server) routeRow) bool { return true }

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/unlock", Handler: (*server).unlock})

func (s *server) unlock(w http.ResponseWriter, r *http.Request) {
	tx, _ := s.pool.Begin(r.Context())
	_, _ = advisorystore.Release().Try(r.Context(), tx)
	_, _ = advisorystore.Release().TryMethodExpr(r.Context(), tx)
}

type dialed struct{ pool *store.Pool }

func (d dialed) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	return d.pool.QueryRow(ctx, sql, args...)
}
