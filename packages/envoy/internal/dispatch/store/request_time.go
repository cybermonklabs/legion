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
	// prepare marks a span TracePrepareStart opened, which its TracePrepareEnd alone ends.
	prepare bool
	ended   bool
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	if span := newTimedSpan(ctx, statements); span != nil {
		return span
	}
	return ctx
}

// newTimedSpan is a span of statements started now under ctx, nil where ctx carries no request's
// Timing.
func newTimedSpan(ctx context.Context, statements int) *timedSpan {
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		return nil
	}
	return &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements}
}

func timedSpanOf(ctx context.Context) *timedSpan {
	span, _ := ctx.Value(timedSpanKey{}).(*timedSpan)
	return span
}

func endStatements(ctx context.Context) {
	if span := timedSpanOf(ctx); span != nil {
		span.end(span.statements)
	}
}

func (s *timedSpan) end(statements int) {
	if s.ended {
		return
	}
	s.ended = true
	s.timing.AddDatabase(time.Since(s.started), statements)
}

func (requestTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	if data.Batch != nil {
		statements = data.Batch.Len()
	}
	return startTimed(ctx, statements)
}

func (requestTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	endStatements(ctx)
}

// TracePrepareStart implements pgx.PrepareTracer. A prepare inside a statement's span is that
// statement's description, which its own span already times.
func (requestTimer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareStartData) context.Context {
	if timedSpanOf(ctx) != nil {
		return ctx
	}
	if span := newTimedSpan(ctx, 0); span != nil {
		span.prepare = true
		return span
	}
	return ctx
}

func (requestTimer) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareEndData) {
	span := timedSpanOf(ctx)
	if span == nil || !span.prepare {
		return
	}
	calls := 0
	if data.Err != nil {
		calls = 1
	}
	span.end(calls)
}

func (requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startTimed(ctx, 0)
}

func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddPoolWait(time.Since(span.started))
	}
}
