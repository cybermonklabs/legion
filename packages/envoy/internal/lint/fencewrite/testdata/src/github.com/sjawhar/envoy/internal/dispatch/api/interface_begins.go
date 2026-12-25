package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

type framePool interface {
	Begin(context.Context) (pgx.Tx, error)
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

type frameSavepoint interface {
	Begin(context.Context) (pgx.Tx, error)
	Commit(context.Context) error
}

func (s *server) postInterfaced(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var pool framePool = s.pool
	commit(pool.Begin(ctx))
	commit(pool.Begin(s.docs.Derive(ctx)))
	commit(pool.Begin(context.Background()))
	commit(pool.BeginTx(context.Background(), pgx.TxOptions{}))
	_ = pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error { return nil })
	_ = pgx.BeginTxFunc(context.Background(), pool, pgx.TxOptions{}, func(tx pgx.Tx) error { return nil })
	s.beginWrapped(context.Background(), pool)
	s.beginWrapped(ctx, pool)
	s.beginSavepoint(context.Background(), nil)
	var unrelated interface {
		Begin(context.Context) (string, error)
	}
	_, _ = unrelated.Begin(context.Background())
	var wrongContext interface{ Begin(string) (pgx.Tx, error) }
	_, _ = wrongContext.Begin("not a context")
	var wrongOptions interface {
		BeginTx(context.Context, int) (pgx.Tx, error)
	}
	_, _ = wrongOptions.BeginTx(context.Background(), 1)
}

func (s *server) beginWrapped(ctx context.Context, pool framePool) {
	commit(pool.Begin(ctx))
}

func (s *server) beginSavepoint(ctx context.Context, tx frameSavepoint) {
	commit(tx.Begin(ctx))
}
