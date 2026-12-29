package outbox

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func benchmarkAPIHandler(b *testing.B, database *store.Store) http.Handler {
	b.Helper()
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	b.Cleanup(func() { _ = documents.Shutdown(context.Background()) })
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		b.Fatal(err)
	}
	people := peoplestore.NewPgPeopleStore(database.Pool, auth.SingleSigningKey("signing-key"), nil)
	tokenFile := filepath.Join(b.TempDir(), "envoy-account-token")
	if err := os.WriteFile(tokenFile, []byte("dispatch-test-account-token\n"), 0o600); err != nil {
		b.Fatal(err)
	}
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store: database, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
		EnvoyURL: "http://127.0.0.1:1", EnvoyAccountTokenFile: tokenFile,
	})
	if err != nil {
		b.Fatal(err)
	}
	mux := http.NewServeMux()
	background := api.Register(mux, b.Context(), apiDeps)
	b.Cleanup(background.Wait)
	return mux
}

func BenchmarkTheBacklogRepeatedMissesUnderRequestLoad(b *testing.B) {
	if *backlogPoolSize <= 0 || *backlogRequestWorkers <= 0 {
		b.Fatal("give -backlog-pool-size and -backlog-request-workers from the target deployment")
	}
	const misses = 20
	for _, arm := range []string{"without_reader", "hung_role_miss", "sql_timeout_miss"} {
		b.Run(arm, func(b *testing.B) {
			base := storetest.Open(b)
			if _, err := base.Pool.Exec(b.Context(), `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
				b.Fatal(err)
			}
			if _, err := base.Pool.Exec(b.Context(), `insert into issues (key, project_key, number, title, route, created_by, rank)
				values ('TT-1', 'TT', 1, 'Load', 'role:reviewer', '{"kind":"user","id":"alice"}', 'U')`); err != nil {
				b.Fatal(err)
			}
			if _, err := base.Pool.Exec(b.Context(), `insert into issues (key, project_key, number, title, created_by, rank)
				select 'TT-' || n, 'TT', n, 'Request', '{"kind":"user","id":"alice"}', 'U'
				from generate_series(2, $1::int + 1) n`, *backlogRequestWorkers); err != nil {
				b.Fatal(err)
			}
			if _, err := base.Pool.Exec(b.Context(), `insert into events (issue_key, seq, type, actor, payload, notify)
				values ('TT-1', 1, 'child.status', '{"kind":"session","id":"ses_writer"}', '{"key":"TT-child","status":"done"}', true)`); err != nil {
				b.Fatal(err)
			}
			if _, err := base.Pool.Exec(b.Context(), `update issues set last_seq = 1 where key = 'TT-1'`); err != nil {
				b.Fatal(err)
			}
			database := storetest.Reopened(b, base, func(config *pgxpool.Config) {
				config.MaxConns = int32(*backlogPoolSize)
				config.MinConns = 0
			})
			handler := benchmarkAPIHandler(b, database)
			warm := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, "/api/v1/issues/TT-1", nil)
			req.Header.Set("X-Dispatch-User", "alice")
			handler.ServeHTTP(warm, req)
			if warm.Code != http.StatusOK {
				b.Fatalf("control request returned %d: %s", warm.Code, warm.Body.String())
			}

			unlock := func() {}
			if arm == "sql_timeout_miss" {
				lockTx, err := base.Pool.Begin(b.Context())
				if err != nil {
					b.Fatal(err)
				}
				if _, err := lockTx.Exec(b.Context(), `lock table event_recipients in access exclusive mode`); err != nil {
					b.Fatal(err)
				}
				unlock = sync.OnceFunc(func() { _ = lockTx.Rollback(context.Background()) })
				b.Cleanup(unlock)
			}

			before := database.Pool.Stat()
			beganLoad := time.Now()
			beforeNew, beforeWait, beforeEmpty := before.NewConnsCount(), before.AcquireDuration(), before.EmptyAcquireCount()
			stopLoad := make(chan struct{})
			var workers sync.WaitGroup
			var latMu sync.Mutex
			var latencies []time.Duration
			var reqErrors atomic.Int64
			for workerID := range *backlogRequestWorkers {
				workers.Go(func() {
					var own []time.Duration
					for {
						select {
						case <-stopLoad:
							latMu.Lock()
							latencies = append(latencies, own...)
							latMu.Unlock()
							return
						default:
							began := time.Now()
							recorder := httptest.NewRecorder()
							request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/issues/TT-%d", workerID+2), nil)
							request.Header.Set("X-Dispatch-User", "alice")
							handler.ServeHTTP(recorder, request)
							if recorder.Code != http.StatusOK {
								reqErrors.Add(1)
							}
							own = append(own, time.Since(began))
						}
					}
				})
			}

			deps := withHeldRoles(Deps{Store: database})
			if arm == "hung_role_miss" {
				deps.RoleClaims = silentRoleClaims{}
			}
			read, registry := servedBacklog(owedReadBudget)
			for attempt := range misses {
				beganRead := time.Now()
				if arm != "without_reader" {
					read.readAt(b.Context(), deps, read.clock.Now())
					if count := metricValue(b, registry, UnsentReadFailuresMetric); count != float64(attempt+1) || len(read.samples()) != 0 {
						close(stopLoad)
						unlock()
						workers.Wait()
						b.Fatalf("read %d has %v failures and %d sample groups, want a failed complete-sample read", attempt+1, count, len(read.samples()))
					}
				}
				time.Sleep(max(0, oldestUnsentReadEvery-time.Since(beganRead)))
			}
			close(stopLoad)
			unlock()
			workers.Wait()
			elapsedLoad := time.Since(beganLoad)
			if reqErrors.Load() != 0 {
				b.Fatalf("%d HTTP requests failed during %s", reqErrors.Load(), arm)
			}
			after := database.Pool.Stat()
			slices.Sort(latencies)
			p50, p95, p99 := percentile(latencies, 50), percentile(latencies, 95), percentile(latencies, 99)
			b.ReportMetric(float64(after.NewConnsCount()-beforeNew), "new_conns")
			b.ReportMetric(float64((after.AcquireDuration()-beforeWait).Microseconds())/1000, "acquire_wait_ms")
			b.ReportMetric(float64(after.EmptyAcquireCount()-beforeEmpty), "empty_acquires")
			b.ReportMetric(float64(p50.Microseconds())/1000, "req_p50_ms")
			b.ReportMetric(float64(p95.Microseconds())/1000, "req_p95_ms")
			b.ReportMetric(float64(p99.Microseconds())/1000, "req_p99_ms")
			b.ReportMetric(elapsedLoad.Seconds(), "load_seconds")
			b.ReportMetric(float64(len(latencies))/elapsedLoad.Seconds(), "requests_per_second")
			b.Logf("arm=%s pool=%d workers=%d requests=%d new_conns=%d empty_acquires=%d acquire_wait=%s p50=%s p95=%s p99=%s",
				arm, *backlogPoolSize, *backlogRequestWorkers, len(latencies),
				after.NewConnsCount()-beforeNew, after.EmptyAcquireCount()-beforeEmpty, after.AcquireDuration()-beforeWait, p50, p95, p99)
		})
	}
}

func percentile(sorted []time.Duration, p int) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	index := (len(sorted)*p + 99) / 100
	if index > 0 {
		index--
	}
	return sorted[min(index, len(sorted)-1)]
}

func BenchmarkTheBacklogPagePeakMemory(b *testing.B) {
	if *backlogBodyBytes <= 0 || *backlogMaxBodyBytes <= 0 {
		b.Fatal("give -backlog-body-bytes and -backlog-max-body-bytes from production")
	}
	for _, maxBodies := range []int{0, 1, 10} {
		b.Run(fmt.Sprintf("max_bodies=%d", maxBodies), func(b *testing.B) {
			database := storetest.Open(b)
			tx, err := database.Pool.Begin(b.Context())
			if err != nil {
				b.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			for _, statement := range []string{
				`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
				`insert into issues (key, project_key, number, title, route, created_by, rank, last_seq)
				 select 'TT-' || n, 'TT', n, 'Memory', 'role:reader-' || n, '{"kind":"user","id":"alice"}', 'U', 25
				 from generate_series(1, 40) n`,
				`set local session_replication_role = replica`,
				fmt.Sprintf(`with p95 as materialized (select repeat('a', %d) as body),
				                  big as materialized (select repeat('b', %d) as body)
				 insert into events (issue_key, seq, type, actor, payload, notify)
				 select 'TT-' || ((ordinal - 1) %% 40 + 1), (ordinal - 1) / 40 + 1, 'comment.created',
				        '{"kind":"user","id":"alice"}'::jsonb,
				        jsonb_build_object('id', md5('mem-' || ordinal)::uuid,
				            'issue_key', 'TT-' || ((ordinal - 1) %% 40 + 1),
				            'author', '{"kind":"user","id":"alice"}'::jsonb,
				            'body', case when ordinal <= %d then (select body from big) else (select body from p95) end),
				        true
				 from generate_series(1, %d) ordinal`, *backlogBodyBytes, *backlogMaxBodyBytes, maxBodies, owedReadPage),
				`insert into event_recipients_written (event_id) select id from events`,
				`insert into event_recipients (event_id, addressee_kind, addressee, reason, place, person_words, at_commit, event_at)
				 select e.id, 'role', substring(i.route from 6), 'route', 1, true, true, e.created_at
				 from events e join issues i on i.key = e.issue_key`,
			} {
				if _, err := tx.Exec(b.Context(), statement); err != nil {
					b.Fatal(err)
				}
			}
			if err := tx.Commit(b.Context()); err != nil {
				b.Fatal(err)
			}
			deps := withHeldRoles(Deps{Store: database})
			var peakLive, totalAlloc uint64
			for b.Loop() {
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				stop := make(chan struct{})
				var peak atomic.Uint64
				peak.Store(before.HeapAlloc)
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
							for {
								current := peak.Load()
								if sample.HeapAlloc <= current || peak.CompareAndSwap(current, sample.HeapAlloc) {
									break
								}
							}
						}
					}
				})
				got := unsentCounts(b, deps)
				close(stop)
				sampler.Wait()
				runtime.ReadMemStats(&after)
				if got[sendOwnerTopic] != owedReadPage || got[sendRoleForward] != owedReadPage {
					b.Fatalf("page memory run counted %v, want %d owner and role copies", got, owedReadPage)
				}
				if delta := max(peak.Load(), after.HeapAlloc); delta > before.HeapAlloc {
					peakLive = max(peakLive, delta-before.HeapAlloc)
				}
				totalAlloc = max(totalAlloc, after.TotalAlloc-before.TotalAlloc)
			}
			b.ReportMetric(float64(peakLive)/(1<<20), "peak_heap_MiB")
			b.ReportMetric(float64(totalAlloc)/(1<<20), "alloc_MiB")
			b.Logf("page=%d p95_bytes=%d max_bytes=%d max_bodies=%d peak_heap_MiB=%.2f alloc_MiB=%.2f",
				owedReadPage, *backlogBodyBytes, *backlogMaxBodyBytes, maxBodies, float64(peakLive)/(1<<20), float64(totalAlloc)/(1<<20))
		})
	}
}
