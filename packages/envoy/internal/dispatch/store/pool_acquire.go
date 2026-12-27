package store

import (
	"context"
	"sync"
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

// BackendConnectionsMetric counts successful PostgreSQL connections until their cleanup finishes,
// including connections copied from Config or hijacked out of a pool.
const BackendConnectionsMetric = "dispatch_db_pool_backend_conns"

type backendConnections struct {
	mu   sync.Mutex
	live map[<-chan struct{}]struct{}
}

func (b *backendConnections) purgeLocked() {
	for done := range b.live {
		select {
		case <-done:
			delete(b.live, done)
		default:
		}
	}
}

type backendTracer struct {
	backends *backendConnections
}

func (*backendTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*backendTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*backendTracer) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return ctx
}

func (t *backendTracer) TraceConnectEnd(_ context.Context, data pgx.TraceConnectEndData) {
	if data.Err != nil || data.Conn == nil {
		return
	}
	t.backends.mu.Lock()
	defer t.backends.mu.Unlock()
	t.backends.purgeLocked()
	if t.backends.live == nil {
		t.backends.live = make(map[<-chan struct{}]struct{})
	}
	t.backends.live[data.Conn.PgConn().CleanupDone()] = struct{}{}
}

func backendConnectionsOf(tracer pgx.QueryTracer) *backendConnections {
	switch tracer := tracer.(type) {
	case *backendTracer:
		return tracer.backends
	case *poolTracer:
		return backendConnectionsOf(tracer.inner)
	case *multitracer.Tracer:
		for _, inner := range tracer.QueryTracers {
			if backends := backendConnectionsOf(inner); backends != nil {
				return backends
			}
		}
	}
	return nil
}

// BackendConnections reports each live PostgreSQL connection lifecycle once, regardless of pool
// ownership. A false measured means the pool was opened without the store's connect tracer.
func (p *Pool) BackendConnections() (count int64, measured bool) {
	p.backendOnce.Do(func() {
		p.backends = backendConnectionsOf(p.pool.Config().ConnConfig.Tracer)
	})
	backends := p.backends
	if backends == nil {
		return 0, false
	}
	backends.mu.Lock()
	defer backends.mu.Unlock()
	backends.purgeLocked()
	return int64(len(backends.live)), true
}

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
	if backendConnectionsOf(inner) == nil {
		connect := &backendTracer{backends: &backendConnections{}}
		if inner == nil {
			inner = connect
		} else {
			inner = multitracer.New(inner, connect)
		}
	}
	timer := acquireTimer{times: times, pool: pool, series: new(atomic.Pointer[metrics.HistogramSeries])}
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

// ObserveAcquires registers every store pool's acquisition waits, including pools opened later
// and a registry opened from NamedConfig. It does not time an unnamed Config copy.
func (p *Pool) ObserveAcquires(registry *metrics.Registry) {
	tracer, ok := p.pool.Config().ConnConfig.Tracer.(*poolTracer)
	if !ok {
		return
	}
	tracer.timer.times.histogram.Store(registry.NewHistogram(PoolAcquireMetric,
		"The time a caller waited for a connection of each of Dispatch's pools, from the start of its acquire to the connection or its error, by pool.",
		metrics.LimitBuckets))
}
