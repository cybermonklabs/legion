package store

import (
	"context"
	"fmt"
	"os"
	"strings"
	"sync/atomic"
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
	ended      atomic.Bool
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
	if span := timedSpanOf(ctx); span != nil && span.ended.CompareAndSwap(false, true) {
		span.timing.AddDatabase(time.Since(span.started), span.statements)
	}
}

func tracedSQL(ctx context.Context, sql string) {
	if os.Getenv("TRACE_SQL") != "" && accesslog.TimingOf(ctx) != nil {
		fmt.Fprintln(os.Stderr, "SQLTRACE "+strings.Join(strings.Fields(sql), " "))
	}
}

func (requestTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tracedSQL(ctx, data.SQL)
	return startTimed(ctx, 1)
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	if data.Batch != nil {
		queued, _ := CallersStatements(data.Batch)
		statements = len(queued)
		for _, q := range queued {
			tracedSQL(ctx, q.SQL)
		}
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

func (requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return startTimed(ctx, 0)
}

func (requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		span.timing.AddPoolWait(time.Since(span.started))
	}
}
