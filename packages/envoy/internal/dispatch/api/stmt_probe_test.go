package api

// Scratch probe for INFRA-9347 b-routes; never merge. It times each statement of an issue create
// and of a keyword search on hosted, with the handler function and the store site that sent it.

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type statementProbeKey struct{}

type probeSpanKey struct{}

type statementProbe struct {
	mu    sync.Mutex
	start time.Time
	lines []probeLine
	waits time.Duration
}

type probeLine struct {
	at, took      time.Duration
	sql           string
	handler, site string
	batch         int
}

type probeSpan struct {
	probe         *statementProbe
	started       time.Time
	sql           string
	handler, site string
	batch         int
}

type probeTracer struct{}

var probeSpaces = regexp.MustCompile(`\s+`)

func probeCallers() (handler, site string) {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(4, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		name := frame.Function
		short := name[strings.LastIndex(name, "/")+1:]
		inEnvoy := strings.Contains(name, "sjawhar/envoy/")
		skip := strings.Contains(name, "jackc/") || strings.Contains(name, "storetest") || strings.Contains(short, "probe") ||
			strings.HasPrefix(short, "store.(*Pool)") || strings.HasPrefix(short, "store.Pool") || strings.Contains(short, "asof.") ||
			strings.Contains(short, "panicOnARefusalAtACut")
		if inEnvoy && !skip && site == "" {
			site = short
		}
		if strings.Contains(name, "/dispatch/api.") && !skip && handler == "" &&
			!strings.Contains(short, "func") {
			handler = short
		}
		if !more || (handler != "" && site != "") {
			break
		}
	}
	return handler, site
}

func startProbe(ctx context.Context, sql string, batch int) context.Context {
	p, _ := ctx.Value(statementProbeKey{}).(*statementProbe)
	if p == nil {
		return ctx
	}
	handler, site := probeCallers()
	return context.WithValue(ctx, probeSpanKey{}, &probeSpan{probe: p, started: time.Now(), sql: sql, handler: handler, site: site, batch: batch})
}

func endProbe(ctx context.Context) {
	s, _ := ctx.Value(probeSpanKey{}).(*probeSpan)
	if s == nil {
		return
	}
	end := time.Now()
	s.probe.mu.Lock()
	defer s.probe.mu.Unlock()
	s.probe.lines = append(s.probe.lines, probeLine{at: s.started.Sub(s.probe.start), took: end.Sub(s.started), sql: s.sql,
		handler: s.handler, site: s.site, batch: s.batch})
}

func (probeTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return startProbe(ctx, data.SQL, 0)
}

func (probeTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	endProbe(ctx)
}

func (probeTracer) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	sql, n := "", 0
	if data.Batch != nil {
		n = len(data.Batch.QueuedQueries)
		if n > 0 {
			sql = data.Batch.QueuedQueries[0].SQL
		}
	}
	return startProbe(ctx, sql, n)
}

func (probeTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (probeTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	endProbe(ctx)
}

type probeAcquireKey struct{}

func (probeTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if p, _ := ctx.Value(statementProbeKey{}).(*statementProbe); p != nil {
		return context.WithValue(ctx, probeAcquireKey{}, time.Now())
	}
	return ctx
}

func (probeTracer) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	p, _ := ctx.Value(statementProbeKey{}).(*statementProbe)
	started, ok := ctx.Value(probeAcquireKey{}).(time.Time)
	if p == nil || !ok {
		return
	}
	p.mu.Lock()
	p.waits += time.Since(started)
	p.mu.Unlock()
}

func (probeTracer) TraceRelease(*pgxpool.Pool, pgxpool.TraceReleaseData) {}

func probeMS(d time.Duration) string { return fmt.Sprintf("%.1f", float64(d.Microseconds())/1000) }

