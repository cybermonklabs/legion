package store

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/metrics"
)

// StatementDurationMetric is the histogram of every SQL statement Dispatch sends, by owning module
// and statement (<function>/<8-hex fingerprint of normalized SQL>).
const StatementDurationMetric = "envoy_dispatch_db_statement_seconds"

const (
	// maxCachedFingerprints bounds how many raw SQL texts have their normalized fingerprint kept
	// in memory per timer. A text past this count empties the cache and starts it again, so texts
	// that vary without bound (a read at a past time binds its cut into its text, asof.Bind) cannot
	// grow memory, and the texts sent since are kept again.
	maxCachedFingerprints = 4096

	// statementStackDepth is the number of program counters captured when resolving a statement's
	// owning call site.
	statementStackDepth = 32

	statementConnSlotKey = "dispatch.store.statementTimerSlot"

	dispatchPkgPrefix = "github.com/sjawhar/envoy/internal/dispatch/"
	envoyModPrefix    = "github.com/sjawhar/envoy/"
	storePkgPath      = "github.com/sjawhar/envoy/internal/dispatch/store"
	apiPkgPath        = "github.com/sjawhar/envoy/internal/dispatch/api"
	docsPkgPath       = "github.com/sjawhar/envoy/internal/dispatch/docs"
	pgtracePkgPath    = "github.com/sjawhar/envoy/internal/pgtrace"
	pgmigratePkgPath  = "github.com/sjawhar/envoy/internal/pgmigrate"
	pgxPkgPath        = "github.com/jackc/pgx/v5"
)

type statementSeriesKey struct {
	module      string
	function    string
	fingerprint string
}

// statementConnSlot holds the active statement, batch, and copy timing state for one *pgx.Conn in
// its CustomData map. A pgx.Conn executes at most one operation at a time, so keeping the slot on
// the connection avoids allocating a context wrapper on every statement and avoids racing with any
// other tracer in a multitracer chain.
type statementConnSlot struct {
	queryActive  bool
	querySeries  *metrics.HistogramSeries
	queryStarted time.Time

	batchActive bool
	batchSeries []*metrics.HistogramSeries
	batchMark   time.Time
	batchSeen   int

	copyActive  bool
	copySeries  *metrics.HistogramSeries
	copyStarted time.Time
}

// statementSpan is the fallback context wrapper used when a tracer method is invoked without a
// connected *pgx.Conn (for example in unit tests calling the tracer directly) or on a nested call.
type statementSpan struct {
	context.Context
	series  *metrics.HistogramSeries
	started time.Time
}

type statementSpanKey struct{}

