package mergewindow_test

// Scratch measurement of the 700 pull request verdict cases (INFRA-9347), not for merge: the wall
// time of each phase, the time of each statement by phase, one CPU profile of the process for each
// phase, and the garbage collector's work in each phase.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type probeKey struct{ phase, kind, sql string }

type probeStat struct {
	n         int
	ns, maxNS int64
}

type probeStartKey struct{}

type probeStart struct {
	at        time.Time
	kind, sql string
}

type verdictProbe struct {
	*windowStatements
	t       *testing.T
	enabled bool
	name    string
	dir     string

	mu         sync.Mutex
	phase      string
	phaseStart time.Time
	index      int
	cpu        *os.File
	gc         runtime.MemStats
	lines      []string
	stats      map[probeKey]*probeStat
}

func newVerdictProbe(t *testing.T, inner *windowStatements, enabled bool) *verdictProbe {
	p := &verdictProbe{windowStatements: inner, t: t, enabled: enabled, stats: map[probeKey]*probeStat{}}
	if !enabled {
		return p
	}
	p.name = strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
	p.dir = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	pprof.SetGoroutineLabels(pprof.WithLabels(context.Background(), pprof.Labels("case", p.name)))
	p.mark("database_and_harness")
	t.Cleanup(p.finish)
	return p
}

// mark ends the phase that runs and begins next.
func (p *verdictProbe) mark(next string) {
	if !p.enabled {
		return
	}
	now := time.Now()
	var gc runtime.MemStats
	runtime.ReadMemStats(&gc)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.phase != "" {
		p.lines = append(p.lines, fmt.Sprintf("%-28s wall=%7.3fs gcs=%3d gc_pause=%6.3fs heap_alloc=%5dMiB total_alloc=+%5dMiB",
			p.phase, now.Sub(p.phaseStart).Seconds(), gc.NumGC-p.gc.NumGC, float64(gc.PauseTotalNs-p.gc.PauseTotalNs)/1e9,
			gc.HeapAlloc>>20, (gc.TotalAlloc-p.gc.TotalAlloc)>>20))
	}
	if p.cpu != nil {
		pprof.StopCPUProfile()
		_ = p.cpu.Close()
		p.cpu = nil
	}
	p.phase, p.phaseStart, p.gc = next, now, gc
	if next == "" || p.dir == "" {
		return
	}
	p.index++
	f, err := os.Create(filepath.Join(p.dir, fmt.Sprintf("cpu-%s-%02d-%s.prof", p.name, p.index, next)))
	if err != nil {
		p.t.Logf("probe: %v", err)
		return
	}
	if err := pprof.StartCPUProfile(f); err != nil {
		p.t.Logf("probe: a CPU profile of %s: %v", next, err)
		_ = f.Close()
		return
	}
	p.cpu = f
}

func (p *verdictProbe) finish() {
	p.mark("")
	p.mu.Lock()
	defer p.mu.Unlock()
	p.t.Logf("probe phases of %s:\n%s", p.name, strings.Join(p.lines, "\n"))
	keys := make([]probeKey, 0, len(p.stats))
	for k := range p.stats {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b probeKey) int {
		if a.phase != b.phase {
			return strings.Compare(a.phase, b.phase)
		}
		return int(p.stats[b].ns - p.stats[a].ns)
	})
	var out strings.Builder
	out.WriteString("phase\tkind\tcount\ttotal_s\tmean_ms\tmax_ms\tsql\n")
	for _, k := range keys {
		s := p.stats[k]
		fmt.Fprintf(&out, "%s\t%s\t%d\t%.3f\t%.3f\t%.3f\t%s\n", k.phase, k.kind, s.n, float64(s.ns)/1e9, float64(s.ns)/float64(s.n)/1e6, float64(s.maxNS)/1e6, k.sql)
	}
	if p.dir != "" {
		if err := os.WriteFile(filepath.Join(p.dir, "sql-"+p.name+".tsv"), []byte(out.String()), 0o644); err != nil {
			p.t.Logf("probe: %v", err)
		}
	}
	byPhase := map[string][2]float64{}
	for k, s := range p.stats {
		v := byPhase[k.phase]
		v[0] += float64(s.n)
		v[1] += float64(s.ns) / 1e9
		byPhase[k.phase] = v
	}
	var summary []string
	for phase, v := range byPhase {
		summary = append(summary, fmt.Sprintf("%-28s statements=%6.0f statement_time=%7.3fs", phase, v[0], v[1]))
	}
	slices.Sort(summary)
	p.t.Logf("probe statements of %s by phase (all connections; acquire waits are kind acquire):\n%s", p.name, strings.Join(summary, "\n"))
}

func (p *verdictProbe) start(ctx context.Context, kind, sql string) context.Context {
	if !p.enabled {
		return ctx
	}
	return context.WithValue(ctx, probeStartKey{}, &probeStart{at: time.Now(), kind: kind, sql: sql})
}

func (p *verdictProbe) end(ctx context.Context) {
	s, ok := ctx.Value(probeStartKey{}).(*probeStart)
	if !ok {
		return
	}
	took := time.Since(s.at).Nanoseconds()
	sql := strings.Join(strings.Fields(s.sql), " ")
	if len(sql) > 160 {
		sql = sql[:160]
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	k := probeKey{phase: fmt.Sprintf("%02d-%s", p.index, p.phase), kind: s.kind, sql: sql}
	st := p.stats[k]
	if st == nil {
		st = &probeStat{}
		p.stats[k] = st
	}
	st.n++
	st.ns += took
	st.maxNS = max(st.maxNS, took)
}

func (p *verdictProbe) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return p.start(p.windowStatements.TraceQueryStart(ctx, conn, data), "query", data.SQL)
}

func (p *verdictProbe) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	p.windowStatements.TraceQueryEnd(ctx, conn, data)
	p.end(ctx)
}

func (p *verdictProbe) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	first := ""
	if len(data.Batch.QueuedQueries) > 0 {
		first = data.Batch.QueuedQueries[0].SQL
	}
	return p.start(p.windowStatements.TraceBatchStart(ctx, conn, data), fmt.Sprintf("batch(%d)", len(data.Batch.QueuedQueries)), first)
}

func (p *verdictProbe) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.windowStatements.TraceBatchEnd(ctx, conn, data)
	p.end(ctx)
}

func (p *verdictProbe) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return p.start(ctx, "prepare", data.SQL)
}

func (p *verdictProbe) TracePrepareEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TracePrepareEndData) {
	p.end(ctx)
}

func (p *verdictProbe) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return p.start(ctx, "acquire", "pool acquire")
}

func (p *verdictProbe) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireEndData) {
	p.end(ctx)
}
