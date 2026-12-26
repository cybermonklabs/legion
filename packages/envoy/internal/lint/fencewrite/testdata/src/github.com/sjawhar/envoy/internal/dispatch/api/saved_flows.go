package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"
)

type savedBeginFunction func(context.Context) (pgx.Tx, error)

type savedExecFunction func(context.Context, string, ...any) error

type savedRunner struct {
	run func(context.Context, func(context.Context) (pgx.Tx, error), func(context.Context, string, ...any) error)
}

func newSavedRunner(run func(context.Context, func(context.Context) (pgx.Tx, error), func(context.Context, string, ...any) error)) savedRunner {
	return savedRunner{run: run}
}

type savedStatementCarrier struct{ queryer savedQueryer }

func (c savedStatementCarrier) Query(ctx context.Context, ignored string, sql string) error {
	return c.queryer.Query(ctx, sql)
}

func (s *server) postSavedFlows(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	copiedParameterBegin(ctx, s.pool.Begin)
	copiedParameterBegin(context.Background(), s.pool.Begin)
	copiedParameterExec(ctx, "select id from saved_flows", s.pool.Exec)
	copiedParameterExec(ctx, "update saved_flows set copied_parameter = true", s.pool.Exec)
	localBegin := s.localSavedBegin()
	commit(localBegin(ctx))
	commit(localBegin(context.Background()))
	localExec := s.localSavedExec()
	_ = localExec(ctx, "select id from saved_flows")
	_ = localExec(ctx, "update saved_flows set returned_local = true")
	commit(s.docs.SavedBegin()(ctx))
	commit(s.docs.SavedBegin()(context.Background()))
	_ = s.docs.SavedExec()(s.pool, ctx, "select id from saved_flows")
	_ = s.docs.SavedExec()(s.pool, ctx, "update saved_flows set immediate = true")
	begin, unrelatedBegin := s.savedBeginPair()
	commit(begin(ctx))
	commit(begin(context.Background()))
	commit(unrelatedBegin(context.Background()))
	unrelatedExec, exec := s.savedExecPair()
	_ = unrelatedExec(ctx, "update saved_flows set unrelated_result = true")
	_ = exec(ctx, "select id from saved_flows")
	_ = exec(ctx, "update saved_flows set tuple_result = true")
	forwardedBegin, forwardedOther := s.forwardSavedBeginPair()
	commit(forwardedBegin(ctx))
	commit(forwardedBegin(context.Background()))
	commit(forwardedOther(context.Background()))
	convertedBegin := savedBeginFunction(s.pool.Begin)
	commit(convertedBegin(ctx))
	commit(convertedBegin(context.Background()))
	convertedExec := savedExecFunction(s.pool.Exec)
	_ = convertedExec(ctx, "select id from saved_flows")
	_ = convertedExec(ctx, "update saved_flows set converted = true")
	boxedBegin := any(s.pool.Begin)
	assertedBegin := boxedBegin.(func(context.Context) (pgx.Tx, error))
	commit(assertedBegin(ctx))
	commit(assertedBegin(context.Background()))
	boxedExec := any(s.pool.Exec)
	assertedExec := boxedExec.(func(context.Context, string, ...any) error)
	_ = assertedExec(ctx, "select id from saved_flows")
	_ = assertedExec(ctx, "update saved_flows set asserted = true")
	commit(copiedReturnBegin(s.pool.Begin)(ctx))
	commit(copiedReturnBegin(s.pool.Begin)(context.Background()))
	_ = copiedReturnExec(s.pool.Exec)(ctx, "select id from saved_flows")
	_ = copiedReturnExec(s.pool.Exec)(ctx, "update saved_flows set copied_return = true")
	s.savedCarrierMid(ctx, "select id from saved_flows")
	s.savedCarrierMid(ctx, "update saved_flows set carried = true")
	runner := newSavedRunner(s.runSavedMethods)
	runner.run(ctx, s.pool.Begin, s.pool.Exec)
	runner.run(context.Background(), s.pool.Begin, s.pool.Exec)
}

func copiedParameterBegin(ctx context.Context, parameter func(context.Context) (pgx.Tx, error)) {
	begin := parameter
	commit(begin(ctx))
}

func copiedParameterExec(ctx context.Context, sql string, parameter func(context.Context, string, ...any) error) {
	exec := parameter
	_ = exec(ctx, sql)
}

func (s *server) localSavedBegin() func(context.Context) (pgx.Tx, error) {
	begin := s.pool.Begin
	return begin
}

func (s *server) localSavedExec() func(context.Context, string, ...any) error {
	exec := s.pool.Exec
	return exec
}

func (s *server) savedBeginPair() (func(context.Context) (pgx.Tx, error), func(context.Context) (pgx.Tx, error)) {
	return s.pool.Begin, unrelatedSavedBegin
}

func (s *server) savedExecPair() (func(context.Context, string, ...any) error, func(context.Context, string, ...any) error) {
	return unrelatedSavedExec, s.pool.Exec
}

func (s *server) forwardSavedBeginPair() (func(context.Context) (pgx.Tx, error), func(context.Context) (pgx.Tx, error)) {
	return s.savedBeginPair()
}

func copiedReturnBegin(parameter func(context.Context) (pgx.Tx, error)) func(context.Context) (pgx.Tx, error) {
	local := parameter
	return local
}

func copiedReturnExec(parameter func(context.Context, string, ...any) error) func(context.Context, string, ...any) error {
	local := parameter
	return local
}

func unrelatedSavedBegin(context.Context) (pgx.Tx, error) { return nil, nil }

func unrelatedSavedExec(context.Context, string, ...any) error { return nil }

func (s *server) savedCarrierMid(ctx context.Context, sql string) {
	carrier := savedStatementCarrier{queryer: s.pool}
	_ = carrier.Query(ctx, "select id from ignored", sql)
}

func (s *server) runSavedMethods(ctx context.Context, begin func(context.Context) (pgx.Tx, error), exec func(context.Context, string, ...any) error) {
	commit(begin(ctx))
	_ = exec(ctx, "select id from saved_flows")
	_ = exec(ctx, "update saved_flows set stale_callers = true")
}

var _ = declareRow(func(s *server) routeRow {
	return routeRow{Method: http.MethodPost, Pattern: "/saved-flows", Handler: s.postSavedFlows, Scope: scopeProject, Versions: onlyV2}
})
