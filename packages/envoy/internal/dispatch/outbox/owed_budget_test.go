package outbox

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func BenchmarkTheMixedBacklogWithinItsProductionBudget(b *testing.B) {
	requireBacklogInputs(b)
	for _, arm := range countBenchmarkArms {
		b.Run(fmt.Sprintf("marked=%v,path=%s", arm.marked, arm.path), func(b *testing.B) {
			base := storetest.Open(b)
			seedMixedCountBacklog(b, base, arm.marked)
			reportCountPlans(b, base)
			holders := make(map[string]string, 1000)
			for n := range 1000 {
				holders[fmt.Sprintf("reader-%d", n+1)] = fmt.Sprintf("holder-%d", n+1)
			}
			_, buckets := farHolders(b, *backlogNATSRTT, holders)
			trace := &countSnapshotTrace{}
			database := benchmarkCountPool(b, base, arm.connections, trace)
			var dependents atomic.Int64
			deps := Deps{
				Store: database, RoleClaims: buckets, Sessions: buckets,
				TaskPlanDependents: checkedPlanDependents(b, &dependents),
			}
			want := map[string]int64{sendOwnerTopic: 100000, sendRoleForward: 90000, sendIntent: 79000, sendTaskDependency: 1000}
			var slowest time.Duration
			for b.Loop() {
				trace.mu.Lock()
				trace.imports = nil
				trace.mu.Unlock()
				dependents.Store(0)
				trace.peak.Store(0)
				var kinds map[string]unsentKind
				budget := owedReadBudget
				if arm.path == "cold" {
					budget = ampleBudget
				}
				began := time.Now()
				err := readOwed(b.Context(), deps, budget, func(ctx context.Context, reader *owedReader) error {
					var err error
					kinds, err = reader.kinds(ctx)
					return err
				})
				elapsed := time.Since(began)
				if err != nil {
					b.Fatalf("%s complete count failed its %s budget: %v", arm.path, budget, err)
				}
				requireCountImports(b, trace, arm.imports)
				if dependents.Load() != 1000 || trace.held.Load() != 0 || trace.peak.Load() > 4 {
					b.Fatalf("%s path plans=%d held=%d peak=%d", arm.path, dependents.Load(), trace.held.Load(), trace.peak.Load())
				}
				got := map[string]int64{}
				for name, kind := range kinds {
					got[name] = kind.count
				}
				if !maps.Equal(got, want) {
					b.Fatalf("production-budget read counted %v, want %v", got, want)
				}
				slowest = max(slowest, elapsed)
				b.Logf("path=%s imports=%d complete_count=%s within_two_seconds=%t", arm.path, arm.imports, elapsed, elapsed <= owedReadBudget)
			}
			b.ReportMetric(slowest.Seconds(), "complete_count_seconds")
		})
	}
}

