package outbox

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"runtime/pprof"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/roleresolution"
)

var backlogDiagnosticDir = flag.String("backlog-diagnostic-dir", "", "absolute private output directory for mixed-backlog profiles and phase records")

type backlogDiagnosticSpan struct {
	phase      string
	began, end time.Time
	failed     bool
}

type backlogDiagnosticTrace struct {
	active atomic.Bool
	mu     sync.Mutex
	spans  []backlogDiagnosticSpan
}

func (t *backlogDiagnosticTrace) add(phase string, began time.Time, err error) {
	if !t.active.Load() {
		return
	}
	end := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	t.spans = append(t.spans, backlogDiagnosticSpan{phase: phase, began: began, end: end, failed: err != nil})
}

type backlogDiagnosticQuery struct {
	began time.Time
	phase string
}

type backlogDiagnosticQueryKey struct{}

func (t *backlogDiagnosticTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !t.active.Load() {
		return ctx
	}
	query := backlogDiagnosticQuery{began: time.Now(), phase: backlogDiagnosticSQLPhase(data.SQL)}
	return context.WithValue(ctx, backlogDiagnosticQueryKey{}, query)
}

func (t *backlogDiagnosticTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if query, ok := ctx.Value(backlogDiagnosticQueryKey{}).(backlogDiagnosticQuery); ok {
		t.add(query.phase, query.began, data.Err)
	}
}

func backlogDiagnosticSQLPhase(query string) string {
	query = strings.ToLower(strings.TrimSpace(query))
	switch {
	case strings.HasPrefix(query, "set transaction snapshot "):
		return "sql.snapshot_import"
	case strings.HasPrefix(query, "fetch forward"):
		return "sql.fetch_scan"
	case strings.HasPrefix(query, "declare "):
		return "sql.declare"
	case strings.Contains(query, "from sources s join workflow_nodes n on"), strings.Contains(query, "select t.to_id, n.id, n.attributes, n.made_at"):
		return "sql.selected_plan_dependents"
	case strings.Contains(query, "with recursive ancestry"):
		return "sql.dependency_targets"
	case strings.Contains(query, "from comment_deliveries"):
		return "sql.mention_attempts"
	case strings.Contains(query, "from delivery_intents") && strings.Contains(query, "count(distinct"):
		return "sql.pending_counts"
	case strings.Contains(query, "from delivery_intents"):
		return "sql.event_intents"
	case strings.HasPrefix(query, "begin"), strings.HasPrefix(query, "set local"), query == "rollback":
		return "sql.transaction"
	default:
		return "sql.other_lookup"
	}
}

type backlogDiagnosticClaims struct {
	roleresolution.ClaimStore
	trace *backlogDiagnosticTrace
}

func (c backlogDiagnosticClaims) RoleClaim(ctx context.Context, role string) (roleresolution.RoleClaim, error) {
	began := time.Now()
	claim, err := c.ClaimStore.RoleClaim(ctx, role)
	c.trace.add("kv.role_claim", began, err)
	return claim, err
}

type backlogDiagnosticSessions struct {
	roleresolution.SessionLookup
	trace *backlogDiagnosticTrace
}

func (s backlogDiagnosticSessions) Holder(ctx context.Context, id string) (roleresolution.SessionEntry, error) {
	began := time.Now()
	entry, err := s.SessionLookup.Holder(ctx, id)
	s.trace.add("kv.session", began, err)
	return entry, err
}

type backlogDiagnosticPhase struct {
	Calls       int     `json:"calls"`
	Errors      int     `json:"errors"`
	CallSeconds float64 `json:"call_seconds"`
	WallSeconds float64 `json:"wall_seconds"`
}

func backlogDiagnosticUnion(spans []backlogDiagnosticSpan) time.Duration {
	if len(spans) == 0 {
		return 0
	}
	slices.SortFunc(spans, func(a, b backlogDiagnosticSpan) int { return a.began.Compare(b.began) })
	began, end := spans[0].began, spans[0].end
	var total time.Duration
	for _, span := range spans[1:] {
		if span.began.After(end) {
			total += end.Sub(began)
			began, end = span.began, span.end
		} else if span.end.After(end) {
			end = span.end
		}
	}
	return total + end.Sub(began)
}

