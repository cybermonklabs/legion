//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const ruleProfileRound = 19

type ruleProfile struct {
	active atomic.Pointer[ruleWriteSample]
	pool   *pgxpool.Pool
	watch  *store.Store
}

type ruleWriteSample struct {
	mu         sync.Mutex
	Method     string
	Path       string
	Wall       time.Duration
	Statements []ruleStatement
	Functions  map[string]ruleFunctionTime
}

type ruleStatement struct {
	PID   uint32
	SQL   string
	Phase string
	Began time.Duration
	Ended time.Duration
	Batch bool
}

type ruleFunctionTime struct {
	Calls   int64
	SelfMS  float64
	TotalMS float64
	Trigger bool
}

type ruleTraceSpan struct {
	write   *ruleWriteSample
	start   time.Time
	phase   string
	sql     string
	pending int
}

type ruleTraceKey struct{}

var ruleProfileEpoch = time.Now()

func newProfiledRuleRig(t *testing.T) (testserver.RuleRig, *ruleProfile) {
	t.Helper()
	probe := &ruleProfile{watch: storetest.Open(t)}
	database, pool := storetest.ReopenedWithPool(t, probe.watch, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = probe
		config.ConnConfig.RuntimeParams["track_functions"] = "pl"
	})
	probe.pool = pool
	options := testserver.TestServerOptions{Store: database, DocumentClock: clocktest.Held()}
	options.LeavesOwedSettlements = true
	options.ParentStatusRuleProjects = []string{apitest.RuleProject}
	handler, database, deps := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, apitest.RuleProject)
	apitest.CreateTestProject(t, handler, ruleUnlistedProject)
	var settings string
	if err := database.Pool.QueryRow(t.Context(), `select concat_ws(',', current_setting('synchronous_commit'), current_setting('fsync'), current_setting('full_page_writes'), current_setting('jit'), current_setting('plan_cache_mode'), current_setting('track_functions'))`).Scan(&settings); err != nil {
		t.Fatal(err)
	}
	t.Logf("RULE_SETUP_SETTINGS synchronous_commit,fsync,full_page_writes,jit,plan_cache_mode,track_functions=%s", settings)
	return testserver.RuleRig{Handler: handler, Database: database, Deps: deps}, probe
}

func (p *ruleProfile) trace(ctx context.Context, sql string, pending int) context.Context {
	if sample := p.active.Load(); sample != nil {
		phase := "other"
		pcs := make([]uintptr, 40)
		frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs)])
		for {
			frame, more := frames.Next()
			switch {
			case strings.Contains(frame.Function, "/docs.") && strings.Contains(strings.ToLower(frame.Function), "settl"):
				phase = "settlement"
			case strings.Contains(frame.Function, "NearCopy"):
				phase = "near-copy"
			case strings.Contains(frame.Function, "RelatedCheck"):
				phase = "related-check"
			}
			if phase != "other" || !more {
				break
			}
		}
		return context.WithValue(ctx, ruleTraceKey{}, &ruleTraceSpan{
			write: sample, start: time.Now(), phase: phase, sql: sql, pending: pending,
		})
	}
	return ctx
}

func recordRuleStatement(span *ruleTraceSpan, conn *pgx.Conn, sql string, batch bool) {
	end := time.Now()
	span.write.mu.Lock()
	defer span.write.mu.Unlock()
	span.write.Statements = append(span.write.Statements, ruleStatement{
		PID: conn.PgConn().PID(), SQL: strings.Join(strings.Fields(sql), " "), Phase: span.phase,
		Began: span.start.Sub(ruleProfileEpoch), Ended: end.Sub(ruleProfileEpoch), Batch: batch,
	})
	span.start = end
}

func (p *ruleProfile) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return p.trace(ctx, data.SQL, 0)
}

func (*ruleProfile) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	if span, ok := ctx.Value(ruleTraceKey{}).(*ruleTraceSpan); ok {
		recordRuleStatement(span, conn, span.sql, false)
	}
}

