package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) ownerOperations(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = store.AsOwnerIn(ctx, s.pool, "read", func(q store.Queryer) error {
		return q.Query(ctx, "select id from issues")
	})
	_ = store.AsOwnerIn(ctx, s.pool, "read", func(q store.Queryer) error {
		return q.QueryRow(ctx, "select id from issues")
	})
	_ = store.AsOwnerIn(ctx, s.pool, "write", func(q store.Queryer) error {
		return q.Query(ctx, "update issues set title = $1")
	})
	_ = store.AsOwnerIn(ctx, s.pool, "write", func(q store.Queryer) error {
		return q.QueryRow(ctx, "select embeddings_enqueue($1, $2, $3)")
	})
	_ = store.AsOwnerIn(ctx, s.pool, "unknown", func(q store.Queryer) error {
		return q.Query(ctx, r.Header.Get("q"))
	})
	_ = store.AsOwnerIn(ctx, s.pool, "unknown", func(q store.Queryer) error {
		return q.QueryRow(ctx, r.Header.Get("q"))
	})
	_ = store.OwnerQuery(ctx, s.pool, "select id from issues")
	_ = store.OwnerQuery(ctx, s.pool, "delete from issues where key = $1")
	_ = store.OwnerQuery(ctx, s.pool, r.Header.Get("q"))
	_ = store.OwnerQueryRow(ctx, s.pool, "select id from issues")
	_ = store.OwnerQueryRow(ctx, s.pool, "update issues set title = $1 returning key")
	_ = store.OwnerQueryRow(ctx, s.pool, r.Header.Get("q"))
	_ = s.other.SendBatch(ctx, nil)
}

var _ = declareRoute(routeDecl{Method: http.MethodPost, Pattern: "/api/v1/owner-operations", Handler: (*server).ownerOperations})
