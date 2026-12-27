package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type selectionExec func(context.Context, string, ...any) error
type selectionCallback struct{ exec selectionExec }
type selectionRunner struct{}

func (selectionRunner) run(ctx context.Context, exec selectionExec) {
	_ = exec(ctx, "update selection_expression set written = true")
}

type selectionAdapter selectionExec

func (f selectionAdapter) run(ctx context.Context, ignored string) error {
	return f(ctx, "update selection_wrapper set written = true")
}

type selectionRun interface {
	Run(context.Context, string) error
}

type selectionInterfaceExec selectionExec

func (f selectionInterfaceExec) Run(ctx context.Context, ignored string) error {
	return f(ctx, "update selection_interface set written = true")
}

func useSelectionRunner(ctx context.Context, runner selectionRun) {
	_ = runner.Run(ctx, "select 1")
}

type selectionContext = context.Context

type selectionBeginner interface {
	Begin(selectionContext) (pgx.Tx, error)
}

type selectionHolder struct {
	exec func(*store.Pool, context.Context, string, ...any) error
}

var selectionPackageHolder = selectionHolder{(*store.Pool).Exec}
var selectionUnusedPackage = selectionHolder{(*store.Pool).Exec}
var selectionPackageAlias = selectionPackageHolder

func selectionCallbacks(ctx context.Context, callbacks ...selectionExec) {
	_ = callbacks[1](ctx, "update selection_variadic set written = true")
}

func (s *server) selectionDirect(ctx context.Context, first, second string) {
	_ = s.pool.Exec(ctx, first)
	_ = s.pool.Exec(ctx, second)
}

func (s *server) selectionReturn() selectionExec {
	return s.pool.Exec
}

func selectionOrdinary(ctx context.Context, statement string, args ...any) error { return nil }

func (s *server) postMethodSelections(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	s.selectionDirect(ctx, "update selection_direct set written = true", "select 1")
	selectionCallbacks(ctx, selectionOrdinary, s.pool.Exec)
	run := selectionRunner.run
	run(selectionRunner{}, ctx, s.pool.Exec)
	wrapped := selectionAdapter(s.pool.Exec).run
	_ = wrapped(ctx, "select 1")
	var runner selectionRun = selectionInterfaceExec(s.pool.Exec)
	_ = runner.Run(ctx, "select 1")
	useSelectionRunner(ctx, selectionInterfaceExec(s.pool.Exec))
	var beginner selectionBeginner = s.pool
	commit(beginner.Begin(context.Background()))
	var savepoint nestedSavepoint
	open := framePool.Begin
	commit(open(savepoint, context.Background()))
	var tx pgx.Tx
	poolInstance := selectionCallback{exec: s.pool.Exec}
	_ = poolInstance
	txInstance := selectionCallback{exec: tx.Exec}
	_ = txInstance.exec(ctx, "update selection_tx set written = true")
	_ = selectionPackageHolder.exec(s.pool, ctx, "update selection_package set written = true")
	_ = selectionPackageAlias
	savedBegin := s.pool.Begin
	commit(savedBegin(ctx))
	_ = s.selectionReturn()
	_ = s.pool.Query
	_ = s.pool.QueryRow
	_ = s.pool.CopyFrom
	_ = s.pool.SendBatch
	_ = s.pool.BeginTx
	_ = (s.pool.Exec)(ctx, "select 1")
	_ = ((*store.Pool).Exec)(s.pool, ctx, "select 1")
	commit((s.pool.Begin)(ctx))
	commit(((*store.Pool).Begin)(s.pool, ctx))
	commit(framePool.Begin(savepoint, context.Background()))
	_ = tx.Exec
	_ = savepoint.Begin
	_ = selectionOrdinary
	ordinary := s.selectionDirect
	ordinary(ctx, "select 1", "select 1")
	derived, cancel := context.WithCancel(ctx)
	defer cancel()
	commit(s.pool.Begin(derived))
	_ = pgx.BeginFunc(ctx, s.pool, func(pgx.Tx) error { return nil })
	_ = ((*store.Pool).Exec)(s.pool, ctx, "update selection_direct_expression set written = true")
	commit(beginner.Begin(ctx))
	_, _, _, _, _ = selectionAssigned, SelectionInstalled, SelectionComputed, selectionFactory, selectionNamedFactory
}

func (s *server) selectionUnreached() {
	_ = s.pool.Exec
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/method-selections", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postMethodSelections, Scope: scopeProject, Versions: onlyV2}
})

var selectionAssigned, SelectionInstalled func(*store.Pool, context.Context, string, ...any) error

