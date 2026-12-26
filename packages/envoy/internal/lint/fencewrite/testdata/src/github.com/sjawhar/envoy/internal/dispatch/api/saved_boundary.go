package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var savedBoundaryExecs = []func(*store.Pool, context.Context, string, ...any) error{
	(*store.Pool).Exec,
}

var savedBoundaryUnrelated = []func(*store.Pool, context.Context, string, ...any) error{
	unrelatedBoundaryExec,
}

func unrelatedBoundaryExec(*store.Pool, context.Context, string, ...any) error { return nil }

func (s *server) postSavedBoundary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = savedBoundaryExecs[0](s.pool, ctx, "select id from saved_boundary")
	rangeSavedBoundary(ctx, s.pool, savedBoundaryExecs)
	rangeSavedBoundary(ctx, s.pool, savedBoundaryUnrelated)
	var tx pgx.Tx
	rangeSavedBoundaryTx(ctx, tx, []func(pgx.Tx, context.Context, string, ...any) error{pgx.Tx.Exec})
	var savepoint nestedSavepoint
	rangeSavedBoundaryBegin(ctx, []func(context.Context) (pgx.Tx, error){savepoint.Begin, unrelatedSavedBegin})
}

func rangeSavedBoundary(ctx context.Context, pool *store.Pool, callbacks []func(*store.Pool, context.Context, string, ...any) error) {
	for _, callback := range callbacks {
		_ = callback(pool, ctx, "select id from saved_boundary")
	}
}

func rangeSavedBoundaryTx(ctx context.Context, tx pgx.Tx, callbacks []func(pgx.Tx, context.Context, string, ...any) error) {
	for _, callback := range callbacks {
		_ = callback(tx, ctx, "update saved_boundary set transaction = true")
	}
}

func rangeSavedBoundaryBegin(ctx context.Context, callbacks []func(context.Context) (pgx.Tx, error)) {
	for _, callback := range callbacks {
		commit(callback(ctx))
	}
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/saved-boundary", Handler: s.postSavedBoundary, Scope: scopeProject, Versions: onlyV2}
})

func (s *server) postSavedAppendBoundary(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	appended := append(savedBoundaryExecs, savedBoundaryUnrelated...)
	_ = appended[0](s.pool, ctx, "select id from saved_append_boundary")
	_ = appended[0](s.pool, ctx, "update saved_append_boundary set retained = true")
	unrelated := append(savedBoundaryUnrelated, savedBoundaryUnrelated...)
	_ = unrelated[0](s.pool, ctx, "update saved_append_boundary set unrelated = true")
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/saved-append-boundary", Handler: s.postSavedAppendBoundary, Scope: scopeProject, Versions: onlyV2}
})