func probeRequest(t *testing.T, handler http.Handler, name, method, target string, body any, login string, want int) {
	t.Helper()
	probe := &statementProbe{}
	probed := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		probe.start = time.Now()
		handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), statementProbeKey{}, probe)))
	})
	started := time.Now()
	response := dispatchRequest(t, probed, method, target, body, login)
	elapsed := time.Since(started)
	if response.Code != want {
		t.Fatalf("PROBE %s: %s %s answered %d %.400s", name, method, target, response.Code, response.Body.String())
	}
	time.Sleep(300 * time.Millisecond)
	probe.mu.Lock()
	lines := slices.Clone(probe.lines)
	waits := probe.waits
	probe.mu.Unlock()
	sort.Slice(lines, func(i, j int) bool { return lines[i].at < lines[j].at })
	var inRequest, after time.Duration
	byHandler, bySite := map[string]time.Duration{}, map[string]time.Duration{}
	countSite := map[string]int{}
	end := time.Duration(0)
	var gaps time.Duration
	for _, line := range lines {
		if line.at > elapsed {
			after += line.took
			continue
		}
		inRequest += line.took
		if line.at > end {
			gaps += line.at - end
		}
		end = max(end, line.at+line.took)
		byHandler[line.handler] += line.took
		bySite[line.site] += line.took
		countSite[line.site]++
	}
	if elapsed > end {
		gaps += elapsed - end
	}
	t.Logf("PROBE req name=%s %s %s code=%d elapsed_ms=%s statements=%d statement_ms=%s pool_wait_ms=%s between_statements_ms=%s after_answer_statements_ms=%s",
		name, method, target, response.Code, probeMS(elapsed), len(lines), probeMS(inRequest), probeMS(waits), probeMS(gaps), probeMS(after))
	for _, kv := range probeSortedDurations(byHandler) {
		t.Logf("PROBE handler name=%s fn=%s statement_ms=%s", name, kv.key, probeMS(kv.value))
	}
	for _, kv := range probeSortedDurations(bySite) {
		t.Logf("PROBE site name=%s fn=%s n=%d statement_ms=%s", name, kv.key, countSite[kv.key], probeMS(kv.value))
	}
	prev := time.Duration(0)
	for _, line := range lines {
		sql := probeSpaces.ReplaceAllString(strings.TrimSpace(line.sql), " ")
		if len(sql) > 160 {
			sql = sql[:160]
		}
		t.Logf("PROBE stmt name=%s at_ms=%s took_ms=%s gap_ms=%s batch=%d handler=%s site=%s sql=%s",
			name, probeMS(line.at), probeMS(line.took), probeMS(max(0, line.at-prev)), line.batch, line.handler, line.site, sql)
		prev = max(prev, line.at+line.took)
	}
}

type probeDurationEntry struct {
	key   string
	value time.Duration
}

func probeSortedDurations(m map[string]time.Duration) []probeDurationEntry {
	out := make([]probeDurationEntry, 0, len(m))
	for k, v := range m {
		out = append(out, probeDurationEntry{k, v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].value > out[j].value })
	return out
}

func probeStatements(t *testing.T) {
	handler, database, _ := newTestServer(t, testServerOptions{tracer: probeTracer{}})
	login := "alice"
	if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRB", "name": "The probe project"}, login); r.Code != http.StatusCreated {
		t.Fatalf("PROBE create project: %d %s", r.Code, r.Body.String())
	}
	for i := range 12 {
		if r := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "PRB", "title": fmt.Sprintf("Drive the widget %d", i),
		}, login); r.Code != http.StatusCreated {
			t.Fatalf("PROBE warm issue %d: %d %s", i, r.Code, r.Body.String())
		}
	}
	for i := range 3 {
		probeRequest(t, handler, fmt.Sprintf("issue-create-%d", i+1), http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "PRB", "title": fmt.Sprintf("Probe the drive %d", i),
		}, login, http.StatusCreated)
	}
	probeRequest(t, handler, "issue-create-with-spec", http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "PRB", "title": "Probe the drive with a spec", "spec": driveSpec,
	}, login, http.StatusCreated)
	awaitSettledDocuments(t, database)
	drainSearchItems(t, t.Context(), database)
	for i := range 3 {
		probeRequest(t, handler, fmt.Sprintf("keyword-search-%d", i+1), http.MethodGet, "/api/v1/search?q=drive", nil, login, http.StatusOK)
	}
	probeRequest(t, handler, "keyword-search-results", http.MethodGet, "/api/v1/search/results?q=drive", nil, login, http.StatusOK)
}