func installSelection() {
	exec := (*store.Pool).Exec
	selectionAssigned = exec
}

var selectionFactory = makeSelectionFactory()
var selectionUnreadFactory = makeUnreadSelectionFactory()
var selectionNamedFactory = makeNamedSelectionFactory

func makeSelectionFactory() selectionHolder {
	return selectionFactoryLeaf()
}

func selectionFactoryLeaf() selectionHolder {
	_ = (*store.Pool).Exec(nil, context.Background(), "update selection_startup set created = true")
	return selectionHolder{(*store.Pool).Exec}
}

func makeUnreadSelectionFactory() selectionHolder {
	return selectionHolder{(*store.Pool).Exec}
}

func makeNamedSelectionFactory() selectionHolder {
	return selectionHolder{(*store.Pool).Exec}
}

var SelectionComputed any

type regressionHolds interface {
	Exec(context.Context, string, ...any) error
}

type regressionTxHolds interface {
	regressionHolds
	Commit(context.Context) error
}

func regressionStatement() (context.Context, string) {
	return context.Background(), "update regression_tuple set written = true"
}

func regressionBeginArgs(pool *store.Pool) (*store.Pool, context.Context) {
	return pool, context.Background()
}

func regressionSavepointArgs() (nestedSavepoint, context.Context) {
	return nil, context.Background()
}

func (s *server) regressionDetached(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func (s *server) regressionRequest(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func regressionRead(ctx context.Context, callback func(context.Context, string, string)) {
	callback(ctx, "select 1", "select 1")
}

func regressionForward(ctx context.Context, callback func(context.Context, string, string)) {
	regressionRead(ctx, callback)
}

func regressionWrite(ctx context.Context, callback func(context.Context, string, string)) {
	callback(ctx, "update regression_callback set written = true", "select 1")
}

func (s *server) postMethodRegressions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	_ = s.pool.Exec(regressionStatement())
	commit(((*store.Pool).Begin)(regressionBeginArgs(s.pool)))
	commit(framePool.Begin(regressionSavepointArgs()))
	write := s.regressionDetached
	write(derived{context.Background(), "nothing"})
	safe := s.regressionRequest
	safe(derived{ctx, "request"})
	wrapped := struct{ regressionHolds }{s.pool}
	_ = wrapped.Exec
	_ = wrapped.Exec(ctx, "select 1")
	_ = wrapped.Exec(ctx, "update regression_promoted set written = true")
	var tx regressionTxHolds
	wrappedTx := struct{ regressionTxHolds }{tx}
	_ = wrappedTx.Exec
	_ = wrappedTx.Exec(ctx, "update regression_tx set written = true")
	regressionRead(ctx, s.selectionDirect)
	regressionForward(ctx, s.selectionDirect)
	regressionWrite(ctx, s.selectionDirect)
	s.regressionNamedDetached(derived{context.Background(), "nothing"})
	s.regressionNamedRequest(derived{ctx, "request"})
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/method-regressions", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postMethodRegressions, Scope: scopeProject, Versions: onlyV2}
})

