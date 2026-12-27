package store

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/internal/txrecord"
)

// StatementPrepare and StatementPrepareControl distinguish physical preparation from executed
// application statements in RanStatement.Phase. Neither phase marks a transaction written.
const (
	StatementPrepare        = "prepare"
	StatementPrepareControl = "prepare-control"
)

type advisoryExecutionKey struct{}
type advisoryBatchHook struct{}

type advisoryExecution struct {
	plan  *advisorystore.BatchPlan
	state *transactionState
}

func (e *advisoryExecution) record(statement RanStatement) {
	if e.state != nil {
		e.state.record(statement)
	} else {
		recordClassedText(statement)
	}
}

func (advisoryBatchHook) RewriteQuery(ctx context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	e, ok := ctx.Value(advisoryExecutionKey{}).(*advisoryExecution)
	if !ok {
		return sql, args, fmt.Errorf("store: registry batch execution identity is missing")
	}
	e.plan.ArmClock(conn)
	for wait := range e.plan.Waits() {
		if err := e.prepare(ctx, conn, wait); err != nil {
			return sql, args, err
		}
	}
	return sql, args, nil
}

func (e *advisoryExecution) physical(ctx context.Context, conn *pgx.Conn, sql string) error {
	statement := RanStatement{SQL: sql, Class: ClassOf(sql), Phase: StatementPrepareControl}
	e.record(statement)
	if observingCensus() {
		recordUnobserved(classCensus, statement, txrecord.UnobservedRegistryPipeline)
	}
	_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
	return err
}

func (e *advisoryExecution) prepare(ctx context.Context, conn *pgx.Conn, wait int) error {
	status := conn.PgConn().TxStatus()
	if status != 'I' && status != 'T' {
		return nil
	}
	cold := e.plan.ColdStatements(ctx, conn, wait)
	if len(cold) == 0 {
		return nil
	}
	open, end := advisorystore.LiftedPrepareScope(status)
	failed := func(err error) error {
		if status == 'I' {
			_ = e.physical(ctx, conn, end)
		}
		return fmt.Errorf("prepare a lock wait's statements under its lift: %w", err)
	}
	if err := e.physical(ctx, conn, open); err != nil {
		return failed(err)
	}
	for _, text := range cold {
		statement := RanStatement{SQL: text, Class: ClassOf(text), Phase: StatementPrepare}
		e.record(statement)
		if observingCensus() {
			recordUnobserved(classCensus, statement, txrecord.UnobservedRegistryPipeline)
		}
		if _, err := conn.Prepare(ctx, text, text); err != nil {
			return failed(err)
		}
		e.plan.Prepared(conn, text)
	}
	if err := e.physical(ctx, conn, end); err != nil {
		return failed(err)
	}
	return nil
}

func installAdvisoryHook(ctx context.Context, batch *pgx.Batch, plan *advisorystore.BatchPlan, state *transactionState) (context.Context, *pgx.Batch) {
	if plan == nil {
		return ctx, batch
	}
	first := *batch.QueuedQueries[plan.At()]
	first.Arguments = []any{advisoryBatchHook{}}
	batch.QueuedQueries[plan.At()] = &first
	execution := &advisoryExecution{plan: plan, state: state}
	return context.WithValue(ctx, advisoryExecutionKey{}, execution), batch
}

func checkAdvisoryPlan(plan *advisorystore.BatchPlan, snapshot bool, scoped func(string) error) error {
	return plan.CheckStatements(func(sql string, args []any) error {
		if _, err := checkedClass(sql, args, snapshot); err != nil {
			return err
		}
		if scoped != nil {
			return scoped(sql)
		}
		return nil
	})
}

func registryItemUnobserved(plan *advisorystore.BatchPlan, statement RanStatement) {
	if plan != nil && observingCensus() {
		recordUnobserved(classCensus, statement, txrecord.UnobservedRegistryPipeline)
	}
}

var _ pgx.QueryRewriter = advisoryBatchHook{}