func BenchmarkTheParallelBacklogPagesPeakMemory(b *testing.B) {
	if *backlogBodyBytes <= 0 || *backlogMaxBodyBytes <= 0 || *backlogNonbodyBytes <= 0 {
		b.Fatal("give production body, maximum-body and retained nonbody bytes for the heap fixture")
	}
	for _, maxBodies := range []int{0, 1, 10} {
		b.Run(fmt.Sprintf("max_bodies_per_worker=%d", maxBodies), func(b *testing.B) {
			base := storetest.Open(b)
			for _, query := range []string{
				`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
				`insert into issues (key, project_key, number, title, route, created_by, rank, last_seq)
				 select 'TT-' || n, 'TT', n, 'Memory issue ' || n, 'role:reader-' || n,
				        '{"kind":"user","id":"alice"}', 'U', 100 from generate_series(1, 40) n`,
				fmt.Sprintf(`insert into events (issue_key, seq, type, actor, payload, notify)
				 select 'TT-' || ((n - 1) %% 40 + 1), (n - 1) / 40 + 1, 'issue.updated',
				        '{"kind":"session","id":"writer"}'::jsonb,
				        jsonb_build_object('id', md5(n::text)::uuid, 'changed', jsonb_build_array('status'),
				          'description', repeat('m', %d), 'references', jsonb_build_array('dispatch://TT-1', 'dispatch://TT-2'),
				          'body', repeat('界', case when (n - 1) %% %d < %d then %d else %d end / 3)),
				        true from generate_series(1, %d) n`,
					*backlogNonbodyBytes, owedReadPage, maxBodies, *backlogMaxBodyBytes, *backlogBodyBytes, owedReadPage*owedCountWorkers),
				`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
				 select 'plan', 'memory-' || n || '-' || generation, 'plan', 'project', 'live',
				        jsonb_build_object('issue', 'TT-' || n, 'generation', generation, 'source', 'default',
				          'tasks', jsonb_build_array(jsonb_build_object('id', 'work', 'role', 'implementer',
				            'qualified_needs', jsonb_build_array(jsonb_build_object('reference', 'dispatch://TT-' || (n % 40 + 1),
				              'issue', 'TT-' || (n % 40 + 1)))))), now(), '{"kind":"user","id":"alice"}', 0
				 from generate_series(1, 40) n, generate_series(1, 2) generation`,
				`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				 select kind, id, 'part_of', 'issue', attributes ->> 'issue', made_at, made_by, 0 from workflow_nodes`,
				`analyze events, issues, workflow_nodes, workflow_tuples`,
			} {
				if _, err := base.Pool.Exec(b.Context(), query); err != nil {
					b.Fatal(err)
				}
			}
			trace := &countSnapshotTrace{}
			database := storetest.Reopened(b, base, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = owedCountWorkers, 0, 0
				config.ConnConfig.Tracer = trace
			})
			var held []*pgxpool.Conn
			b.Cleanup(func() {
				for _, connection := range held {
					connection.Release()
				}
			})
			for range owedCountWorkers {
				connection, err := database.Pool.Acquire(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				held = append(held, connection)
			}
			for _, connection := range held {
				connection.Release()
			}
			held = nil
			trace.peak.Store(0)
			deps := withHeldRoles(countDeps(b, database))
			deps.TaskPlanDependents = workflowstore.DependentTaskPlanIssueKeysOfSources
			var peakLive, totalAlloc uint64
			for b.Loop() {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				var peak atomic.Uint64
				peak.Store(before.HeapAlloc)
				stop := make(chan struct{})
				var sampler sync.WaitGroup
				sampler.Go(func() {
					ticker := time.NewTicker(time.Millisecond)
					defer ticker.Stop()
					var sample runtime.MemStats
					for {
						select {
						case <-stop:
							return
						case <-ticker.C:
							runtime.ReadMemStats(&sample)
							for held := peak.Load(); sample.HeapAlloc > held; held = peak.Load() {
								if peak.CompareAndSwap(held, sample.HeapAlloc) {
									break
								}
							}
						}
					}
				})
				var kinds map[string]unsentKind
				err := readOwed(b.Context(), deps, ampleBudget, func(ctx context.Context, reader *owedReader) error {
					var err error
					kinds, err = reader.kinds(ctx)
					return err
				})
				close(stop)
				sampler.Wait()
				runtime.ReadMemStats(&after)
				if err != nil {
					b.Fatal(err)
				}
				got := map[string]int64{}
				for name, kind := range kinds {
					got[name] = kind.count
				}
				want := map[string]int64{sendOwnerTopic: 4000, sendRoleForward: 4000, sendTaskDependency: 4000}
				if !maps.Equal(got, want) || trace.held.Load() != 0 || trace.peak.Load() != owedCountWorkers {
					b.Fatalf("parallel memory read counted %v with held=%d peak=%d, want %v with none held and four peak", got, trace.held.Load(), trace.peak.Load(), want)
				}
				trace.mu.Lock()
				imports := len(trace.imports)
				trace.imports = nil
				trace.mu.Unlock()
				if imports != owedCountWorkers-1 {
					b.Fatalf("memory read imported %d snapshots, want three parallel readers", imports)
				}
				if live := max(peak.Load(), after.HeapAlloc); live > before.HeapAlloc {
					peakLive = max(peakLive, live-before.HeapAlloc)
				}
				totalAlloc = max(totalAlloc, after.TotalAlloc-before.TotalAlloc)
			}
			b.ReportMetric(float64(peakLive)/(1<<20), "peak_heap_MiB")
			b.ReportMetric(float64(totalAlloc)/(1<<20), "alloc_MiB")
			b.Logf("workers=%d page=%d roles=40 plans=80 nonbody_bytes=%d max_bodies_per_worker=%d peak_heap_MiB=%.2f alloc_MiB=%.2f; n01 is the retained-body control",
				owedCountWorkers, owedReadPage, *backlogNonbodyBytes, maxBodies, float64(peakLive)/(1<<20), float64(totalAlloc)/(1<<20))
		})
	}
}