func (s *server) regressionNamedDetached(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func (s *server) regressionNamedRequest(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func regressionTupleCallback(callback func(context.Context, string)) {
	callback(regressionStatement())
}

func (s *server) regressionTupleSQL(ctx context.Context, statement string) {
	_ = s.pool.Exec(ctx, statement)
}

func regressionBeginFuncArgs(pool framePool) (context.Context, framePool, func(pgx.Tx) error) {
	return context.Background(), pool, func(pgx.Tx) error { return nil }
}

func regressionBeginTxFuncArgs(pool *store.Pool) (context.Context, *store.Pool, pgx.TxOptions, func(pgx.Tx) error) {
	return context.Background(), pool, pgx.TxOptions{}, func(pgx.Tx) error { return nil }
}

func regressionSavepointFuncArgs() (context.Context, nestedSavepoint, func(pgx.Tx) error) {
	return context.Background(), nil, func(pgx.Tx) error { return nil }
}

func regressionSavepointTxFuncArgs() (context.Context, nestedSavepoint, pgx.TxOptions, func(pgx.Tx) error) {
	return context.Background(), nil, pgx.TxOptions{}, func(pgx.Tx) error { return nil }
}

func (s *server) postTupleInvocations(w http.ResponseWriter, r *http.Request) {
	regressionTupleCallback(s.regressionTupleSQL)
	_ = pgx.BeginFunc(regressionBeginFuncArgs(s.pool))
	_ = pgx.BeginTxFunc(regressionBeginTxFuncArgs(s.pool))
	_ = pgx.BeginFunc(regressionSavepointFuncArgs())
	_ = pgx.BeginTxFunc(regressionSavepointTxFuncArgs())
	regressionTupleCallback(s.regressionTupleInterface)
	regressionInterfaceSQL(regressionInterfaceArgs(s.pool))
	regressionInterfaceSQL(regressionInterfaceTxArgs())
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/tuple-invocations", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postTupleInvocations, Scope: scopeProject, Versions: onlyV2}
})

func (s *server) regressionTupleInterface(ctx context.Context, statement string) {
	var pool regressionHolds = s.pool
	_ = pool.Exec(ctx, statement)
}

func regressionInterfaceSQL(ctx context.Context, pool regressionHolds, statement string) {
	_ = pool.Exec(ctx, statement)
}

func regressionInterfaceArgs(pool regressionHolds) (context.Context, regressionHolds, string) {
	return context.Background(), pool, "update regression_interface_tuple set written = true"
}

func regressionInterfaceTxArgs() (context.Context, regressionTxHolds, string) {
	return context.Background(), nil, "update regression_interface_tx_tuple set written = true"
}

type regressionWorker struct{ pgx.Tx }

func (regressionWorker) send(dst regressionHolds) {
	_ = dst.Exec(context.Background(), "update regression_unbound_receiver set written = true")
}

func (regressionWorker) sendSafe(dst regressionHolds) {
	_ = dst.Exec(context.Background(), "update regression_safe_receiver set written = true")
}

func regressionWorkerArgs(dst regressionHolds) (regressionWorker, regressionHolds) {
	return regressionWorker{}, dst
}

func regressionWorkerTxArgs() (regressionWorker, regressionTxHolds) {
	return regressionWorker{}, nil
}

func regressionUnbound(callback func(regressionWorker, regressionHolds), pool regressionHolds) {
	callback(regressionWorkerArgs(pool))
}

func regressionUnboundSafe(callback func(regressionWorker, regressionHolds)) {
	callback(regressionWorkerTxArgs())
}

type regressionCommitField struct {
	*store.Pool
	Commit bool
}

func regressionCommitFieldArgs(pool *store.Pool) (context.Context, regressionCommitField, string) {
	return context.Background(), regressionCommitField{Pool: pool}, "update regression_commit_field set written = true"
}

func (s *server) postReceiverAlignment(w http.ResponseWriter, r *http.Request) {
	regressionUnbound(regressionWorker.send, s.pool)
	regressionUnboundSafe(regressionWorker.sendSafe)
	var tx regressionTxHolds
	worker := regressionWorker{}
	worker.sendSafe(tx)
	bound := worker.sendSafe
	bound(tx)
	regressionWorker.sendSafe(worker, tx)
	regressionInterfaceSQL(regressionCommitFieldArgs(s.pool))
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/receiver-alignment", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postReceiverAlignment, Scope: scopeProject, Versions: onlyV2}
})

func regressionContextSlotStart(pool *store.Pool, ctx context.Context) {
	commit(pool.Begin(ctx))
}

func (s *server) postContextSlot(w http.ResponseWriter, r *http.Request) {
	regressionContextSlotStart(regressionBeginArgs(s.pool))
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/context-slot", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postContextSlot, Scope: scopeProject, Versions: onlyV2}
})

func (regressionWorker) sendGeneric(dst regressionHolds) {
	_ = dst.Exec(context.Background(), "update regression_generic_receiver set written = true")
}

func (regressionWorker) sendGenericSafe(dst regressionHolds) {
	_ = dst.Exec(context.Background(), "update regression_generic_safe set written = true")
}

func regressionGenericStored[F ~func(regressionWorker, regressionHolds)](pool regressionHolds) {
	var send F = regressionWorker.sendGeneric
	send(regressionWorkerArgs(pool))
	var safe F = regressionWorker.sendGenericSafe
	safe(regressionWorkerTxArgs())
}

func (s *server) postGenericStored(w http.ResponseWriter, r *http.Request) {
	regressionGenericStored[func(regressionWorker, regressionHolds)](s.pool)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/generic-stored", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postGenericStored, Scope: scopeProject, Versions: onlyV2}
})

func (regressionWorker) sendIntersection(dst regressionHolds) {
	_ = dst.Exec(context.Background(), "update regression_intersection_receiver set written = true")
}