func (p *ruleProfile) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	return p.trace(ctx, "", len(data.Batch.QueuedQueries))
}

func (*ruleProfile) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if span, ok := ctx.Value(ruleTraceKey{}).(*ruleTraceSpan); ok {
		recordRuleStatement(span, conn, data.SQL, true)
		span.pending--
	}
}

func (*ruleProfile) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	if span, ok := ctx.Value(ruleTraceKey{}).(*ruleTraceSpan); ok {
		recordRuleStatement(span, conn, "BATCH END", true)
		if span.pending != 0 {
			recordRuleStatement(span, conn, "MISSING BATCH STATEMENTS", true)
		}
	}
}

func (p *ruleProfile) functions(t *testing.T) map[string]ruleFunctionTime {
	t.Helper()
	rows, err := p.watch.Pool.Query(t.Context(), `select f.schemaname || '.' || f.funcname || '(' || pg_get_function_identity_arguments(p.oid) || ')', f.calls, f.self_time, f.total_time, p.prorettype = 'trigger'::regtype from pg_stat_user_functions f join pg_proc p on p.oid = f.funcid`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	functions := make(map[string]ruleFunctionTime)
	for rows.Next() {
		var name string
		var stats ruleFunctionTime
		if err := rows.Scan(&name, &stats.Calls, &stats.SelfMS, &stats.TotalMS, &stats.Trigger); err != nil {
			t.Fatal(err)
		}
		functions[name] = stats
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return functions
}

func (p *ruleProfile) flush(t *testing.T, wanted map[uint32]bool) {
	t.Helper()
	for _, conn := range p.pool.AcquireAllIdle(t.Context()) {
		pid := conn.Conn().PgConn().PID()
		_, err := conn.Exec(t.Context(), "select pg_stat_force_next_flush()")
		conn.Release()
		if err != nil {
			t.Fatalf("flush PostgreSQL backend %d: %v", pid, err)
		}
		delete(wanted, pid)
	}
	if len(wanted) != 0 {
		t.Fatalf("missing statement-statistics backends: %v", wanted)
	}
}

func (p *ruleProfile) observe(t *testing.T, handler http.Handler) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.flush(t, nil)
		before := p.functions(t)
		sample := &ruleWriteSample{Method: r.Method, Path: r.URL.Path}
		began := time.Now()
		p.active.Store(sample)
		handler.ServeHTTP(w, r)
		p.active.Store(nil)
		sample.Wall = time.Since(began)
		sample.mu.Lock()
		defer sample.mu.Unlock()
		pids := make(map[uint32]bool)
		commits := 0
		for _, row := range sample.Statements {
			pids[row.PID] = true
			if strings.EqualFold(row.SQL, "commit") {
				commits++
			}
			if row.SQL == "MISSING BATCH STATEMENTS" {
				t.Fatalf("%s %s lost SQL batch statements", r.Method, r.URL.Path)
			}
		}
		if len(pids) == 0 || commits == 0 {
			t.Fatalf("%s %s observed %d SQL statements and %d commits", r.Method, r.URL.Path, len(sample.Statements), commits)
		}
		p.flush(t, pids)
		sample.Functions = p.functions(t)
		triggerCalls := int64(0)
		for name, stats := range sample.Functions {
			old := before[name]
			stats.Calls -= old.Calls
			stats.SelfMS -= old.SelfMS
			stats.TotalMS -= old.TotalMS
			if stats.Calls == 0 {
				delete(sample.Functions, name)
				continue
			}
			if stats.Trigger {
				triggerCalls += stats.Calls
			}
			sample.Functions[name] = stats
		}
		if triggerCalls == 0 {
			t.Fatalf("%s %s reported no PostgreSQL trigger calls", r.Method, r.URL.Path)
		}
		result, err := json.Marshal(sample)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("RULE_SETUP_WRITE %s", result)
	})
}
