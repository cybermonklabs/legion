package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type savedEmbeddedPool struct{ *store.Pool }

type savedQueryer interface {
	Exec(context.Context, string, ...any) error
	Query(context.Context, string, ...any) error
	QueryRow(context.Context, string, ...any) error
}

func (s *server) postSavedMethods(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	begin := s.pool.Begin
	beginTx := s.pool.BeginTx
	commit(begin(ctx))
	commit(begin(context.Background()))
	commit(beginTx(ctx, pgx.TxOptions{}))
	commit(beginTx(context.Background(), pgx.TxOptions{}))
	beginExpression := (*store.Pool).Begin
	beginTxExpression := (*store.Pool).BeginTx
	commit(beginExpression(s.pool, ctx))
	commit(beginExpression(s.pool, context.Background()))
	commit(beginTxExpression(s.pool, ctx, pgx.TxOptions{}))
	commit(beginTxExpression(s.pool, context.Background(), pgx.TxOptions{}))
	beginAlias := begin
	beginAliasAgain := beginAlias
	commit(beginAliasAgain(ctx))
	commit(beginAliasAgain(context.Background()))
	embedded := savedEmbeddedPool{s.pool}
	promotedBegin := embedded.Begin
	promotedBeginTx := (*savedEmbeddedPool).BeginTx
	commit(promotedBegin(ctx))
	commit(promotedBegin(context.Background()))
	commit(promotedBeginTx(&embedded, ctx, pgx.TxOptions{}))
	commit(promotedBeginTx(&embedded, context.Background(), pgx.TxOptions{}))
	var alias poolAlias = s.pool
	aliasedBegin := alias.Begin
	aliasedBeginTx := poolAlias.BeginTx
	commit(aliasedBegin(ctx))
	commit(aliasedBegin(context.Background()))
	commit(aliasedBeginTx(alias, ctx, optionsAlias{}))
	commit(aliasedBeginTx(alias, context.Background(), optionsAlias{}))
	var interfaced aliasedBeginner = s.pool
	interfaceBegin := interfaced.Begin
	interfaceBeginTx := interfaced.BeginTx
	interfaceBeginExpression := aliasedBeginner.Begin
	interfaceBeginTxExpression := aliasedBeginner.BeginTx
	commit(interfaceBegin(ctx))
	commit(interfaceBegin(context.Background()))
	commit(interfaceBeginTx(ctx, optionsAlias{}))
	commit(interfaceBeginTx(context.Background(), optionsAlias{}))
	commit(interfaceBeginExpression(interfaced, ctx))
	commit(interfaceBeginExpression(interfaced, context.Background()))
	commit(interfaceBeginTxExpression(interfaced, ctx, optionsAlias{}))
	commit(interfaceBeginTxExpression(interfaced, context.Background(), optionsAlias{}))
	var savepoint nestedSavepoint
	savepointBegin := savepoint.Begin
	savepointBeginTx := nestedSavepoint.BeginTx
	commit(savepointBegin(context.Background()))
	commit(savepointBeginTx(savepoint, context.Background(), optionsAlias{}))
	possibleBegin := begin
	if ctx.Err() != nil {
		possibleBegin = savepoint.Begin
	}
	commit(possibleBegin(ctx))
	commit(possibleBegin(context.Background()))
	var wrongResult interface {
		Begin(context.Context) (*pgx.Tx, error)
	}
	wrongBegin := wrongResult.Begin
	_, _ = wrongBegin(context.Background())
	var wrongOptions interface {
		BeginTx(context.Context, *pgx.TxOptions) (pgx.Tx, error)
	}
	wrongBeginTx := wrongOptions.BeginTx
	_, _ = wrongBeginTx(context.Background(), nil)
	s.docs.SavedMethods(ctx, "select id from saved_methods")
	s.docs.SavedMethods(context.Background(), "update saved_methods set cross_package = true")
	s.savedStatements(ctx)
	var tx savedTransactionQueryer
	_ = savedInterfaceExec(ctx, s.pool, "update saved_methods set interface_bound = true")
	_ = savedInterfaceExec(ctx, tx, "update saved_methods set transaction_bound = true")
	_ = savedInterfaceExec(ctx, s.pool, "select id from saved_methods")
	_ = savedInterfaceQuery(ctx, s.pool, "update saved_methods set interface_expression = true")
	_ = savedInterfaceQuery(ctx, tx, "update saved_methods set transaction_expression = true")
	_ = savedInterfaceQuery(ctx, s.pool, "select id from saved_methods")
	foreignBeginTx := (*pgxpool.Pool).BeginTx
	commit(foreignBeginTx(nil, ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly}))
	commit(foreignBeginTx(nil, ctx, pgx.TxOptions{}))
}