func (t *backlogDiagnosticTrace) result() (map[string]backlogDiagnosticPhase, time.Duration) {
	t.mu.Lock()
	spans := slices.Clone(t.spans)
	t.mu.Unlock()
	groups := map[string][]backlogDiagnosticSpan{}
	for _, span := range spans {
		switch {
		case strings.HasPrefix(span.phase, "sql."):
			groups["sql.all"] = append(groups["sql.all"], span)
		case strings.HasPrefix(span.phase, "kv."):
			groups["kv.all"] = append(groups["kv.all"], span)
		}
		groups[span.phase] = append(groups[span.phase], span)
	}
	phases := map[string]backlogDiagnosticPhase{}
	for name, group := range groups {
		phase := backlogDiagnosticPhase{Calls: len(group), WallSeconds: backlogDiagnosticUnion(group).Seconds()}
		for _, span := range group {
			phase.CallSeconds += span.end.Sub(span.began).Seconds()
			if span.failed {
				phase.Errors++
			}
		}
		phases[name] = phase
	}
	return phases, backlogDiagnosticUnion(spans)
}

func backlogDiagnosticFile(b *testing.B, path string) *os.File {
	b.Helper()
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = file.Close() })
	return file
}

func backlogDiagnosticAllocations(b *testing.B, path string) {
	b.Helper()
	runtime.GC()
	runtime.GC()
	file := backlogDiagnosticFile(b, path)
	if err := pprof.Lookup("allocs").WriteTo(file, 0); err != nil {
		b.Fatal(err)
	}
	if err := file.Close(); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkTheBacklogDiagnosticOf100000MixedEvents(b *testing.B) {
	requireBacklogInputs(b)
	if !filepath.IsAbs(*backlogDiagnosticDir) || runtime.MemProfileRate <= 0 {
		b.Fatal("give an absolute -backlog-diagnostic-dir and enable allocation sampling with -memprofilerate")
	}
	for _, arm := range countBenchmarkArms {
		b.Run(fmt.Sprintf("marked=%v,path=%s", arm.marked, arm.path), func(b *testing.B) {
			marked := arm.marked
			b.StopTimer()
			if b.N != 1 {
				b.Fatal("diagnostic runs exactly one read per arm; use -benchtime=1x -count=1")
			}
			dir := filepath.Join(*backlogDiagnosticDir, fmt.Sprintf("marked-%v-%s", marked, arm.path))
			if err := os.Mkdir(dir, 0o700); err != nil {
				b.Fatal(err)
			}
			const issues, each = 1000, 100
			database := storetest.Open(b)
			seedMixedCountBacklog(b, database, marked)
			reportCountPlans(b, database)
			holders := make(map[string]string, issues)
			for n := range issues {
				holders[fmt.Sprintf("reader-%d", n+1)] = fmt.Sprintf("holder-%d", n+1)
			}
			_, buckets := farHolders(b, *backlogNATSRTT, holders)
			trace := &backlogDiagnosticTrace{}
			database = farStore(b, database, *backlogPostgresRTT)
			database = storetest.Reopened(b, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 51, 0, 0
				if prior := config.ConnConfig.Tracer; prior != nil {
					config.ConnConfig.Tracer = multitracer.New(prior, trace)
				} else {
					config.ConnConfig.Tracer = trace
				}
			})
			warmCountConnections(b, database.Pool, arm.connections)
			var dependents atomic.Int64
			deps := Deps{
				Store: database, RoleClaims: backlogDiagnosticClaims{ClaimStore: buckets, trace: trace},
				Sessions: backlogDiagnosticSessions{SessionLookup: buckets, trace: trace},
				TaskPlanDependents: func(ctx context.Context, q store.Queryer, sources []string) (map[string][]string, error) {
					began := time.Now()
					issues, err := checkedPlanDependents(b, &dependents)(ctx, q, sources)
					trace.add("callback.selected_plan_dependents", began, err)
					return issues, err
				},
			}
			want := map[string]int64{
				sendOwnerTopic: 100000, sendRoleForward: 90000,
				sendIntent: 79000, sendTaskDependency: 1000,
			}
			backlogDiagnosticAllocations(b, filepath.Join(dir, "allocs-before.pprof"))
			cpu := backlogDiagnosticFile(b, filepath.Join(dir, "cpu.pprof"))
			if err := pprof.StartCPUProfile(cpu); err != nil {
				b.Fatal(err)
			}
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			poolBefore := database.Pool.Stat()
			b.StartTimer()
			began := time.Now()
			trace.active.Store(true)
			var kinds map[string]unsentKind
			err := readOwed(b.Context(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
				var err error
				kinds, err = reader.kinds(ctx)
				return err
			})
			trace.active.Store(false)
			elapsed := time.Since(began)
			b.StopTimer()
			runtime.ReadMemStats(&after)
			poolAfter := database.Pool.Stat()
			pprof.StopCPUProfile()
			if closeErr := cpu.Close(); closeErr != nil {
				b.Fatal(closeErr)
			}
			if err != nil {
				b.Fatalf("the unchanged authoritative read failed: %v", err)
			}
			got := map[string]int64{}
			for kind, count := range kinds {
				got[kind] = count.count
			}
			if !maps.Equal(got, want) {
				b.Fatalf("the read counted %v, want %v", got, want)
			}
			backlogDiagnosticAllocations(b, filepath.Join(dir, "allocs-after.pprof"))
			phases, instrumented := trace.result()
			if phases["sql.snapshot_import"].Calls != arm.imports || phases["sql.selected_plan_dependents"].Calls == 0 || dependents.Load() != 1000 {
				b.Fatalf("%s diagnostic imports=%d dependents=%d phases=%+v", arm.path, phases["sql.snapshot_import"].Calls, dependents.Load(), phases)
			}
			if phases["sql.fetch_scan"].Calls == 0 || phases["kv.role_claim"].Calls == 0 ||
				phases["kv.session"].Calls == 0 || phases["callback.selected_plan_dependents"].Calls == 0 {
				b.Fatalf("diagnostic missed a required seam: %+v", phases)
			}
			record := map[string]any{
				"schema": 2, "marked": marked, "path": arm.path, "snapshot_imports": phases["sql.snapshot_import"].Calls, "events": issues * each, "counts": got,
				"elapsed_seconds": elapsed.Seconds(), "instrumented_wall_seconds": instrumented.Seconds(),
				"unattributed_wall_seconds": max(0, elapsed-instrumented).Seconds(), "phases": phases,
				"body_bytes": *backlogBodyBytes, "postgres_rtt_seconds": backlogPostgresRTT.Seconds(),
				"role_claim_rtt_seconds": backlogNATSRTT.Seconds(), "role_claim_provenance": *backlogNATSProvenance,
				"mem_profile_rate": runtime.MemProfileRate, "gomaxprocs": runtime.GOMAXPROCS(0),
				"allocated_bytes": after.TotalAlloc - before.TotalAlloc, "allocations": after.Mallocs - before.Mallocs,
				"gc_cycles": after.NumGC - before.NumGC, "gc_pause_seconds": float64(after.PauseTotalNs-before.PauseTotalNs) / float64(time.Second),
				"pool_acquire_count":        poolAfter.AcquireCount() - poolBefore.AcquireCount(),
				"pool_acquire_call_seconds": (poolAfter.AcquireDuration() - poolBefore.AcquireDuration()).Seconds(),
				"pool_empty_acquires":       poolAfter.EmptyAcquireCount() - poolBefore.EmptyAcquireCount(),
				"pool_new_connections":      poolAfter.NewConnsCount() - poolBefore.NewConnsCount(),
			}
			file := backlogDiagnosticFile(b, filepath.Join(dir, "diagnostic.json"))
			if err := json.NewEncoder(file).Encode(record); err != nil {
				b.Fatal(err)
			}
			if err := file.Close(); err != nil {
				b.Fatal(err)
			}
			encoded, err := json.Marshal(record)
			if err != nil {
				b.Fatal(err)
			}
			b.Logf("backlog_diagnostic=%s", encoded)
			b.ReportMetric(elapsed.Seconds(), "read_seconds")
		})
	}
}