func regressionGenericIntersection[F interface {
	func(regressionWorker, regressionHolds) | func(regressionHolds)
	func(regressionWorker, regressionHolds)
}](pool regressionHolds) {
	var send F = regressionWorker.sendIntersection
	send(regressionWorkerArgs(pool))
}

func (s *server) postGenericIntersection(w http.ResponseWriter, r *http.Request) {
	regressionGenericIntersection[func(regressionWorker, regressionHolds)](s.pool)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/generic-intersection", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postGenericIntersection, Scope: scopeProject, Versions: onlyV2}
})

func (regressionWorker) runUnknownContext(callback func(context.Context)) {
	callback(context.Background())
}

func regressionUnknownCallback[F interface {
	func(func(context.Context)) | func()
	func(func(context.Context))
}](s *server) {
	var run F = regressionWorker{}.runUnknownContext
	run(s.regressionUnknownCallbackStart)
}

func (s *server) regressionUnknownCallbackStart(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func (regressionWorker) runKnownContext(ctx context.Context, callback func(context.Context)) {
	callback(ctx)
}

func (s *server) regressionKnownCallbackStart(ctx context.Context) {
	commit(s.pool.Begin(ctx))
}

func (s *server) postUnknownCallback(w http.ResponseWriter, r *http.Request) {
	regressionUnknownCallback[func(func(context.Context))](s)
	run := regressionWorker{}.runKnownContext
	run(r.Context(), s.regressionKnownCallbackStart)
	regressionReturnedCallback()
	regressionUnknownCarrierContext[func(regressionContextCarrier)](s)
	s.beginCarrierContextSafe(r.Context())
	regressionUnknownOrdinary[func(*store.Pool, context.Context)](s.pool)
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/unknown-callback", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postUnknownCallback, Scope: scopeProject, Versions: onlyV2}
})

var regressionReturnedCallback func()

func (regressionWorker) returnUnknown(callback func()) func() {
	return callback
}

func (s *server) regressionUnknownReturnedWrite() {
	_ = s.pool.Exec(context.Background(), "update regression_unknown_returned set written = true")
}

func initUnknownReturned[F interface {
	func(func()) func() | func()
	func(func()) func()
}](s *server) {
	var pass F = regressionWorker{}.returnUnknown
	regressionReturnedCallback = pass(s.regressionUnknownReturnedWrite)
}

type regressionContextCarrier interface {
	context.Context
}

func (s *server) beginCarrierContext(ctx regressionContextCarrier) {
	commit(s.pool.Begin(ctx))
}

func (s *server) beginCarrierContextSafe(ctx regressionContextCarrier) {
	commit(s.pool.Begin(ctx))
}

func regressionUnknownCarrierContext[F interface {
	func(regressionContextCarrier) | func()
	func(regressionContextCarrier)
}](s *server) {
	var run F = s.beginCarrierContext
	run(context.Background())
}

func regressionUnknownFuncContext(pool *store.Pool, ctx context.Context) {
	commit(pool.Begin(ctx))
}

func regressionUnknownOrdinary[F interface {
	func(*store.Pool, context.Context) | func()
	func(*store.Pool, context.Context)
}](pool *store.Pool) {
	var run F = regressionUnknownFuncContext
	run(pool, derived{context.Background(), "nothing"})
}

func regressionAllowedOrigin[F interface {
	func(regressionContextCarrier) | func()
	func(regressionContextCarrier)
}](s *server, ctx context.Context) {
	var mixed F = s.regressionMixedAllowed
	mixed(ctx)
	var only F = s.regressionOnlyAllowed
	only(ctx)
}

func (s *server) regressionMixedAllowed(ctx regressionContextCarrier) {
	ctx = context.Background()
	commit(s.pool.Begin(ctx))
}

func (s *server) regressionOnlyAllowed(ctx regressionContextCarrier) {
	commit(s.pool.Begin(ctx))
}

func (s *server) postMixedAllowed(w http.ResponseWriter, r *http.Request) {
	s.regressionMixedAllowed(r.Context())
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/mixed-allowed", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postMixedAllowed, Scope: scopeProject, Versions: onlyV2}
})

type regressionFieldKey struct{}

var regressionFields struct {
	only  context.Context
	mixed context.Context
}

func (s *server) postRecurringFields(w http.ResponseWriter, r *http.Request) {
	commit(s.pool.Begin(regressionFields.only))
	regressionWriteMixedField()
	commit(s.pool.Begin(regressionFields.mixed))
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/recurring-fields", Caller: callerRule{Kind: callerSignedIn}, Handler: s.postRecurringFields, Scope: scopeProject, Versions: onlyV2}
})
