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
// pool's name: the shared pool's (SharedPoolName) and each separate pool's, as openSeparateLocked
// names it.
const PoolAcquireMetric = "envoy_dispatch_db_pool_acquire_seconds"

// SharedPoolName is the shared pool's name in PoolAcquireMetric.
const SharedPoolName = "shared"

// acquireTimes is where every pool of one Store observes its waits: Open makes one, and each pool
// opened from the shared pool's configuration (openSeparateLocked) shares it through the tracer it
// copies. It observes nothing until ObserveAcquires gives it the histogram.
type acquireTimes struct {
	histogram atomic.Pointer[metrics.Histogram]
}

// poolTracer is a pool's tracer: inner, the tracer the pool's configuration carried, and the
// pool's acquire timer after it. It answers every tracer interface inner does, through pgx's
// multitracer. The timer is the pool's own, so a configuration copied from this pool's and given
// another name replaces it rather than adding a second (namedPool), and Pool.Config hands out
// inner alone, so a pool opened from that copy outside this package observes nothing rather than
// observing under this pool's name.
type poolTracer struct {
	*multitracer.Tracer
	inner pgx.QueryTracer
	timer acquireTimer
}

// namedPool returns tracer with an acquire timer that observes under pool into times in place of
// any timer it carried already.
func namedPool(tracer pgx.QueryTracer, pool string, times *acquireTimes) pgx.QueryTracer {
	inner := unnamedPool(tracer)
	timer := acquireTimer{times: times, pool: pool, series: new(atomic.Pointer[metrics.HistogramSeries])}
	if inner == nil {
		return &poolTracer{Tracer: multitracer.New(timer), timer: timer}
	}
	return &poolTracer{Tracer: multitracer.New(inner, timer), inner: inner, timer: timer}
}

// unnamedPool is tracer without the acquire timer namedPool gave it.
func unnamedPool(tracer pgx.QueryTracer) pgx.QueryTracer {
	if named, ok := tracer.(*poolTracer); ok {
		return named.inner
	}
	return tracer
}

// acquireTimer observes each acquire of its pool, a failed one included, from the start of the
// pool's Acquire to the connection it hands over or its error: on any context, a request's or a
// background worker's. It is the last of its pool's tracers, so the context it answers at the start
// is the one its end is given. A request's acquire already runs under the span requestTimer opened
// for it at the same moment, which it times from; any other acquire takes one allocation, a span
// of its own. With no histogram given it reads no clock and allocates nothing, and its series is
// named once, at its first observation (metrics.HistogramSeries).
type acquireTimer struct {
	times  *acquireTimes
	pool   string
	series *atomic.Pointer[metrics.HistogramSeries]
}

// acquireSpan is the context an acquire outside a request runs under: when it started.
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