func (s *statementSpan) Value(key any) any {
	if key == (statementSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

type batchSpan struct {
	context.Context
	series []*metrics.HistogramSeries
	mark   time.Time
	seen   int
}

type batchSpanKey struct{}

func (s *batchSpan) Value(key any) any {
	if key == (batchSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

type copySpan struct {
	context.Context
	series  *metrics.HistogramSeries
	started time.Time
}

type copySpanKey struct{}

func (s *copySpan) Value(key any) any {
	if key == (copySpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

// statementTimer observes every SQL query, batch statement, and COPY sent through a pool into
// StatementDurationMetric. Installed in PoolConfig, every pool of a Store and every pool opened
// from Pool.Config shares the same timer. Until ObserveStatements is called it reads no clock and
// allocates nothing.
type statementTimer struct {
	histogram atomic.Pointer[metrics.Histogram]

	fingerprintsMu sync.RWMutex
	fingerprints   map[string]string

	seriesMu sync.RWMutex
	series   map[statementSeriesKey]*metrics.HistogramSeries

	// freeSpans recycles statementSpan values for nil-connection unit tests so TraceQueryStart +
	// TraceQueryEnd allocates nothing after its first statement even without a *pgx.Conn or under
	// the race detector (unlike sync.Pool, a buffered channel does not drop items under -race).
	freeSpans chan *statementSpan
}

func newStatementTimer() *statementTimer {
	return &statementTimer{
		fingerprints: make(map[string]string, 128),
		series:       make(map[statementSeriesKey]*metrics.HistogramSeries, 128),
		freeSpans:    make(chan *statementSpan, 8),
	}
}

func withStatementTime(tracer pgx.QueryTracer) pgx.QueryTracer {
	timer := newStatementTimer()
	if tracer == nil {
		return timer
	}
	return multitracer.New(timer, tracer)
}

func findStatementTimer(tracer pgx.QueryTracer) *statementTimer {
	switch t := tracer.(type) {
	case nil:
		return nil
	case *statementTimer:
		return t
	case *poolTracer:
		return findStatementTimer(t.inner)
	case *multitracer.Tracer:
		for _, inner := range t.QueryTracers {
			if found := findStatementTimer(inner); found != nil {
				return found
			}
		}
	}
	return nil
}

// ObserveStatements registers StatementDurationMetric on registry with metrics.DefaultBuckets and
// enables statement timing on this pool and every pool that shares its tracer (every separate pool
// of the store and any pool opened from Pool.Config).
func (p *Pool) ObserveStatements(registry *metrics.Registry) {
	timer := findStatementTimer(p.pool.Config().ConnConfig.Tracer)
	if timer == nil {
		return
	}
	timer.observe(registry)
}

func (t *statementTimer) observe(registry *metrics.Registry) {
	if registry == nil {
		t.histogram.Store(nil)
		return
	}
	h := registry.NewHistogram(
		StatementDurationMetric,
		"The time each Dispatch database statement took from send to completion, by owning module and statement.",
		metrics.DefaultBuckets,
	)
	t.seriesMu.Lock()
	clear(t.series)
	t.histogram.Store(h)
	t.seriesMu.Unlock()
}

func connSlot(conn *pgx.Conn) *statementConnSlot {
	if conn == nil || conn.PgConn() == nil {
		return nil
	}
	custom := conn.PgConn().CustomData()
	if slot, ok := custom[statementConnSlotKey].(*statementConnSlot); ok {
		return slot
	}
	slot := &statementConnSlot{}
	custom[statementConnSlotKey] = slot
	return slot
}

// TraceQueryStart implements pgx.QueryTracer.
func (t *statementTimer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h := t.histogram.Load()
	if h == nil {
		return ctx
	}
	owner, owned := ownerOf(statementOwnerOf(ctx))
	if !owned {
		owner = t.callerOwner(3)
	}
	series := t.seriesFor(h, owner, data.SQL)
	now := time.Now()
	if slot := connSlot(conn); slot != nil && !slot.queryActive {
		slot.queryActive = true
		slot.querySeries = series
		slot.queryStarted = now
		return ctx
	}
	var span *statementSpan
	select {
	case span = <-t.freeSpans:
	default:
		span = new(statementSpan)
	}
	span.Context = ctx
	span.series = series
	span.started = now
	return span
}

// TraceQueryEnd implements pgx.QueryTracer.
func (t *statementTimer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if t.histogram.Load() == nil {
		return
	}
	if slot := connSlot(conn); slot != nil && slot.queryActive {
		series, started := slot.querySeries, slot.queryStarted
		slot.queryActive = false
		slot.querySeries = nil
		if series != nil {
			series.Observe(time.Since(started).Seconds())
		}
		return
	}
	if span, ok := ctx.(*statementSpan); ok {
		series, started := span.series, span.started
		if series != nil {
			series.Observe(time.Since(started).Seconds())
		}
		span.Context = nil
		span.series = nil
		span.started = time.Time{}
		select {
		case t.freeSpans <- span:
		default:
		}
		return
	}
	if span, ok := ctx.Value(statementSpanKey{}).(*statementSpan); ok && span != nil && span.series != nil {
		span.series.Observe(time.Since(span.started).Seconds())
	}
}

// TraceBatchStart implements pgx.BatchTracer.
func (t *statementTimer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	h := t.histogram.Load()
	if h == nil || data.Batch == nil || len(data.Batch.QueuedQueries) == 0 {
		return ctx
	}
	n := len(data.Batch.QueuedQueries)
	if slot := connSlot(conn); slot != nil && !slot.batchActive {
		if cap(slot.batchSeries) < n {
			slot.batchSeries = make([]*metrics.HistogramSeries, n)
		} else {
			slot.batchSeries = slot.batchSeries[:n]
		}
		t.batchSeries(h, data.Batch, queueOwnersOf(ctx, data.Batch), slot.batchSeries)
		slot.batchActive = true
		slot.batchMark = time.Now()
		slot.batchSeen = 0
		return ctx
	}
	series := make([]*metrics.HistogramSeries, n)
	t.batchSeries(h, data.Batch, queueOwnersOf(ctx, data.Batch), series)
	return &batchSpan{
		Context: ctx,
		series:  series,
		mark:    time.Now(),
	}
}

// batchSeries fills series with the series of each statement of batch: its queueing owner's
// (ownerOf, owners[i]), or the sender's, found by one walk of the stack, for a statement with none.
func (t *statementTimer) batchSeries(h *metrics.Histogram, batch *pgx.Batch, owners []queueOwner, series []*metrics.HistogramSeries) {
	var sender statementOwner
	walked := false
	for i, q := range batch.QueuedQueries {
		var owner statementOwner
		owned := false
		if owners != nil {
			owner, owned = ownerOf(owners[i], true)
		}
		if !owned {
			if !walked {
				sender, walked = t.callerOwner(3), true
			}
			owner = sender
		}
		series[i] = t.seriesFor(h, owner, q.SQL)
	}
}

// TraceBatchQuery implements pgx.BatchTracer. Each statement before the last is observed when its
// result arrives; the last statement is observed at TraceBatchEnd so the time spent in the last
// callback and pipeline close belongs to it and the batch's observations sum to its total time.
func (t *statementTimer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchQueryData) {
	if t.histogram.Load() == nil {
		return
	}
	if slot := connSlot(conn); slot != nil && slot.batchActive {
		if slot.batchSeen < len(slot.batchSeries)-1 {
			now := time.Now()
			slot.batchSeries[slot.batchSeen].Observe(now.Sub(slot.batchMark).Seconds())
			slot.batchMark = now
			slot.batchSeen++
		}
		return
	}
	if span, ok := ctx.Value(batchSpanKey{}).(*batchSpan); ok && span != nil {
		if span.seen < len(span.series)-1 {
			now := time.Now()
			span.series[span.seen].Observe(now.Sub(span.mark).Seconds())
			span.mark = now
			span.seen++
		}
	}
}

// TraceBatchEnd implements pgx.BatchTracer. Every queued statement not yet observed (the last
// statement on a normal batch, or all statements after an early failure/callback error) is
// observed once, splitting the remaining time since the last result (or batch start) equally.
func (t *statementTimer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	if t.histogram.Load() == nil {
		return
	}
	if slot := connSlot(conn); slot != nil && slot.batchActive {
		remaining := len(slot.batchSeries) - slot.batchSeen
		if remaining > 0 {
			each := time.Since(slot.batchMark).Seconds() / float64(remaining)
			for i := slot.batchSeen; i < len(slot.batchSeries); i++ {
				slot.batchSeries[i].Observe(each)
			}
		}
		clear(slot.batchSeries)
		slot.batchSeries = slot.batchSeries[:0]
		slot.batchActive = false
		slot.batchSeen = 0
		return
	}
	if span, ok := ctx.Value(batchSpanKey{}).(*batchSpan); ok && span != nil {
		remaining := len(span.series) - span.seen
		if remaining > 0 {
			each := time.Since(span.mark).Seconds() / float64(remaining)
			for i := span.seen; i < len(span.series); i++ {
				span.series[i].Observe(each)
			}
		}
		span.seen = len(span.series)
	}
}

// TraceCopyFromStart implements pgx.CopyFromTracer.
func (t *statementTimer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	h := t.histogram.Load()
	if h == nil {
		return ctx
	}
	owner := t.callerOwner(3)
	series := t.seriesFor(h, owner, copyFromSQL(data))
	now := time.Now()
	if slot := connSlot(conn); slot != nil && !slot.copyActive {
		slot.copyActive = true
		slot.copySeries = series
		slot.copyStarted = now
		return ctx
	}
	return &copySpan{Context: ctx, series: series, started: now}
}

// TraceCopyFromEnd implements pgx.CopyFromTracer.
func (t *statementTimer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	if t.histogram.Load() == nil {
		return
	}
	if slot := connSlot(conn); slot != nil && slot.copyActive {
		series, started := slot.copySeries, slot.copyStarted
		slot.copyActive = false
		slot.copySeries = nil
		if series != nil {
			series.Observe(time.Since(started).Seconds())
		}
		return
	}
	if span, ok := ctx.Value(copySpanKey{}).(*copySpan); ok && span != nil && span.series != nil {
		span.series.Observe(time.Since(span.started).Seconds())
	}
}

func copyFromSQL(data pgx.TraceCopyFromStartData) string {
	var b strings.Builder
	b.WriteString("copy ")
	b.WriteString(data.TableName.Sanitize())
	b.WriteString(" (")
	for i, col := range data.ColumnNames {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(pgx.Identifier{col}.Sanitize())
	}
	b.WriteString(") from stdin")
	return b.String()
}

func (t *statementTimer) fingerprintFor(sql string) string {
	t.fingerprintsMu.RLock()
	fp, ok := t.fingerprints[sql]
	t.fingerprintsMu.RUnlock()
	if ok {
		return fp
	}
	fp = StatementFingerprint(sql)
	t.fingerprintsMu.Lock()
	if existing, exists := t.fingerprints[sql]; exists {
		t.fingerprintsMu.Unlock()
		return existing
	}
	if len(t.fingerprints) >= maxCachedFingerprints {
		clear(t.fingerprints)
	}
	t.fingerprints[sql] = fp
	t.fingerprintsMu.Unlock()
	return fp
}

func (t *statementTimer) seriesFor(h *metrics.Histogram, owner statementOwner, sql string) *metrics.HistogramSeries {
	fp := t.fingerprintFor(sql)
	key := statementSeriesKey{
		module:      owner.module,
		function:    owner.function,
		fingerprint: fp,
	}
	t.seriesMu.RLock()
	series, ok := t.series[key]
	t.seriesMu.RUnlock()
	if ok {
		return series
	}
	t.seriesMu.Lock()
	if existing, exists := t.series[key]; exists {
		t.seriesMu.Unlock()
		return existing
	}
	series = h.Series(
		[2]string{"module", owner.module},
		[2]string{"statement", owner.function + "/" + fp},
	)
	t.series[key] = series
	t.seriesMu.Unlock()
	return series
}
