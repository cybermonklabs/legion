package docs

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Service) SavedMethods(ctx context.Context, sql string) {
	begin := s.pool.Begin
	beginTx := (*store.Pool).BeginTx
	if tx, err := begin(ctx); err == nil {
		_ = tx.Commit(ctx)
	}
	if tx, err := beginTx(s.pool, ctx, pgx.TxOptions{}); err == nil {
		_ = tx.Commit(ctx)
	}
	exec := (*store.Pool).Exec
	_ = exec(s.pool, ctx, sql)
}

func (s *Service) SavedBegin() func(context.Context) (pgx.Tx, error) {
	return s.pool.Begin
}

func (s *Service) SavedExec() func(*store.Pool, context.Context, string, ...any) error {
	return (*store.Pool).Exec
}
