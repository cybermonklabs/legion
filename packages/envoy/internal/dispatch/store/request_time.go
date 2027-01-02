package store

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/connwait"
	"github.com/sjawhar/envoy/internal/metrics"
)

type requestTimer struct {
	waits  *metrics.HistogramSeries
	bounds *connwait.Bounds
	places *requestPlaces
}

func withRequestTime(tracer pgx.QueryTracer, timer requestTimer) pgx.QueryTracer {
	if tracer == nil {
		return timer
	}
	return multitracer.New(timer, tracer)
}

type unboundedPoolKey struct{}

type unboundedPool struct{}

func withoutWaitBounds(tracer pgx.QueryTracer) pgx.QueryTracer {
	if tracer == nil {
		return nil
	}
	return multitracer.New(unboundedPool{}, tracer)
}

func (unboundedPool) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (unboundedPool) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (unboundedPool) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return context.WithValue(ctx, unboundedPoolKey{}, true)
}

func (unboundedPool) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {}

type timedSpan struct {
	context.Context
	timing     *accesslog.Timing
	started    time.Time
	statements int
	ended      atomic.Bool
	commits    bool
	committed  bool
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	return startSpan(ctx, statements, func(*timedSpan) {})
}

func startSpan(ctx context.Context, statements int, note func(*timedSpan)) context.Context {
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		return ctx
	}
	span := &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements}
	note(span)
	return span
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

func (requestTimer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == ClearArguments {
		return startTimed(ctx, 0)
	}
	return startSpan(ctx, 1, func(span *timedSpan) { span.noteStatement(conn, data.SQL) })
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	endCommit(ctx, data.CommandTag, data.Err)
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch == nil {
		return startTimed(ctx, 0)
	}
	queued, _ := CallersStatements(data.Batch)
	return startSpan(ctx, len(queued), func(span *timedSpan) { span.noteBatch(conn, queued) })
}

func (requestTimer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	endCommit(ctx, pgconn.CommandTag{}, data.Err)
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return startSpan(ctx, 1, func(span *timedSpan) { span.noteCopy(conn) })
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	endCommit(ctx, data.CommandTag, data.Err)
	endStatements(ctx)
}

func (t requestTimer) boundsOf(ctx context.Context) *connwait.Bounds {
	if t.bounds == nil || ctx.Value(unboundedPoolKey{}) != nil {
		return nil
	}
	return t.bounds
}

func (t requestTimer) TraceAcquireStart(ctx context.Context, pool *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	bounds, shared, timing := t.boundsOf(ctx), connwait.SharedOf(ctx), accesslog.TimingOf(ctx)
	if shared != nil && bounds != nil {
		shared.Begin(*bounds)
	}
	if timing == nil && t.waits == nil {
		return ctx
	}
	span := &timedSpan{Context: ctx, timing: timing, started: time.Now(), committed: timing.Committed()}
	if timing != nil && shared == nil && bounds != nil {
		span.Context = connwait.Begin(ctx, timing, *bounds, t.places.of(pool), t.places.ahead(ctx, pool))
	}
	return span
}

func (t requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	connected := data.Conn != nil
	if shared := connwait.SharedOf(ctx); shared != nil {
		switch {
		case t.boundsOf(ctx) != nil:
			shared.End(connected)
		case connected:
			shared.Connected()
		}
	}
	span := timedSpanOf(ctx)
	if span == nil {
		return
	}
	waited := time.Since(span.started)
	if t.waits != nil {
		t.waits.Observe(waited.Seconds())
	}
	span.timing.AddPoolWait(waited)
	if span.committed {
		span.timing.AddWaitAfterCommit(waited)
	}
	if wait, bounded := span.Context.(*connwait.Wait); bounded {
		if places := wait.End(connected); places != nil {
			data.Conn.PgConn().CustomData()[requestPlaceKey] = places
		}
	} else if connected && connwait.SharedOf(ctx) == nil {
		span.timing.NoteStart()
	} else if connected {
		span.timing.NoteConnection()
	}
}

func (requestTimer) TraceRelease(_ *pgxpool.Pool, data pgxpool.TraceReleaseData) {
	held := data.Conn.PgConn().CustomData()
	if places, ok := held[requestPlaceKey].(*connwait.Places); ok {
		delete(held, requestPlaceKey)
		places.GiveBack()
	}
}
