package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"runtime"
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
	// in memory per timer. Past this count a new text is fingerprinted on each execution without
	// being stored, so unboundedly varying SQL texts (e.g. inline literals) cannot grow memory.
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

type statementOwner struct {
	module   string
	function string
}

type frameResolution struct {
	skip  bool
	owner statementOwner
}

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
			elapsed := time.Since(started)
			if elapsed < 0 {
				elapsed = 0
			}
			series.Observe(elapsed.Seconds())
		}
		return
	}
	if span, ok := ctx.(*statementSpan); ok {
		series, started := span.series, span.started
		if series != nil {
			elapsed := time.Since(started)
			if elapsed < 0 {
				elapsed = 0
			}
			series.Observe(elapsed.Seconds())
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
		elapsed := time.Since(span.started)
		if elapsed < 0 {
			elapsed = 0
		}
		span.series.Observe(elapsed.Seconds())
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
			elapsed := now.Sub(slot.batchMark)
			if elapsed < 0 {
				elapsed = 0
			}
			slot.batchSeries[slot.batchSeen].Observe(elapsed.Seconds())
			slot.batchMark = now
			slot.batchSeen++
		}
		return
	}
	if span, ok := ctx.Value(batchSpanKey{}).(*batchSpan); ok && span != nil {
		if span.seen < len(span.series)-1 {
			now := time.Now()
			elapsed := now.Sub(span.mark)
			if elapsed < 0 {
				elapsed = 0
			}
			span.series[span.seen].Observe(elapsed.Seconds())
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
			elapsed := time.Since(slot.batchMark)
			if elapsed < 0 {
				elapsed = 0
			}
			each := elapsed.Seconds() / float64(remaining)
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
			elapsed := time.Since(span.mark)
			if elapsed < 0 {
				elapsed = 0
			}
			each := elapsed.Seconds() / float64(remaining)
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
			elapsed := time.Since(started)
			if elapsed < 0 {
				elapsed = 0
			}
			series.Observe(elapsed.Seconds())
		}
		return
	}
	if span, ok := ctx.Value(copySpanKey{}).(*copySpan); ok && span != nil && span.series != nil {
		elapsed := time.Since(span.started)
		if elapsed < 0 {
			elapsed = 0
		}
		span.series.Observe(elapsed.Seconds())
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

func (t *statementTimer) callerOwner(skip int) statementOwner {
	var pcs [statementStackDepth]uintptr
	n := runtime.Callers(skip, pcs[:])
	for _, pc := range pcs[:n] {
		if resolved := ownerFrames.resolve(pc); !resolved.skip {
			return resolved.owner
		}
	}
	return statementOwner{module: "unknown", function: "unknown"}
}

// ownerOf is the owner of a statement queued for a later send: the function that queued it,
// else the owner a docs ledger saved for the step that queued it, where the function that queued
// it is one the walk skips. False where present is false or neither is a frame the walk keeps,
// and the statement is named by its sender.
func ownerOf(owner queueOwner, present bool) (statementOwner, bool) {
	if !present {
		return statementOwner{}, false
	}
	for _, pc := range [2]uintptr{owner.pc, owner.step} {
		if pc == 0 {
			continue
		}
		if resolved := ownerFrames.resolve(pc); !resolved.skip {
			return resolved.owner, true
		}
	}
	return statementOwner{}, false
}

// CallerOwner is the program counter of the function that owns a statement its caller defers to
// a later step: the first frame above that caller that the statement timer's walk does not skip
// (shouldSkipFunction), zero where it skips every frame. A docs ledger saves it beside each step
// it defers, for the statements that step queues through a helper the walk skips
// (WriteBatch.RunStep).
func CallerOwner() uintptr {
	var pcs [statementStackDepth]uintptr
	n := runtime.Callers(3, pcs[:])
	for _, pc := range pcs[:n] {
		if !ownerFrames.resolve(pc).skip {
			return pc
		}
	}
	return 0
}

// frameCache keeps what each program counter resolves to: the first frame at it, an inlined one
// included, that the walk does not skip, with its owner. Which function a program counter is in
// does not change while the process runs, so one cache serves every timer and every queue.
type frameCache struct {
	mu     sync.RWMutex
	frames map[uintptr]frameResolution
}

var ownerFrames = frameCache{frames: make(map[uintptr]frameResolution, 512)}

func (c *frameCache) resolve(pc uintptr) frameResolution {
	c.mu.RLock()
	resolved, ok := c.frames[pc]
	c.mu.RUnlock()
	if ok {
		return resolved
	}
	frames := runtime.CallersFrames([]uintptr{pc})
	resolved = frameResolution{skip: true}
	for {
		frame, more := frames.Next()
		if frame.Function != "" && !shouldSkipFunction(frame.Function) {
			resolved = frameResolution{owner: ownerOfFunction(frame.Function)}
			break
		}
		if !more {
			break
		}
	}
	c.mu.Lock()
	c.frames[pc] = resolved
	c.mu.Unlock()
	return resolved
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
	if len(t.fingerprints) < maxCachedFingerprints {
		t.fingerprints[sql] = fp
	}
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

// ---------------------------------------------------------------------------
// Owner frame parsing and skip rules
// ---------------------------------------------------------------------------

// skippedStoreReceivers are the receiver types of internal/dispatch/store whose methods (and any
// closures those methods create) forward a caller's SQL or transaction rather than owning SQL of
// their own. Queued is among them because a read at a cut sends a write batch's statement from
// inside the callback Queued's methods install (cutBatchResults.Close runs it); statementTimer and
// poolTracer are the tracer's own frames above every statement.
var skippedStoreReceivers = map[string]bool{
	"Pool":            true,
	"cutTx":           true,
	"cutRow":          true,
	"cutBatchResults": true,
	"trackedTx":       true,
	"trackedRows":     true,
	"WriteBatch":      true,
	"Batch":           true,
	"Queued":          true,
	"statementTimer":  true,
	"poolTracer":      true,
}

// skippedStoreFreeFuncs are the free functions of internal/dispatch/store whose calls forward a
// caller's SQL or batch rather than owning SQL of their own.
var skippedStoreFreeFuncs = map[string]bool{
	"queryAtCut":     true,
	"queryRowAtCut":  true,
	"execAtCut":      true,
	"sendBatchAtCut": true,
	"bindBatch":      true,
	"endRead":        true,
	"QueueExec":      true,
	"RunWrite":       true,
}

// skippedDocsReceivers and skippedDocsFreeFuncs are docs's write layer: the functions that carry
// a writer's statement to its transaction's write phase, at once or deferred to a step its ledger
// runs later (docs/ledger.go), and own none of it. (*Ledger).Queue and AfterWrites defer a
// caller's step.
var (
	skippedDocsReceivers = map[string]bool{
		"writeStatement": true,
		"appendPlan":     true,
	}
	skippedDocsFreeFuncs = map[string]bool{
		"write":     true,
		"writeExec": true,
		"execStep":  true,
	}
	skippedLedgerMethods = map[string]bool{
		"Queue":       true,
		"AfterWrites": true,
	}
)

// forwardingMethodNames are pgx's querying method names, skipped on any receiver type outside
// internal/dispatch/store whose method forwards its caller's SQL (api.closureBudget,
// refs.taggedQueryer): one whose parameters are a context, the SQL and its arguments. The walk sees
// names alone, so notForwardingMethods names each method outside the store that has such a name
// and other parameters, and owns what it sends.
var forwardingMethodNames = map[string]bool{
	"Query":     true,
	"QueryRow":  true,
	"Exec":      true,
	"SendBatch": true,
	"CopyFrom":  true,
}

var notForwardingMethods = map[string]bool{
	pgmigratePkgPath + ".(Locking).Exec":                                             true,
	envoyModPrefix + "internal/dispatch/mergewindow/mergewindowtest.(*Harness).Exec": true,
}

// parseFunctionName splits a runtime.Frame.Function string into its package path, normalized
// receiver type name (without leading "*" or parentheses, empty for free functions), method or
// function name, and display name (with closures folded into their enclosing function and value
// receivers formatted as (T).Method, pointer receivers as (*T).Method).
func parseFunctionName(fn string) (pkg, recv, method, display string) {
	slash := strings.LastIndexByte(fn, '/')
	searchFrom := 0
	if slash >= 0 {
		searchFrom = slash + 1
	}
	dot := strings.IndexByte(fn[searchFrom:], '.')
	if dot < 0 {
		return "", "", fn, fn
	}
	dot += searchFrom
	pkg = fn[:dot]
	symbol := fn[dot+1:]
	symbol = strings.TrimSuffix(symbol, "-fm")

	parts := splitSymbolParts(symbol)
	for len(parts) > 1 && isClosurePart(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	if len(parts) == 0 {
		return pkg, "", symbol, symbol
	}
	if len(parts) == 1 {
		method = parts[0]
		return pkg, "", method, method
	}
	rawRecv := parts[0]
	method = parts[1]
	if strings.HasPrefix(rawRecv, "(*") && strings.HasSuffix(rawRecv, ")") {
		recv = rawRecv[2 : len(rawRecv)-1]
		display = rawRecv + "." + method
	} else if strings.HasPrefix(rawRecv, "(") && strings.HasSuffix(rawRecv, ")") {
		recv = rawRecv[1 : len(rawRecv)-1]
		display = rawRecv + "." + method
	} else {
		recv = rawRecv
		display = "(" + rawRecv + ")." + method
	}
	// Strip any generic type arguments from recv for skip-table lookup.
	if idx := strings.IndexByte(recv, '['); idx >= 0 {
		recv = recv[:idx]
	}
	return pkg, recv, method, display
}

func splitSymbolParts(symbol string) []string {
	var parts []string
	depthParen := 0
	depthBracket := 0
	start := 0
	for i := range len(symbol) {
		switch symbol[i] {
		case '(':
			depthParen++
		case ')':
			if depthParen > 0 {
				depthParen--
			}
		case '[':
			depthBracket++
		case ']':
			if depthBracket > 0 {
				depthBracket--
			}
		case '.':
			if depthParen == 0 && depthBracket == 0 {
				parts = append(parts, symbol[start:i])
				start = i + 1
			}
		}
	}
	parts = append(parts, symbol[start:])
	return parts
}

func isClosurePart(part string) bool {
	if part == "" {
		return false
	}
	for _, prefix := range []string{"func", "deferwrap", "gowrap"} {
		if rest, ok := strings.CutPrefix(part, prefix); ok && isAllDigits(rest) {
			return true
		}
	}
	return isAllDigits(part)
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func shouldSkipFunction(fn string) bool {
	if fn == "" {
		return true
	}
	pkg, recv, method, display := parseFunctionName(fn)
	if pkg == "" || pkg == "runtime" || strings.HasPrefix(pkg, "runtime/") {
		return true
	}
	if pkg == pgxPkgPath || strings.HasPrefix(pkg, pgxPkgPath+"/") {
		return true
	}
	if pkg == pgtracePkgPath && recv == "" && method == "Untraced" {
		return true
	}
	if pkg == apiPkgPath && recv == "" && method == "queueExec" {
		return true
	}
	switch pkg {
	case storePkgPath:
		if recv != "" {
			return skippedStoreReceivers[recv]
		}
		return skippedStoreFreeFuncs[method]
	case docsPkgPath:
		if skippedDocsReceivers[recv] || (recv == "Ledger" && skippedLedgerMethods[method]) {
			return true
		}
		if recv == "" && skippedDocsFreeFuncs[method] {
			return true
		}
	}
	return recv != "" && forwardingMethodNames[method] && !notForwardingMethods[pkg+"."+display]
}

func ownerOfFunction(fn string) statementOwner {
	pkg, _, _, display := parseFunctionName(fn)
	return statementOwner{
		module:   moduleOfPackage(pkg),
		function: display,
	}
}

func moduleOfPackage(pkg string) string {
	if mod, ok := strings.CutPrefix(pkg, dispatchPkgPrefix); ok {
		return mod
	}
	if mod, ok := strings.CutPrefix(pkg, envoyModPrefix); ok {
		return mod
	}
	if pkg == "" {
		return "unknown"
	}
	return pkg
}

// ---------------------------------------------------------------------------
// SQL normalization and fingerprinting
// ---------------------------------------------------------------------------

// StatementFingerprint returns the first 8 lowercase hex digits of the SHA-256 of sql after
// normalizeStatement.
func StatementFingerprint(sql string) string {
	normalized := normalizeStatement(sql)
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:4])
}

type sqlTokKind uint8

const (
	tokWord sqlTokKind = iota
	tokPlaceholder
	tokPunct
	tokGroup
)

type sqlToken struct {
	kind sqlTokKind
	text string
}

// normalizeStatement normalizes SQL text so statements that differ only in values, quoted names,
// list lengths, tuple counts, comments, casing of keywords/unquoted identifiers, whitespace, or
// loop-repeated terms normalize to the same canonical string:
//   - line (-- ...) and nested block (/* ... */) comments are dropped;
//   - string literals (single-quoted, E'/B'/X'/N'/U&', dollar-quoted), number literals, and
//     positional parameters ($1, $2, ...) become ?;
//   - unquoted keywords and identifiers are lowercased;
//   - every double-quoted identifier becomes "?", which no literal's ? matches: the server quotes
//     each name it builds from the data (pgx.Identifier.Sanitize), such as a project's partition
//     of meaning_vectors, its constraint and its index, so one statement keeps one name however
//     many projects it is sent for; a name static SQL quotes, as the collation "C", folds too,
//     which merges only two statements of one function that differ in that name alone;
//   - inside every parenthesized/bracketed group and at top level, contiguous repetitions of a
//     sequence of terms joined by +, and, or, comma (,), or union all, or of CASE WHEN...THEN
//     arms separated by whitespace only, are folded to a single copy;
//   - tokens are joined by single spaces with no space immediately inside () or [].
func normalizeStatement(sql string) string {
	raw := lexSQL(sql)
	tokens, _ := parseSQLGroups(raw, 0, "")
	folded := foldSQLTokens(tokens)
	return renderSQLTokens(folded)
}

func lexSQL(s string) []sqlToken {
	var out []sqlToken
	n := len(s)
	i := 0
	for i < n {
		c := s[i]
		// Skip whitespace.
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v' {
			i++
			continue
		}
		// Line comment: -- ... \n
		if c == '-' && i+1 < n && s[i+1] == '-' {
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		// Nested block comment: /* ... */
		if c == '/' && i+1 < n && s[i+1] == '*' {
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if s[i] == '/' && i+1 < n && s[i+1] == '*' {
					depth++
					i += 2
				} else if s[i] == '*' && i+1 < n && s[i+1] == '/' {
					depth--
					i += 2
				} else {
					i++
				}
			}
			continue
		}
		// Single-quoted string literal: '...'
		if c == '\'' {
			i = scanSingleQuoted(s, i, false)
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		// Prefixed string literals: E'...', B'...', X'...', N'...', U&'...'
		if (c == 'e' || c == 'E' || c == 'b' || c == 'B' || c == 'x' || c == 'X' || c == 'n' || c == 'N') &&
			i+1 < n && s[i+1] == '\'' {
			i = scanSingleQuoted(s, i+1, c == 'e' || c == 'E')
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		if (c == 'u' || c == 'U') && i+2 < n && s[i+1] == '&' && s[i+2] == '\'' {
			i = scanSingleQuoted(s, i+2, false)
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		// Double-quoted identifier: "..."
		if c == '"' {
			i++
			for i < n {
				if s[i] == '"' {
					if i+1 < n && s[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			out = append(out, sqlToken{kind: tokWord, text: `"?"`})
			continue
		}
		// Positional parameter ($1, $2, ...) or dollar-quoted string ($tag$...$tag$).
		if c == '$' {
			if i+1 < n && isASCIIDigit(s[i+1]) {
				i += 2
				for i < n && isASCIIDigit(s[i]) {
					i++
				}
				out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
				continue
			}
			if end, ok := scanDollarQuoted(s, i); ok {
				i = end
				out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
				continue
			}
			out = append(out, sqlToken{kind: tokPunct, text: "$"})
			i++
			continue
		}
		// Number literal: digits or .digits
		if isASCIIDigit(c) || (c == '.' && i+1 < n && isASCIIDigit(s[i+1])) {
			i = scanNumber(s, i)
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			continue
		}
		// Unquoted keyword or identifier (lowercased).
		if isIdentStart(c) {
			start := i
			i++
			for i < n && isIdentCont(s[i]) {
				i++
			}
			out = append(out, sqlToken{kind: tokWord, text: strings.ToLower(s[start:i])})
			continue
		}
		// Standalone '?' placeholder (not ?& or ?| JSONB operator).
		if c == '?' {
			if i+1 < n && (s[i+1] == '&' || s[i+1] == '|') {
				out = append(out, sqlToken{kind: tokPunct, text: s[i : i+2]})
				i += 2
				continue
			}
			out = append(out, sqlToken{kind: tokPlaceholder, text: "?"})
			i++
			continue
		}
		// Multi-character operators.
		if opLen := matchMultiCharOp(s, i); opLen > 1 {
			out = append(out, sqlToken{kind: tokPunct, text: s[i : i+opLen]})
			i += opLen
			continue
		}
		// Single-character punctuation or operator.
		out = append(out, sqlToken{kind: tokPunct, text: s[i : i+1]})
		i++
	}
	return out
}

func scanSingleQuoted(s string, start int, backslashEscape bool) int {
	n := len(s)
	i := start + 1
	for i < n {
		if backslashEscape && s[i] == '\\' && i+1 < n {
			i += 2
			continue
		}
		if s[i] == '\'' {
			if i+1 < n && s[i+1] == '\'' {
				i += 2
				continue
			}
			return i + 1
		}
		i++
	}
	return n
}

func scanDollarQuoted(s string, start int) (int, bool) {
	n := len(s)
	endTag := start + 1
	if endTag < n && s[endTag] != '$' {
		if !isIdentStart(s[endTag]) {
			return 0, false
		}
		endTag++
		for endTag < n && isIdentCont(s[endTag]) && s[endTag] != '$' {
			endTag++
		}
	}
	if endTag >= n || s[endTag] != '$' {
		return 0, false
	}
	tag := s[start : endTag+1]
	rest := s[endTag+1:]
	closeIdx := strings.Index(rest, tag)
	if closeIdx < 0 {
		return n, true
	}
	return endTag + 1 + closeIdx + len(tag), true
}

func scanNumber(s string, start int) int {
	n := len(s)
	i := start
	// Hex / binary / octal integer literal: 0x..., 0b..., 0o...
	if s[i] == '0' && i+2 < n {
		switch s[i+1] {
		case 'x', 'X':
			if isHexDigit(s[i+2]) {
				i += 2
				for i < n && (isHexDigit(s[i]) || s[i] == '_') {
					i++
				}
				return i
			}
		case 'b', 'B':
			if s[i+2] == '0' || s[i+2] == '1' {
				i += 2
				for i < n && (s[i] == '0' || s[i] == '1' || s[i] == '_') {
					i++
				}
				return i
			}
		case 'o', 'O':
			if s[i+2] >= '0' && s[i+2] <= '7' {
				i += 2
				for i < n && ((s[i] >= '0' && s[i] <= '7') || s[i] == '_') {
					i++
				}
				return i
			}
		}
	}
	for i < n && (isASCIIDigit(s[i]) || s[i] == '_') {
		i++
	}
	if i < n && s[i] == '.' && (i+1 >= n || s[i+1] != '.') {
		i++
		for i < n && (isASCIIDigit(s[i]) || s[i] == '_') {
			i++
		}
	}
	if i < n && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < n && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < n && isASCIIDigit(s[j]) {
			i = j + 1
			for i < n && (isASCIIDigit(s[i]) || s[i] == '_') {
				i++
			}
		}
	}
	return i
}

func matchMultiCharOp(s string, i int) int {
	rem := len(s) - i
	if rem >= 3 {
		switch s[i : i+3] {
		case "<=>", "#>>", "!~*":
			return 3
		}
	}
	if rem >= 2 {
		switch s[i : i+2] {
		case "::", "->", "->>", "#>", "<>", "!=", "<=", ">=", "||", "@>", "<@", "&&", "<<", ">>", "!~", "~*", ":=", "=>":
			return 2
		}
	}
	return 1
}

func isASCIIDigit(c byte) bool { return c >= '0' && c <= '9' }

func isHexDigit(c byte) bool {
	return isASCIIDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || c >= 0x80
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || isASCIIDigit(c) || c == '$'
}

// parseSQLGroups recursively turns matching (...) and [...] pairs into single tokGroup tokens
// whose inner tokens have already been folded and rendered, so outer folding treats each group as
// one atomic term.
func parseSQLGroups(raw []sqlToken, start int, closeDelim string) ([]sqlToken, int) {
	var out []sqlToken
	i := start
	for i < len(raw) {
		tok := raw[i]
		if closeDelim != "" && tok.kind == tokPunct && tok.text == closeDelim {
			return out, i + 1
		}
		if tok.kind == tokPunct && (tok.text == "(" || tok.text == "[") {
			wantClose := ")"
			if tok.text == "[" {
				wantClose = "]"
			}
			inner, next := parseSQLGroups(raw, i+1, wantClose)
			// Only collapse into a group when the matching closer was found.
			if next > i+1 && next <= len(raw) && raw[next-1].kind == tokPunct && raw[next-1].text == wantClose {
				foldedInner := foldSQLTokens(inner)
				rendered := tok.text + renderSQLTokens(foldedInner) + wantClose
				out = append(out, sqlToken{kind: tokGroup, text: rendered})
				i = next
				continue
			}
		}
		out = append(out, tok)
		i++
	}
	return out, i
}

type foldOperator struct {
	tokens []string
	prec   int
}

// foldOperators ordered from tightest to loosest so inner folds simplify outer repetitions.
var foldOperators = []foldOperator{
	{tokens: []string{"+"}, prec: 6},
	{tokens: []string{"and"}, prec: 4},
	{tokens: []string{"or"}, prec: 3},
	{tokens: []string{","}, prec: 2},
	{tokens: []string{"union", "all"}, prec: 1},
}

func foldSQLTokens(tokens []sqlToken) []sqlToken {
	if len(tokens) < 2 {
		return tokens
	}
	for {
		changed := false
		for _, op := range foldOperators {
			var did bool
			tokens, did = foldByOperator(tokens, op)
			if did {
				changed = true
			}
		}
		var didWhen bool
		tokens, didWhen = foldWhenArms(tokens)
		if didWhen {
			changed = true
		}
		if !changed {
			return tokens
		}
	}
}

// tokenPrecedence returns the binding level of a token:
//   - 0: clause keyword or statement delimiter (lowest; separates clauses)
//   - 1: union / intersect / except
//   - 2: comma (,)
//   - 3: or
//   - 4: and
//   - 5: comparison / boolean prefix (not, =, <>, <, <=, >, >=, is, in, like, ilike, between, ...)
//   - 6: additive (+, -)
//   - 7: multiplicative / member / cast (*, /, %, ||, ->, ->>, ::, ., ^)
//   - 8: value / identifier / group (highest; never a boundary delimiter on its own)
func tokenPrecedence(tok sqlToken) int {
	if tok.kind == tokGroup || tok.kind == tokPlaceholder {
		return 8
	}
	switch tok.text {
	case ";", "select", "distinct", "from", "where", "having", "values", "returning", "set",
		"by", "on", "when", "then", "else", "end", "as", "case", "limit", "offset", "fetch",
		"for", "order", "group", "window", "into", "with", "recursive", "using", "join",
		"left", "right", "inner", "outer", "full", "cross", "natural", "lateral", "conflict",
		"do", "nothing", "update", "delete", "insert", "filter", "over", "partition", "within":
		return 0
	case "union", "intersect", "except":
		return 1
	case ",":
		return 2
	case "or":
		return 3
	case "and":
		return 4
	case "not", "=", "<>", "!=", "<", "<=", ">", ">=", "is", "in", "like", "ilike", "similar",
		"between", "~", "~*", "!~", "!~*", "@>", "<@", "?&", "?|", "<=>":
		return 5
	case "+", "-":
		return 6
	case "*", "/", "%", "||", "->", "->>", "#>", "#>>", "^", "::", ".", "<<", ">>", "&", "|", "#":
		return 7
	default:
		return 8
	}
}

func matchesOp(tokens []sqlToken, idx int, op []string) bool {
	if idx+len(op) > len(tokens) {
		return false
	}
	for k, w := range op {
		if tokens[idx+k].kind == tokGroup || tokens[idx+k].text != w {
			return false
		}
	}
	return true
}

func validLeftBoundary(tokens []sqlToken, start int, op foldOperator) bool {
	if start == 0 {
		return true
	}
	// Preceded by the same operator (e.g. a + X + X).
	if start >= len(op.tokens) && matchesOp(tokens, start-len(op.tokens), op.tokens) {
		return true
	}
	prev := tokens[start-1]
	if op.prec == 1 {
		// union all: a query branch may follow a CTE's closing group, "as", ";", or set op.
		return prev.kind == tokGroup || tokenPrecedence(prev) <= 1
	}
	return tokenPrecedence(prev) < op.prec
}

func validRightBoundary(tokens []sqlToken, end int, op foldOperator) bool {
	if end == len(tokens) {
		return true
	}
	if matchesOp(tokens, end, op.tokens) {
		return true
	}
	next := tokens[end]
	if op.prec == 1 {
		// union all: right boundary may be ;, order, limit, offset, fetch, for, union, intersect, except.
		return tokenPrecedence(next) <= 1
	}
	return tokenPrecedence(next) < op.prec
}

func termContainsLooserToken(tokens []sqlToken, start, end int, op foldOperator) bool {
	for i := start; i < end; i++ {
		if op.prec == 1 {
			if tokens[i].text == ";" {
				return true
			}
			continue
		}
		if tokenPrecedence(tokens[i]) < op.prec {
			return true
		}
	}
	return false
}

func tokensEqual(a, b []sqlToken) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].kind != b[i].kind || a[i].text != b[i].text {
			return false
		}
	}
	return true
}

func foldByOperator(tokens []sqlToken, op foldOperator) ([]sqlToken, bool) {
	opLen := len(op.tokens)
	var opPositions []int
	for i := 0; i <= len(tokens)-opLen; i++ {
		if matchesOp(tokens, i, op.tokens) {
			opPositions = append(opPositions, i)
		}
	}
	if len(opPositions) == 0 {
		return tokens, false
	}

	changed := false
	var out []sqlToken
	n := len(tokens)
	i := 0
	for i < n {
		if !validLeftBoundary(tokens, i, op) {
			if changed {
				out = append(out, tokens[i])
			}
			i++
			continue
		}
		// For union all, a branch must start with select, values, table, or a parenthesized group.
		if op.prec == 1 && tokens[i].kind != tokGroup &&
			tokens[i].text != "select" && tokens[i].text != "values" && tokens[i].text != "table" {
			if changed {
				out = append(out, tokens[i])
			}
			i++
			continue
		}

		folded := false
		for _, opIdx := range opPositions {
			if opIdx <= i {
				continue
			}
			termLen := opIdx - i
			secondStart := opIdx + opLen
			if secondStart+termLen > n {
				break
			}
			if tokens[secondStart].kind != tokens[i].kind || tokens[secondStart].text != tokens[i].text {
				continue
			}
			if termContainsLooserToken(tokens, i, opIdx, op) {
				break
			}
			term := tokens[i:opIdx]
			if !tokensEqual(term, tokens[secondStart:secondStart+termLen]) {
				continue
			}
			// Extend across all contiguous copies of (op + term).
			end := secondStart + termLen
			for end+opLen+termLen <= n &&
				matchesOp(tokens, end, op.tokens) &&
				tokensEqual(term, tokens[end+opLen:end+opLen+termLen]) {
				end += opLen + termLen
			}
			if !validRightBoundary(tokens, end, op) {
				continue
			}
			if !changed {
				out = make([]sqlToken, 0, n)
				out = append(out, tokens[:i]...)
				changed = true
			}
			out = append(out, term...)
			i = end
			folded = true
			break
		}
		if !folded {
			if changed {
				out = append(out, tokens[i])
			}
			i++
		}
	}
	if !changed {
		return tokens, false
	}
	return out, true
}

// foldWhenArms folds contiguous repetitions of CASE `when ... then ...` arms separated only by
// whitespace (for example refs.CanonicalRepoSQL's `case lower(repo) when ? then ? when ? then ?
// else repo end`).
func foldWhenArms(tokens []sqlToken) ([]sqlToken, bool) {
	n := len(tokens)
	changed := false
	var out []sqlToken
	i := 0
	for i < n {
		if tokens[i].kind != tokWord || tokens[i].text != "when" {
			if changed {
				out = append(out, tokens[i])
			}
			i++
			continue
		}
		folded := false
		maxLen := (n - i) / 2
		for L := 2; L <= maxLen; L++ {
			if tokens[i+L].kind != tokWord || tokens[i+L].text != "when" {
				continue
			}
			if !containsWord(tokens[i:i+L], "then") {
				continue
			}
			if containsWord(tokens[i:i+L], "else") || containsWord(tokens[i:i+L], "end") {
				break
			}
			term := tokens[i : i+L]
			if !tokensEqual(term, tokens[i+L:i+2*L]) {
				continue
			}
			end := i + 2*L
			for end+L <= n && tokensEqual(term, tokens[end:end+L]) {
				end += L
			}
			if !changed {
				out = make([]sqlToken, 0, n)
				out = append(out, tokens[:i]...)
				changed = true
			}
			out = append(out, term...)
			i = end
			folded = true
			break
		}
		if !folded {
			if changed {
				out = append(out, tokens[i])
			}
			i++
		}
	}
	if !changed {
		return tokens, false
	}
	return out, true
}

func containsWord(tokens []sqlToken, word string) bool {
	for _, tok := range tokens {
		if tok.kind == tokWord && tok.text == word {
			return true
		}
	}
	return false
}

func renderSQLTokens(tokens []sqlToken) string {
	if len(tokens) == 0 {
		return ""
	}
	if len(tokens) == 1 {
		return tokens[0].text
	}
	total := len(tokens) - 1
	for _, tok := range tokens {
		total += len(tok.text)
	}
	var b strings.Builder
	b.Grow(total)
	for i, tok := range tokens {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(tok.text)
	}
	return b.String()
}
