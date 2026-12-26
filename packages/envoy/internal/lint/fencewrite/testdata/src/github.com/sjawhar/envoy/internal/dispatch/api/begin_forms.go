package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type poolAlias = *store.Pool
type transactionAlias = pgx.Tx
type optionsAlias = pgx.TxOptions

type aliasedBeginner interface {
	Begin(context.Context) (transactionAlias, error)
	BeginTx(context.Context, optionsAlias) (transactionAlias, error)
}

type nestedSavepoint interface {
	framePool
	Commit(context.Context) error
}

func (s *server) postBeginForms(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	embedded := struct{ *store.Pool }{s.pool}
	commit(embedded.Begin(ctx))
	commit(embedded.BeginTx(ctx, pgx.TxOptions{}))
	commit(embedded.Begin(context.Background()))
	commit(embedded.BeginTx(context.Background(), pgx.TxOptions{}))
	var alias poolAlias = s.pool
	commit(alias.Begin(ctx))
	commit(alias.BeginTx(ctx, pgx.TxOptions{}))
	commit(alias.Begin(context.Background()))
	commit(alias.BeginTx(context.Background(), pgx.TxOptions{}))
	var aliased aliasedBeginner = s.pool
	commit(aliased.Begin(ctx))
	commit(aliased.BeginTx(ctx, pgx.TxOptions{}))
	commit(aliased.Begin(context.Background()))
	commit(aliased.BeginTx(context.Background(), pgx.TxOptions{}))
	var savepoint nestedSavepoint
	commit(savepoint.Begin(context.Background()))
	var pointerTransaction interface {
		Begin(context.Context) (*pgx.Tx, error)
	}
	_, _ = pointerTransaction.Begin(context.Background())
	var pointerOptions interface {
		BeginTx(context.Context, *pgx.TxOptions) (pgx.Tx, error)
	}
	_, _ = pointerOptions.BeginTx(context.Background(), nil)
	_ = pgx.BeginFunc(ctx, embedded, func(pgx.Tx) error { return nil })
	_ = pgx.BeginTxFunc(ctx, alias, pgx.TxOptions{}, func(pgx.Tx) error { return nil })
	_ = pgx.BeginFunc(ctx, aliased, func(transactionAlias) error { return nil })
	_ = pgx.BeginTxFunc(ctx, aliased, optionsAlias{}, func(transactionAlias) error { return nil })
	_ = pgx.BeginFunc(context.Background(), embedded, func(pgx.Tx) error { return nil })
	_ = pgx.BeginTxFunc(context.Background(), alias, pgx.TxOptions{}, func(pgx.Tx) error { return nil })
	_ = pgx.BeginFunc(context.Background(), aliased, func(transactionAlias) error { return nil })
	_ = pgx.BeginTxFunc(context.Background(), aliased, optionsAlias{}, func(transactionAlias) error { return nil })
	s.postSavedMethods(w, r)
	s.postSavedValues(w, r)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/begin-forms", Handler: s.postBeginForms, Scope: scopeProject, Versions: onlyV2}
})