func (s *server) savedStatements(ctx context.Context) {
	exec := s.pool.Exec
	query := s.pool.Query
	queryRow := s.pool.QueryRow
	copyFrom := s.pool.CopyFrom
	sendBatch := s.pool.SendBatch
	_ = exec(ctx, "update saved_methods set bound_exec = true")
	_ = query(ctx, "update saved_methods set bound_query = true")
	_ = queryRow(ctx, "update saved_methods set bound_row = true")
	_ = copyFrom(ctx, "saved_methods")
	_ = sendBatch(ctx, nil)
	_ = exec(ctx, "select id from saved_methods")
	_ = query(ctx, "select id from saved_methods")
	_ = queryRow(ctx, "select id from saved_methods")
	execExpression := (*store.Pool).Exec
	queryExpression := (*store.Pool).Query
	queryRowExpression := (*store.Pool).QueryRow
	copyFromExpression := (*store.Pool).CopyFrom
	sendBatchExpression := (*store.Pool).SendBatch
	_ = execExpression(s.pool, ctx, "update saved_methods set expressed_exec = true")
	_ = queryExpression(s.pool, ctx, "update saved_methods set expressed_query = true")
	_ = queryRowExpression(s.pool, ctx, "update saved_methods set expressed_row = true")
	_ = copyFromExpression(s.pool, ctx, "saved_methods")
	_ = sendBatchExpression(s.pool, ctx, nil)
	_ = execExpression(s.pool, ctx, "select id from saved_methods")
	_ = queryExpression(s.pool, ctx, "select id from saved_methods")
	_ = queryRowExpression(s.pool, ctx, "select id from saved_methods")
	execAlias := exec
	execAliasAgain := execAlias
	_ = execAliasAgain(ctx, "update saved_methods set aliased_exec = true")
	var tx pgx.Tx
	txExec := tx.Exec
	txExecExpression := pgx.Tx.Exec
	_ = txExec(ctx, "update saved_methods set transaction_exec = true")
	_ = txExecExpression(tx, ctx, "update saved_methods set transaction_expression = true")
	possibleExec := exec
	if ctx.Err() != nil {
		possibleExec = tx.Exec
	}
	_ = possibleExec(ctx, "update saved_methods set possible_exec = true")
	_ = (*store.Pool).Exec(s.pool, ctx, "select id from saved_methods")
	_ = (*store.Pool).Exec(s.pool, ctx, "update saved_methods set direct_exec = true")
	_ = (*store.Pool).Query(s.pool, ctx, "select id from saved_methods")
	_ = (*store.Pool).Query(s.pool, ctx, "update saved_methods set direct_query = true")
	_ = (*store.Pool).QueryRow(s.pool, ctx, "select id from saved_methods")
	_ = (*store.Pool).QueryRow(s.pool, ctx, "update saved_methods set direct_row = true")
}

func savedInterfaceExec(ctx context.Context, receiver interface {
	Exec(context.Context, string, ...any) error
}, sql string) error {
	exec := receiver.Exec
	return exec(ctx, sql)
}

func savedInterfaceQuery(ctx context.Context, receiver savedQueryer, sql string) error {
	query := savedQueryer.Query
	return query(receiver, ctx, sql)
}

type savedTransactionQueryer interface {
	savedQueryer
	Commit(context.Context) error
}
