//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/pprof"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func documentProcessOf(t *testing.T, documents docs.API) string {
	t.Helper()
	served, ok := documents.(http.Handler)
	if !ok {
		t.Fatalf("the document service %T serves no socket", documents)
	}
	answer := httptest.NewRecorder()
	served.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/ws/doc/00000000-0000-0000-0000-000000000001", nil))
	process := answer.Header().Get(docs.ProcessHeader)
	if process == "" {
		t.Fatalf("the document service's own answer (%d %s) names no process in %s", answer.Code, strings.TrimSpace(answer.Body.String()), docs.ProcessHeader)
	}
	return process
}

func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass(t *testing.T) {
	t.Parallel()
	outputs, stopProfile := case1StartProfile(t)
	var clock case1Clock
	statements := &case1SQL{}
	defer func() {
		stopProfile()
		clock.report(t)
		statements.report(t, outputs)
	}()
	case1Phase.Store("setup-rig")
	at := time.Now()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Register: apptest.RegisterModules, Tracer: statements})
	clock.add("setup rig", time.Since(at))
	at = time.Now()
	case1Phase.Store("setup-tokens")
	caller := testserver.NewBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	clock.add("setup tokens", time.Since(at))
	at = time.Now()
	table := apptest.ReadOnlyTable()
	process := documentProcessOf(t, rig.Deps.Docs)
	clock.add("setup table", time.Since(at))

	for _, token := range tokens {
		var tally readOnlyTally
		kind := "broker"
		if token.Personal {
			kind = "personal"
		}
		case1Phase.Store("walk-" + kind)
		walkStart := time.Now()
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			at := time.Now()
			probe := token.Probe(t, caller, route)
			clock.add("probe "+kind, time.Since(at))
			at = time.Now()
			response := rig.Serve(probe)
			served := time.Since(at)
			clock.add("serve "+kind, served)
			if served > 20*time.Millisecond {
				clock.slow = append(clock.slow, case1Slow{what: "serve " + name + " " + kind, took: served})
			}
			at = time.Now()
			want := readOnlyAnswer(route, token)
			clock.add("answer "+kind, time.Since(at))
			at = time.Now()
			switch want {
			case "":
				if refusal := apitest.GateRefusalOf(response); response.Code == http.StatusUnauthorized ||
					refusal.Code == contracts.DispatchReadOnlyToken || refusal.Code == contracts.DispatchAsOfTokenNotServed {
					t.Errorf("%s: %s is a read and answered %d %s, want its handler's own answer", token.Name, name, response.Code, response.Body.String())
				}
			case apitest.ReadWalkScopeCode:
				if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusForbidden || refusal.Code != apitest.ReadWalkScopeCode {
					t.Errorf("%s: %s answered %d %s, want its scopes' 403 %s", token.Name, name, response.Code, response.Body.String(), apitest.ReadWalkScopeCode)
				}
			case readWalkRuleRefusal:
				if why := notTheCallerRulesRefusal(response, route); why != "" {
					t.Errorf("%s: %s %s, want its caller rule's 403 %s with no challenge",
						token.Name, name, why, core.CallerRuleRefusalCodeForTest(route.Caller))
				}
			case readWalkNoSession:
				if refusal := apitest.GateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != apicode.ActorKind.Name() {
					t.Errorf("%s: %s answered %d %s, want 400 %s", token.Name, name, response.Code, response.Body.String(), apicode.ActorKind)
				}
			default:
				if why := apitest.NotTheGatesRefusal(response, want, token.Cut); why != "" {
					t.Errorf("%s: %s %s, want 403 %s", token.Name, name, why, want)
				}
			}
			if name == apitest.IntrospectionDocument && response.Code != http.StatusOK {
				t.Errorf("%s: %s answered %d %s, want 200", token.Name, name, response.Code, response.Body.String())
			}
			if name == api.AsOfCallerRowForTest || name == api.AsOfCallerV2RowForTest {
				wantCut := "null"
				if token.Cut != "" {
					wantCut = `"` + token.Cut + `"`
				}
				var answer struct {
					Cut json.RawMessage `json:"cut"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || string(answer.Cut) != wantCut {
					t.Errorf("%s: %s answered %d %s, want 200 with the cut %s", token.Name, name, response.Code, response.Body.String(), wantCut)
				}
			}
			tally.Count(want)
			checked := time.Since(at)
			if name == apitest.IntrospectionDocument {
				clock.add("check openapi "+kind, checked)
			} else {
				clock.add("check "+kind, checked)
			}
		}
		clock.add("walk "+kind, time.Since(walkStart))
		case1Phase.Store("after-walk")

		live := rig.Serve(token.Presenting(t, caller, http.MethodGet, core.LiveSocketPatternForTest, nil))
		liveWant := liveSocketAnswer(token)
		if why := apitest.NotTheGatesRefusal(live, liveWant, token.Cut); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.Name, core.LiveSocketPatternForTest, why, liveWant)
		}
		room := "/ws/doc/00000000-0000-0000-0000-000000000001"
		document := rig.Serve(token.Presenting(t, caller, http.MethodGet, room, nil))
		var documentWant string
		switch {
		case token.Personal && token.Credential.Holds(model.ScopePerson):
			documentWant = "404 for the missing room"
			if document.Code != http.StatusNotFound {
				t.Errorf("%s: GET %s answered %d %s, want %s once the token is admitted read-only", token.Name, room, document.Code, strings.TrimSpace(document.Body.String()), documentWant)
			}
		case token.Personal:
			documentWant = "401 UNAUTHORIZED"
			if refusal := apitest.GateRefusalOf(document); document.Code != http.StatusUnauthorized || refusal.Code != "UNAUTHORIZED" {
				t.Errorf("%s: GET %s answered %d %s, want %s for a token without person", token.Name, room, document.Code, strings.TrimSpace(document.Body.String()), documentWant)
			}
		default:
			if why := apitest.NotTheGatesRefusal(document, liveWant, token.Cut); why != "" {
				t.Errorf("%s: GET %s %s, want 403 %s, as GET %s answers it", token.Name, room, why, liveWant, core.LiveSocketPatternForTest)
			}
		}
		if named := document.Header().Get(docs.ProcessHeader); named != process {
			t.Errorf("%s: GET %s names the process %q in %s, want %q, the one the document service names", token.Name, room, named, docs.ProcessHeader, process)
		}
		if tally.walked == 0 {
			t.Fatalf("%s: walked no row", token.Name)
		}
	}
}

// ---- SCRATCH PROFILE (INFRA-9347, never merge) ----

var case1Phase atomic.Value

type case1SQLKey struct{}

type case1SQLStart struct {
	sql   string
	at    time.Time
	phase string
}

type case1SQLStat struct {
	n     int
	total time.Duration
}

type case1SQL struct {
	mu    sync.Mutex
	stats map[string]*case1SQLStat
}

var case1Spaces = regexp.MustCompile(`\s+`)

func case1PhaseNow() string {
	if phase, ok := case1Phase.Load().(string); ok {
		return phase
	}
	return "none"
}

func (s *case1SQL) add(phase, sql string, took time.Duration) {
	text := case1Spaces.ReplaceAllString(strings.TrimSpace(sql), " ")
	if len(text) > 220 {
		text = text[:220]
	}
	key := phase + "\t" + text
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stats == nil {
		s.stats = map[string]*case1SQLStat{}
	}
	stat := s.stats[key]
	if stat == nil {
		stat = &case1SQLStat{}
		s.stats[key] = stat
	}
	stat.n++
	stat.total += took
}

func (s *case1SQL) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, case1SQLKey{}, case1SQLStart{sql: data.SQL, at: time.Now(), phase: case1PhaseNow()})
}

func (s *case1SQL) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if start, ok := ctx.Value(case1SQLKey{}).(case1SQLStart); ok {
		s.add(start.phase, start.sql, time.Since(start.at))
	}
}

func (s *case1SQL) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var texts []string
	if data.Batch != nil {
		for _, query := range data.Batch.QueuedQueries {
			texts = append(texts, query.SQL)
		}
	}
	return context.WithValue(ctx, case1SQLKey{}, case1SQLStart{sql: "BATCH: " + strings.Join(texts, " ; "), at: time.Now(), phase: case1PhaseNow()})
}

func (s *case1SQL) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (s *case1SQL) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	if start, ok := ctx.Value(case1SQLKey{}).(case1SQLStart); ok {
		s.add(start.phase, start.sql, time.Since(start.at))
	}
}

func (s *case1SQL) report(t *testing.T, dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.stats))
	for key := range s.stats {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return s.stats[keys[i]].total > s.stats[keys[j]].total })
	var out strings.Builder
	for _, key := range keys {
		stat := s.stats[key]
		fmt.Fprintf(&out, "%d\t%.3f\t%s\n", stat.n, stat.total.Seconds()*1000, key)
	}
	if dir != "" {
		_ = os.WriteFile(filepath.Join(dir, "case1-sql.tsv"), []byte(out.String()), 0o644)
	}
	for index, key := range keys {
		if index >= 40 {
			break
		}
		stat := s.stats[key]
		t.Logf("CASE1-SQL n=%d ms=%.1f %s", stat.n, stat.total.Seconds()*1000, key)
	}
}

type case1Clock struct {
	took   map[string]time.Duration
	counts map[string]int
	slow   []case1Slow
}

type case1Slow struct {
	what string
	took time.Duration
}

func (c *case1Clock) add(what string, took time.Duration) {
	if c.took == nil {
		c.took, c.counts = map[string]time.Duration{}, map[string]int{}
	}
	c.took[what] += took
	c.counts[what]++
	if took > 20*time.Millisecond {
		c.slow = append(c.slow, case1Slow{what: what, took: took})
	}
}

func (c *case1Clock) report(t *testing.T) {
	keys := make([]string, 0, len(c.took))
	for key := range c.took {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		t.Logf("CASE1-PHASE %s n=%d total_ms=%.1f per_ms=%.3f", key, c.counts[key], c.took[key].Seconds()*1000, c.took[key].Seconds()*1000/float64(c.counts[key]))
	}
	sort.Slice(c.slow, func(i, j int) bool { return c.slow[i].took > c.slow[j].took })
	for index, slow := range c.slow {
		if index >= 30 {
			break
		}
		t.Logf("CASE1-SLOW %s %.1f ms", slow.what, slow.took.Seconds()*1000)
	}
}

func case1StartProfile(t *testing.T) (dir string, stop func()) {
	dir = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		return "", func() {}
	}
	cpu, err := os.Create(filepath.Join(dir, "case1-cpu.pprof"))
	if err != nil {
		t.Fatalf("profile: %v", err)
	}
	if err := pprof.StartCPUProfile(cpu); err != nil {
		t.Logf("CASE1-PROFILE cpu profile not started: %v", err)
	}
	runtime.SetBlockProfileRate(100000)
	runtime.SetMutexProfileFraction(20)
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	return dir, func() {
		pprof.StopCPUProfile()
		_ = cpu.Close()
		var after runtime.MemStats
		runtime.ReadMemStats(&after)
		for _, name := range []string{"block", "mutex", "allocs"} {
			if file, err := os.Create(filepath.Join(dir, "case1-"+name+".pprof")); err == nil {
				_ = pprof.Lookup(name).WriteTo(file, 0)
				_ = file.Close()
			}
		}
		t.Logf("CASE1-MEM wall_ms=%.0f gc=%d pause_ms=%.1f alloc_mb=%.0f gc_cpu_fraction=%.3f gomaxprocs=%d numcpu=%d",
			time.Since(start).Seconds()*1000, after.NumGC-before.NumGC, float64(after.PauseTotalNs-before.PauseTotalNs)/1e6,
			float64(after.TotalAlloc-before.TotalAlloc)/1e6, after.GCCPUFraction, runtime.GOMAXPROCS(0), runtime.NumCPU())
	}
}

// ---- END SCRATCH PROFILE ----
