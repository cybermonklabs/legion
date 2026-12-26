package api

import (
	"context"
	"net/http"
	"reflect"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var savedPackageBegins = []func(*store.Pool, context.Context) (pgx.Tx, error){
	(*store.Pool).Begin,
}

var savedPackageExecs = map[string]func(*store.Pool, context.Context, string, ...any) error{
	"exec": (*store.Pool).Exec,
}

var savedPackageTxExecs = map[string]func(pgx.Tx, context.Context, string, ...any) error{
	"tx": pgx.Tx.Exec,
}

var savedPackageUnrelated = []func(*store.Pool, context.Context) (pgx.Tx, error){
	unrelatedPackageBegin,
}

var savedUnreachedPackageExecs = []func(*store.Pool, context.Context, string, ...any) error{
	(*store.Pool).Exec,
}

func unrelatedPackageBegin(*store.Pool, context.Context) (pgx.Tx, error) { return nil, nil }

type savedCallbackStruct struct {
	begin    func(context.Context) (pgx.Tx, error)
	exec     func(context.Context, string, ...any) error
	copyFrom func(context.Context, string) error
}

type savedBeginMethod func(context.Context) (pgx.Tx, error)

func (b savedBeginMethod) call(ctx context.Context) (pgx.Tx, error) {
	return b(ctx)
}

type savedRequestBeginMethod func(context.Context) (pgx.Tx, error)

func (b savedRequestBeginMethod) call(ctx context.Context) (pgx.Tx, error) {
	return b(ctx)
}

type savedUnrelatedBeginMethod func(context.Context) (pgx.Tx, error)

func (b savedUnrelatedBeginMethod) call(ctx context.Context) (pgx.Tx, error) {
	return b(ctx)
}

type savedExecMethod func(context.Context, string, ...any) error

func (e savedExecMethod) call(ctx context.Context, sql string) error {
	return e(ctx, sql)
}

type savedTxExecMethod func(context.Context, string, ...any) error

func (e savedTxExecMethod) call(ctx context.Context, sql string) error {
	return e(ctx, sql)
}

func (s *server) postSavedEdgeCases(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var tx pgx.Tx
	var savepoint nestedSavepoint

	commit(savedPackageBegins[0](s.pool, ctx))
	commit(savedPackageBegins[0](s.pool, context.Background()))
	_ = savedPackageExecs["exec"](s.pool, ctx, "select id from saved_edge_cases")
	_ = savedPackageExecs["exec"](s.pool, ctx, "update saved_edge_cases set package_direct = true")
	packageExec := savedPackageExecs["exec"]
	_ = packageExec(s.pool, ctx, "select id from saved_edge_cases")
	_ = packageExec(s.pool, ctx, "update saved_edge_cases set package_saved = true")
	_ = savedPackageTxExecs["tx"](tx, ctx, "update saved_edge_cases set package_tx = true")
	commit(savedPackageUnrelated[0](s.pool, context.Background()))

	begin := s.pool.Begin
	beginPointer := &begin
	commit((*beginPointer)(ctx))
	commit((*beginPointer)(context.Background()))
	exec := s.pool.Exec
	execPointer := &exec
	_ = (*execPointer)(ctx, "select id from saved_edge_cases")
	_ = (*execPointer)(ctx, "update saved_edge_cases set pointer_call = true")
	unrelated := unrelatedSavedBegin
	unrelatedPointer := &unrelated
	commit((*unrelatedPointer)(context.Background()))
	txExec := tx.Exec
	txPointer := &txExec
	_ = (*txPointer)(ctx, "update saved_edge_cases set pointer_tx = true")

	escapedBeginStruct := savedCallbackStruct{begin: s.pool.Begin}
	reflect.ValueOf(escapedBeginStruct)
	escapedExecStruct := savedCallbackStruct{exec: s.pool.Exec}
	reflect.ValueOf(&escapedExecStruct)
	reflect.ValueOf(savedCallbackStruct{copyFrom: s.pool.CopyFrom})
	safeStruct := savedCallbackStruct{begin: savepoint.Begin, exec: tx.Exec}
	reflect.ValueOf(safeStruct)
	unrelatedStruct := savedCallbackStruct{begin: unrelatedSavedBegin, exec: unrelatedSavedExec}
	reflect.ValueOf(unrelatedStruct)

	beginMethod := savedBeginMethod(s.pool.Begin)
	commit(beginMethod.call(ctx))
	commit(beginMethod.call(context.Background()))
	requestMethod := savedRequestBeginMethod(s.pool.Begin)
	commit(requestMethod.call(ctx))
	commit(savedUnrelatedBeginMethod(unrelatedSavedBegin).call(context.Background()))
	execMethod := savedExecMethod(s.pool.Exec)
	_ = execMethod.call(ctx, "select id from saved_edge_cases")
	_ = execMethod.call(ctx, "update saved_edge_cases set receiver_method = true")
	_ = savedExecMethod(s.pool.Exec).call(ctx, "select id from saved_edge_cases")
	_ = savedExecMethod(s.pool.Exec).call(ctx, "update saved_edge_cases set receiver_conversion = true")
	_ = savedTxExecMethod(tx.Exec).call(ctx, "update saved_edge_cases set receiver_tx = true")
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/saved-edge-cases", Handler: s.postSavedEdgeCases, Scope: scopeProject, Versions: onlyV2}
})
