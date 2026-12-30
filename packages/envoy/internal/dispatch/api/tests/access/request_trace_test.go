//go:build testhooks

package access_test

import (
	"context"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
)

type requestTraceKey struct{}

type requestTraceStatementKey struct{}

type requestTraceStatement struct {
	sql string
}

type requestTrace struct {
	mu         sync.Mutex
	statements []requestTraceStatement
	prepared   map[requestTracePrepared]string
}

type requestTracePrepared struct {
	conn *pgx.Conn
	name string
}

type requestTracePrepareKey struct{}

func (requestTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, requestTracePrepareKey{}, data)
}

func (requestTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	trace, traced := ctx.Value(requestTraceKey{}).(*requestTrace)
	if !traced || data.Err != nil {
		return
	}
	prepared := ctx.Value(requestTracePrepareKey{}).(pgx.TracePrepareStartData)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.prepared == nil {
		trace.prepared = map[requestTracePrepared]string{}
	}
	trace.prepared[requestTracePrepared{conn: conn, name: prepared.Name}] = prepared.SQL
}

func (trace *requestTrace) Read() []requestTraceStatement {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.statements)
}

type requestTracer struct{}

func (requestTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, traced := ctx.Value(requestTraceKey{}).(*requestTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, requestTraceStatementKey{}, requestTraceStatement{sql: data.SQL})
}

func (requestTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(requestTraceStatementKey{}).(requestTraceStatement)
	recordRequestTraceStatement(ctx, conn, statement)
}

func (requestTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (requestTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	recordRequestTraceStatement(ctx, conn, requestTraceStatement{sql: data.SQL})
}

func (requestTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (requestTracer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if _, traced := ctx.Value(requestTraceKey{}).(*requestTrace); !traced {
		return ctx
	}
	statement := requestTraceStatement{sql: "insert into " + data.TableName.Sanitize() + " (copy from)"}
	return context.WithValue(ctx, requestTraceStatementKey{}, statement)
}

func (requestTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	statement, _ := ctx.Value(requestTraceStatementKey{}).(requestTraceStatement)
	recordRequestTraceStatement(ctx, conn, statement)
}

func recordRequestTraceStatement(ctx context.Context, conn *pgx.Conn, statement requestTraceStatement) {
	trace, traced := ctx.Value(requestTraceKey{}).(*requestTrace)
	if !traced {
		return
	}
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if sql, prepared := trace.prepared[requestTracePrepared{conn: conn, name: statement.sql}]; prepared {
		statement.sql = sql
	}
	trace.statements = append(trace.statements, statement)
}
