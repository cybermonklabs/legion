package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// postExpressed hands contexts through method expressions, whose first argument is the receiver,
// not the callee's first parameter.
func (s *server) postExpressed(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	commit((*server).begin(s, context.Background()))
	commit((*server).begin(s, ctx))
	commit(s.pool.Begin((*docs.Service).Derive(s.docs, context.Background())))
	commit(s.pool.Begin((*docs.Service).Derive(s.docs, ctx)))
}

// begin begins a transaction of the shared pool on ctx.
func (s *server) begin(ctx context.Context) (pgx.Tx, error) {
	return s.pool.Begin(ctx)
}
