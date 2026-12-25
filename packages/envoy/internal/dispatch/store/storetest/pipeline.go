package storetest

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type callersStatement struct {
	pgx.QueryTracer
}

type tracedStatementKey struct{}

type tracedStatement struct {
	sql   string
	ended bool
}

func tracesCallersStatement(tracer pgx.QueryTracer) pgx.QueryTracer {
	if _, batches := tracer.(pgx.BatchTracer); batches || tracer == nil {
		return tracer
	}
	return callersStatement{QueryTracer: tracer}
}

func (c callersStatement) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	queued, viewed := store.CallersStatements(data.Batch)
	if !viewed || len(queued) != 1 {
		return ctx
	}
	ctx = c.QueryTracer.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued[0].SQL, Args: queued[0].Arguments})
	return context.WithValue(ctx, tracedStatementKey{}, &tracedStatement{sql: queued[0].SQL})
}

func (c callersStatement) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	statement, _ := ctx.Value(tracedStatementKey{}).(*tracedStatement)
	if statement == nil || statement.ended || data.SQL != statement.sql {
		return
	}
	statement.ended = true
	c.QueryTracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
}

func (c callersStatement) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	statement, _ := ctx.Value(tracedStatementKey{}).(*tracedStatement)
	if statement == nil || statement.ended {
		return
	}
	statement.ended = true
	c.QueryTracer.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{Err: data.Err})
}
