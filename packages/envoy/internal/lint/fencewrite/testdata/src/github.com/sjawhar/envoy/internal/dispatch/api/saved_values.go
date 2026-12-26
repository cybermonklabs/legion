package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) postSavedValues(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	returnedBegin := s.docs.SavedBegin()
	commit(returnedBegin(ctx))
	commit(returnedBegin(context.Background()))
	returnedExec := s.docs.SavedExec()
	_ = returnedExec(s.pool, ctx, "select id from saved_values")
	_ = returnedExec(s.pool, ctx, "update saved_values set returned = true")
	held := struct {
		begin func(context.Context) (pgx.Tx, error)
	}{begin: s.pool.Begin}
	commit(held.begin(ctx))
	commit(held.begin(context.Background()))
	expressed := struct {
		exec func(*store.Pool, context.Context, string, ...any) error
	}{exec: (*store.Pool).Exec}
	_ = expressed.exec(s.pool, ctx, "select id from saved_values")
	_ = expressed.exec(s.pool, ctx, "update saved_values set field = true")
	savedParameterBegin(ctx, s.pool.Begin)
	savedParameterBegin(context.Background(), s.pool.Begin)
	savedParameterExec(ctx, "select id from saved_values", (*store.Pool).Exec, s.pool)
	savedParameterExec(ctx, "update saved_values set parameter = true", (*store.Pool).Exec, s.pool)
}

func savedParameterBegin(ctx context.Context, begin func(context.Context) (pgx.Tx, error)) {
	commit(begin(ctx))
}

func savedParameterExec(ctx context.Context, sql string, exec func(*store.Pool, context.Context, string, ...any) error, pool *store.Pool) {
	_ = exec(pool, ctx, sql)
}
