// Package api stands in for the server's package api: the statements its keyed handlers send
// through an interface that may hold the pool.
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

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/deliveries", Handler: (*server).postDelivery})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/issues", Handler: (*server).postIssue})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/marks", Handler: (*server).postMarks})

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/shapes", Handler: (*server).postShapes})

type server struct{ pool *store.Pool }

// queryer is what a function that runs inside a transaction or on the pool takes.
type queryer interface {
	Exec(ctx context.Context, sql string, args ...any) error
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	SendBatch(ctx context.Context, batch any) error
}

func (s *server) postDelivery(w http.ResponseWriter, r *http.Request) {
	_ = s.loadMessage(r.Context(), s.pool, "m-1")
}

func (s *server) postIssue(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tx, _ := s.pool.Begin(ctx)
	_ = s.writeNearCopyCheck(ctx, tx, "i-1")
	_ = s.writeNearCopyCheckApart(ctx, "i-1")
}

func (s *server) postMarks(w http.ResponseWriter, r *http.Request) {
	_ = s.writeMarksIn(r.Context(), r.URL.Path == "/shared")
}
