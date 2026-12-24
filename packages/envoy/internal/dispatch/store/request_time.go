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

// WithTracer returns ctx with tracer, which hears each query sent with ctx beside the store's own
// tracers, and each pipeline and COPY too where it implements pgx.BatchTracer and pgx.CopyFromTracer.
func WithTracer(ctx context.Context, tracer pgx.QueryTracer) context.Context {
	return context.WithValue(ctx, contextTracerKey{}, tracer)
}

type contextTracerKey struct{}

func contextTracer(ctx context.Context) pgx.QueryTracer {
	tracer, _ := ctx.Value(contextTracerKey{}).(pgx.QueryTracer)
	return tracer
}

func (requestTimer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if tracer := contextTracer(ctx); tracer != nil {
		ctx = tracer.TraceQueryStart(ctx, conn, data)
	}
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	endStatements(ctx)
	if tracer := contextTracer(ctx); tracer != nil {
		tracer.TraceQueryEnd(ctx, conn, data)
	}
}

func (requestTimer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if tracer, ok := contextTracer(ctx).(pgx.BatchTracer); ok {
		ctx = tracer.TraceBatchStart(ctx, conn, data)
	}
	statements := 0
	if data.Batch != nil {
		statements = data.Batch.Len()
	}
	return startTimed(ctx, statements)
}

func (requestTimer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if tracer, ok := contextTracer(ctx).(pgx.BatchTracer); ok {
		tracer.TraceBatchQuery(ctx, conn, data)
	}
}

func (requestTimer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	endStatements(ctx)
	if tracer, ok := contextTracer(ctx).(pgx.BatchTracer); ok {
		tracer.TraceBatchEnd(ctx, conn, data)
	}
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if tracer, ok := contextTracer(ctx).(pgx.CopyFromTracer); ok {
		ctx = tracer.TraceCopyFromStart(ctx, conn, data)
	}
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	endStatements(ctx)
	if tracer, ok := contextTracer(ctx).(pgx.CopyFromTracer); ok {
		tracer.TraceCopyFromEnd(ctx, conn, data)
	}
}

func (requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startTimed(ctx, 0)
}

func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddPoolWait(time.Since(span.started))
	}
}
