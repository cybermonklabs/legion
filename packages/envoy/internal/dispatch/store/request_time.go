package store

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/metrics"
)

type requestTimer struct{ waits *metrics.HistogramSeries }

func withRequestTime(tracer pgx.QueryTracer, timer requestTimer) pgx.QueryTracer {
	if tracer == nil {
		return timer
	}
	return multitracer.New(timer, tracer)
}

type timedSpan struct {
	context.Context
	timing     *accesslog.Timing
	started    time.Time
	statements int
	ended      atomic.Bool
	label      string
	pid        uint32
	ran        [3]int64
	marked     [3]int64
	marks      int
	seenWords  string
}

type backendSeen struct {
	first      time.Time
	statements atomic.Int64
	mu         sync.Mutex
	texts      map[string]bool
}

var backendsSeen sync.Map

type cachedStatements interface {
	Get(sql string) *pgconn.StatementDescription
	Len() int
	Cap() int
}

func statementCacheOf(conn *pgx.Conn) cachedStatements {
	field := reflect.ValueOf(conn).Elem().FieldByName("statementCache")
	if !field.IsValid() {
		return nil
	}
	value := reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Elem()
	if value.IsNil() {
		return nil
	}
	cache, _ := value.Interface().(cachedStatements)
	return cache
}

func backendSched(pid uint32) [3]int64 {
	var ran [3]int64
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/schedstat", pid))
	if err == nil {
		_, _ = fmt.Sscan(string(raw), &ran[0], &ran[1], &ran[2])
	}
	return ran
}

func withBackend(ctx context.Context, conn *pgx.Conn, texts []string) context.Context {
	if span := timedSpanOf(ctx); span != nil && conn != nil && span.pid == 0 {
		span.pid = conn.PgConn().PID()
		loaded, _ := backendsSeen.LoadOrStore(span.pid, &backendSeen{first: time.Now(), texts: map[string]bool{}})
		seen := loaded.(*backendSeen)
		before := seen.statements.Add(1) - 1
		uncached, cached, capacity := -1, -1, -1
		if cache := statementCacheOf(conn); cache != nil {
			uncached, cached, capacity = 0, cache.Len(), cache.Cap()
			for _, text := range texts {
				if cache.Get(text) == nil {
					uncached++
				}
			}
		}
		fresh := 0
		seen.mu.Lock()
		for _, text := range texts {
			if !seen.texts[text] {
				seen.texts[text] = true
				fresh++
			}
		}
		seen.mu.Unlock()
		span.seenWords = fmt.Sprintf("%d %d %d %d %d %d %d", time.Since(seen.first).Microseconds(), before, len(texts), uncached, fresh, cached, capacity)
		span.ran = backendSched(span.pid)
		span.marked = span.ran
	}
	return ctx
}

type timedSpanKey struct{}

func (s *timedSpan) Value(key any) any {
	if key == (timedSpanKey{}) {
		return s
	}
	return s.Context.Value(key)
}

func startTimed(ctx context.Context, statements int) context.Context {
	return startLabeled(ctx, statements, "")
}

func startLabeled(ctx context.Context, statements int, sql string) context.Context {
	timing := accesslog.TimingOf(ctx)
	if timing == nil {
		return ctx
	}
	return &timedSpan{Context: ctx, timing: timing, started: time.Now(), statements: statements, label: labelOf(sql)}
}

func labelOf(sql string) string {
	label := strings.Join(strings.Fields(sql), " ")
	if len(label) > 90 {
		label = label[:90]
	}
	return strings.NewReplacer("|", "/", "@", "a").Replace(label)
}

func timedSpanOf(ctx context.Context) *timedSpan {
	span, _ := ctx.Value(timedSpanKey{}).(*timedSpan)
	return span
}

func endStatements(ctx context.Context) {
	if span := timedSpanOf(ctx); span != nil && span.ended.CompareAndSwap(false, true) {
		spent := time.Since(span.started)
		span.timing.AddDatabase(spent, span.statements)
		span.timing.AddEach(span.label, span.started, spent)
		if span.pid != 0 {
			ran := backendSched(span.pid)
			span.timing.AddEach(fmt.Sprintf("sched %d %d %d %d %s", span.pid, ran[0]-span.ran[0], ran[1]-span.ran[1], ran[2]-span.ran[2], span.seenWords), span.started, spent)
		}
	}
}

func (requestTimer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == ClearArguments {
		return startTimed(ctx, 0)
	}
	return withBackend(startLabeled(ctx, 1, data.SQL), conn, []string{data.SQL})
}

func (requestTimer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := 0
	first := ""
	var texts []string
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			texts = append(texts, queued.SQL)
		}
		queued, _ := CallersStatements(data.Batch)
		statements = len(queued)
		if len(data.Batch.QueuedQueries) > 0 {
			first = data.Batch.QueuedQueries[0].SQL
		}
	}
	return withBackend(startLabeled(ctx, statements, "batch "+first), conn, texts)
}

func (requestTimer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if span := timedSpanOf(ctx); span != nil {
		started := data.ReadStartTime
		if started.IsZero() {
			started = time.Now()
		}
		span.timing.AddEach("q "+labelOf(data.SQL), started, time.Since(started))
		if span.pid != 0 {
			ran := backendSched(span.pid)
			span.timing.AddEach(fmt.Sprintf("qs %d %d %d", span.marks, ran[0]-span.marked[0], ran[1]-span.marked[1]), started, time.Since(started))
			span.marked = ran
			span.marks++
		}
	}
}

func (requestTimer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endStatements(ctx)
}

func (requestTimer) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return startTimed(ctx, 1)
}

func (requestTimer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	endStatements(ctx)
}

func (t requestTimer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if t.waits == nil {
		return startTimed(ctx, 0)
	}
	return &timedSpan{Context: ctx, timing: accesslog.TimingOf(ctx), started: time.Now()}
}

func (t requestTimer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	if span := timedSpanOf(ctx); span != nil {
		waited := time.Since(span.started)
		span.timing.AddPoolWait(waited)
		span.timing.AddEach("acquire", span.started, waited)
		if t.waits != nil {
			t.waits.Observe(waited.Seconds())
		}
	}
}
