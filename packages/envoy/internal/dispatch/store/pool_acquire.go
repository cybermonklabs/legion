package store

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/metrics"
)

// PoolAcquireMetric is the histogram of every wait for a connection of a Dispatch pool, by the
// pool's name: the shared pool's (SharedPoolName) and each separate pool's, as openPoolLocked
// names it.
const PoolAcquireMetric = "envoy_dispatch_db_pool_acquire_seconds"

// SharedPoolName is the shared pool's name in PoolAcquireMetric.
const SharedPoolName = "shared"

type acquireTimes struct {
	histogram atomic.Pointer[metrics.Histogram]
}

type poolTracer struct {
	*multitracer.Tracer
	inner pgx.QueryTracer
	timer acquireTimer
}

func namedPool(tracer pgx.QueryTracer, pool string, times *acquireTimes) pgx.QueryTracer {
	inner := unnamedPool(tracer)
	timer := acquireTimer{times: times, pool: pool, series: new(atomic.Pointer[metrics.HistogramSeries])}
	if inner == nil {
		return &poolTracer{Tracer: multitracer.New(timer), timer: timer}
	}
	return &poolTracer{Tracer: multitracer.New(inner, timer), inner: inner, timer: timer}
}

func unnamedPool(tracer pgx.QueryTracer) pgx.QueryTracer {
	if named, ok := tracer.(*poolTracer); ok {
		return named.inner
	}
	return tracer
}

type acquireTimer struct {
	times  *acquireTimes
	pool   string
	series *atomic.Pointer[metrics.HistogramSeries]
}

type acquireSpan struct {
	context.Context
	started time.Time
}

// TraceQueryStart implements pgx.QueryTracer, which every tracer pgx is handed is.
func (acquireTimer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

// TraceQueryEnd implements pgx.QueryTracer.
func (acquireTimer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TraceAcquireStart implements pgxpool.AcquireTracer.
func (t acquireTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if t.times.histogram.Load() == nil {
		return ctx
	}
	if span, ok := ctx.(*timedSpan); ok && span.statements == 0 {
		return ctx
	}
	return &acquireSpan{Context: ctx, started: time.Now()}
}

// TraceAcquireEnd implements pgxpool.AcquireTracer.
func (t acquireTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	histogram := t.times.histogram.Load()
	if histogram == nil {
		return
	}
	var started time.Time
	switch span := ctx.(type) {
	case *acquireSpan:
		started = span.started
	case *timedSpan:
		if span.statements != 0 {
			return
		}
		started = span.started
	default:
		return
	}
	series := t.series.Load()
	if series == nil {
		t.series.CompareAndSwap(nil, histogram.Series([2]string{"pool", t.pool}))
		series = t.series.Load()
	}
	series.Observe(time.Since(started).Seconds())
}

// ObserveAcquires registers PoolAcquireMetric on registry, with metrics.LimitBuckets, and has
// every pool of this store observe each wait for a connection into it from now on: the shared
// pool and each separate pool, whether opened already or later. A pool opened from Config, as
// processes.Register opens the registry's, observes nothing. cmd/dispatch calls it once, before
// the process serves.
func (p *Pool) ObserveAcquires(registry *metrics.Registry) {
	tracer, ok := p.pool.Config().ConnConfig.Tracer.(*poolTracer)
	if !ok {
		return
	}
	tracer.timer.times.histogram.Store(registry.NewHistogram(PoolAcquireMetric,
		"The time a caller waited for a connection of each of Dispatch's pools, from the start of its acquire to the connection or its error, by pool.",
		metrics.LimitBuckets))
}
