package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

type requestTimer struct{}

func withRequestTime(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return requestTimer{}
	}
	return multitracer.New(requestTimer{}, tracer)
}

type timedSpan struct {
	context.Context
	timing     *accesslog.Timing
	started    time.Time
	statements int
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		return ctx
	}
	return &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements}
}

func timedSpanOf(ctx context.Context) *timedSpan {
	span, _ := ctx.Value(timedSpanKey{}).(*timedSpan)
	return span
}

func endStatements(ctx context.Context) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddDatabase(time.Since(span.started), span.statements)
	}
}

func (requestTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if recorder := statementRecorderOf(ctx); recorder != nil {
		recorder.record(data.SQL)
	}
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	if data.Batch != nil {
		statements = data.Batch.Len()
		if recorder := statementRecorderOf(ctx); recorder != nil {
			recorder.recordBatch(data.Batch)
		}
	}
	return startTimed(ctx, statements)
}

func (requestTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if recorder := statementRecorderOf(ctx); recorder != nil {
		recorder.record(copyStatement(data.TableName, data.ColumnNames))
	}
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startTimed(ctx, 0)
}

func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddPoolWait(time.Since(span.started))
	}
}
