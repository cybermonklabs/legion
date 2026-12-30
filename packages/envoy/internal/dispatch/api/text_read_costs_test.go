package api

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var updateTextReadCosts = flag.Bool("update-text-read-costs", false,
	"write "+scopedReadCostsGolden+", the statements and round trips each text read sends: only for a change that "+
		"intends to move a count, whose pull request gives the reason; every other change must match it")

const scopedReadCostsGolden = "testdata/text-read-costs.json"

type scopedReadCount struct {
	Statements int `json:"statements"`
	RoundTrips int `json:"round_trips"`
}

// TestEachTextReadKeepsItsStatementsAndRoundTrips: each read of the inventory
// (text_read_inventory_test.go) and of scopedCostOnlyReads, with and without `Dispatch-Trees: 1`,
// sends the statements and the wire round trips the budget holds, exactly: on a cold physical
// connection, on the same connection warm, from the answer the server keeps where it keeps one,
// and as the 304 of a validator where it gives one. The handlers are the server's own, on a real
// Postgres store whose every connection records what it sends and what the server answers
// (storetest.SentStore), the counted reader signed in with a session cookie whose lookup is on
// the same store, as a page's is.
//
// Every pass starts with no write of the servers on the database running, reads the counters, runs
// the read, waits until the work the read started has ended, and reads them again; the counted
// pools refuse to share the interval with any statement of another caller (scopedCostGuard).
// Connection startup is outside it: the cold pass dials its connection before the read, and an
// exchange of the startup kind is no round trip of the read's. The counted server's document
// service runs no compaction queue (testServerOptions' noCompactionQueue), whose check of a
// document would come minutes after the load that noted it, on the counted store's compaction
// pool, in whichever pass runs then. The seed's server is another server on the same database,
// whose rooms are closed before the first count.
//
// The budget (scopedReadCostsGolden) holds the count of each read, and every run compares with it
// exactly: a change that intends to move a count writes it again with -update-text-read-costs and
// gives the reason in its pull request, and every other change must match it.
func TestEachTextReadKeepsItsStatementsAndRoundTrips(t *testing.T) {
	t.Parallel()
	probe := new(scopedCostProbe)
	defer probe.report(t, time.Now())
	inventory := scopedReadInventory()
	requireScopedReadCoverage(t, inventory)
	reads := slices.Concat(inventory, scopedCostOnlyReads())
	phase := probe.phase(scopedCostProbeOther, scopedCostProbeClone)
	defer phase.finish(false)
	database := storetest.Open(t)
	phase.next(scopedCostProbeSeedServer)
	seedHandler, _, seedDeps := newTestServer(t, testServerOptions{store: database})
	phase.next(scopedCostProbeSeedReads)
	f := seedScopedReads(t, seedHandler, database)
	phase.next(scopedCostProbeSeedQuiesce)
	documents, ok := seedDeps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the seed's server runs document service %T, which cannot close its rooms", seedDeps.Docs)
	}
	if err := documents.Quiesce(context.Background()); err != nil {
		t.Fatalf("close the seed's document rooms: %v", err)
	}
	phase.next(scopedCostProbeRig)
	rig := newScopedCostRig(t, database, probe)
	phase.finish(true)
	costs := map[string]map[string]scopedReadCount{}
	var report strings.Builder
	report.WriteString("| read | pass | statements | round trips |\n| --- | --- | ---: | ---: |\n")
	for _, read := range reads {
		for _, trees := range []bool{false, true} {
			name := scopedReadVariant(read, trees)
			t.Run(name, func(t *testing.T) {
				counts := rig.measureRead(t, f, read, trees)
				costs[name] = counts
				for _, pass := range scopedCostPasses {
					if count, ok := counts[pass]; ok {
						fmt.Fprintf(&report, "| %s | %s | %d | %d |\n", name, pass, count.Statements, count.RoundTrips)
					}
				}
			})
		}
	}
	t.Logf("statements and round trips of each text read:\n%s", report.String())
	compareScopedReadCosts(t, reads, costs)
}

func scopedCostOnlyReads() []scopedRead {
	reads := make([]scopedRead, len(referenceTargetsRoutes))
	for index, route := range referenceTargetsRoutes {
		reads[index] = scopedRead{
			route: route.path, etag: true,
			target: func(f *scopedReadFixture) string {
				return route.target(f.ref("cS"), f.ref("cD3"), f.ref("aD2"), f.ref("mS"), f.ref("cP"))
			},
		}
	}
	return reads
}

var scopedCostPasses = []string{"cold", "warm", "kept", "not modified"}

type scopedCostRig struct {
	handler  http.Handler
	database *store.Store
	served   *server
	pool     *store.Pool
	sent     *storetest.SentStatements
	guard    *scopedCostGuard
	cookie   *http.Cookie
	probe    *scopedCostProbe
}

func newScopedCostRig(t *testing.T, database *store.Store, probe *scopedCostProbe) *scopedCostRig {
	t.Helper()
	sent := new(storetest.SentStatements)
	guard := new(scopedCostGuard)
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		tracers := []pgx.QueryTracer{guard, probe}
		if config.ConnConfig.Tracer != nil {
			tracers = []pgx.QueryTracer{config.ConnConfig.Tracer, guard, probe}
		}
		config.ConnConfig.Tracer = multitracer.New(tracers...)
	})
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		store:             recorded,
		identity:          identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(recorded.Pool)},
		settle:            time.Hour,
		noCompactionQueue: true,
	})
	testwait.Receive(t, "the counted server's boot mark", served.bootMark)
	generation, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(context.Background(), "alice")
	if err != nil {
		t.Fatalf("establish alice's session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice", generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse alice's session cookie: %v", err)
	}
	return &scopedCostRig{handler: handler, database: database, served: served, pool: recorded.Pool, sent: sent, guard: guard, cookie: cookie, probe: probe}
}

func (r *scopedCostRig) measureRead(t *testing.T, f *scopedReadFixture, read scopedRead, trees bool) map[string]scopedReadCount {
	t.Helper()
	target := read.target(f)
	counts := map[string]scopedReadCount{}
	r.serve(t, target, trees, "", read.wantStatus(), "the warming")
	r.coldConnections(t)
	r.served.listAnswers, r.served.commentLists = newListAnswerCache(listAnswerCacheBytes), newCommentListCache(commentListCacheBytes)
	_, counts["cold"] = r.measure(t, target, trees, "", read.wantStatus(), "cold")
	r.served.listAnswers, r.served.commentLists = newListAnswerCache(listAnswerCacheBytes), newCommentListCache(commentListCacheBytes)
	warm, warmCount := r.measure(t, target, trees, "", read.wantStatus(), "warm")
	counts["warm"] = warmCount
	if read.kept && !read.asOf {
		before := r.served.listAnswers.answered()
		_, counts["kept"] = r.measure(t, target, trees, "", read.wantStatus(), "kept")
		if after := r.served.listAnswers.answered(); after != before+1 {
			t.Errorf("the kept pass was answered %d times from the kept answers, want once", after-before)
		}
	}
	if read.conditional() {
		etag := warm.Header().Get("ETag")
		if etag == "" {
			t.Fatalf("the warm answer of %s carries no ETag", target)
		}
		_, counts["not modified"] = r.measure(t, target, trees, etag, http.StatusNotModified, "not modified")
	}
	return counts
}

func (r *scopedCostRig) measure(t *testing.T, target string, trees bool, etag string, status int, pass string) (*httptest.ResponseRecorder, scopedReadCount) {
	t.Helper()
	phase := r.probe.phase(scopedCostProbePassOf(pass), scopedCostProbePreQuiet)
	defer phase.finish(false)
	awaitQuietDatabase(t, r.database, false)
	phase.next(scopedCostProbeBeforeCounters)
	statements, trips := len(r.sent.Statements()), r.sent.RoundTripCount()
	phase.finish(true)
	r.guard.begin()
	response := r.serve(t, target, trees, etag, status, pass)
	phase = r.probe.phase(scopedCostProbePassOf(pass), scopedCostProbePostQuiet)
	awaitQuietDatabase(t, r.database, false)
	phase.next(scopedCostProbeAfterCounters)
	if foreign := r.guard.end(); len(foreign) != 0 {
		t.Errorf("%s: a caller other than the read sent statements on the counted pools while it was counted: %v", pass, foreign)
	}
	if blind := r.sent.Blind(); len(blind) != 0 {
		t.Fatalf("%s: the recorder could not read the wire: %v", pass, blind)
	}
	count := scopedReadCount{}
	for _, statement := range r.sent.Statements()[statements:] {
		if !scopedReadConnectionSetup(statement) {
			count.Statements++
		}
	}
	for _, trip := range r.sent.RoundTripsSince(trips) {
		if trip.Kind != storetest.RoundTripStartup &&
			!(trip.Kind == storetest.RoundTripSimple && len(trip.Statements) == 1 && scopedReadConnectionSetup(trip.Statements[0])) {
			count.RoundTrips++
		}
	}
	phase.finish(true)
	return response, count
}

func scopedReadConnectionSetup(statement storetest.SentStatement) bool {
	return statement.ConnectionFirst && statement.SQL == store.RecordDefaultStatementTimeoutQuery
}

func (r *scopedCostRig) serve(t *testing.T, target string, trees bool, etag string, status int, pass string) *httptest.ResponseRecorder {
	t.Helper()
	phase := r.probe.phase(scopedCostProbePassOf(pass), scopedCostProbeServe)
	defer phase.finish(false)
	ctx := context.WithValue(t.Context(), scopedCostRequest{}, scopedCostProbePassOf(pass))
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	request.AddCookie(r.cookie)
	if trees {
		request.Header.Set(displayTreesHeader, "1")
	}
	if etag != "" {
		request.Header.Set("If-None-Match", etag)
	}
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	if response.Code != status {
		t.Fatalf("%s read of %s: status=%d body=%s, want %d", pass, target, response.Code, response.Body.String(), status)
	}
	phase.finish(true)
	return response
}

func (r *scopedCostRig) coldConnections(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	phase := r.probe.phase(scopedCostProbeOther, scopedCostProbeColdQuiet)
	defer phase.finish(false)
	awaitQuietDatabase(t, r.database, false)
	phase.next(scopedCostProbeColdReset)
	closeIdle := func(pool *store.Pool) {
		for _, conn := range pool.AcquireAllIdle(ctx) {
			_ = conn.Conn().Close(ctx)
			conn.Release()
		}
	}
	closeIdle(r.pool)
	for _, open := range []func() (*pgxpool.Pool, error){r.pool.Rooms, r.pool.RoomAppends, r.pool.Compaction, r.pool.Horizon} {
		separate, err := open()
		if err != nil {
			t.Fatalf("open a separate pool of the counted store: %v", err)
		}
		separate.Reset()
	}
	for _, open := range []func() (*store.Pool, error){r.pool.TextTrees, r.pool.Outbox} {
		separate, err := open()
		if err != nil {
			t.Fatalf("open a separate pool of the counted store: %v", err)
		}
		closeIdle(separate)
	}
	phase.next(scopedCostProbeColdDial)
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("dial the counted connection: %v", err)
	}
	conn.Release()
	phase.finish(true)
}

type scopedCostRequest struct{}

type scopedCostProbePass uint8

const (
	scopedCostProbeOther scopedCostProbePass = iota
	scopedCostProbeWarming
	scopedCostProbeCold
	scopedCostProbeWarm
	scopedCostProbeKept
	scopedCostProbeNotModified
	scopedCostProbePassCount
)

func scopedCostProbePassOf(pass string) scopedCostProbePass {
	switch pass {
	case "the warming":
		return scopedCostProbeWarming
	case "cold":
		return scopedCostProbeCold
	case "warm":
		return scopedCostProbeWarm
	case "kept":
		return scopedCostProbeKept
	case "not modified":
		return scopedCostProbeNotModified
	default:
		return scopedCostProbeOther
	}
}

type scopedCostProbePhase uint8

const (
	scopedCostProbeClone scopedCostProbePhase = iota
	scopedCostProbeSeedServer
	scopedCostProbeSeedReads
	scopedCostProbeSeedQuiesce
	scopedCostProbeRig
	scopedCostProbeColdQuiet
	scopedCostProbeColdReset
	scopedCostProbeColdDial
	scopedCostProbePreQuiet
	scopedCostProbeBeforeCounters
	scopedCostProbeServe
	scopedCostProbePostQuiet
	scopedCostProbeAfterCounters
	scopedCostProbePhaseCount
)

type scopedCostProbeOp uint8

const (
	scopedCostProbeQuery scopedCostProbeOp = iota
	scopedCostProbeBatch
	scopedCostProbeBatchRead
	scopedCostProbePrepare
	scopedCostProbeCopy
	scopedCostProbeAcquire
	scopedCostProbeConnect
	scopedCostProbeOpCount
)

type scopedCostProbeMetric struct {
	started, ended, failed uint64
	total, longest         time.Duration
	pid                    uint32
	sql                    [192]byte
	sqlBytes               int
}

func (m *scopedCostProbeMetric) record(elapsed time.Duration, failed bool, sql string, conn *pgx.Conn) {
	m.ended++
	if failed {
		m.failed++
	}
	m.total += elapsed
	if elapsed > m.longest {
		m.longest, m.sqlBytes, m.pid = elapsed, len(sql), 0
		copy(m.sql[:], sql)
		if conn != nil {
			m.pid = conn.PgConn().PID()
		}
	}
}

type scopedCostProbe struct {
	mu           sync.Mutex
	phases       [scopedCostProbePassCount][scopedCostProbePhaseCount]scopedCostProbeMetric
	database     [scopedCostProbePassCount][scopedCostProbeOpCount]scopedCostProbeMetric
	untimedBatch uint64
}

type scopedCostProbeClock struct {
	probe  *scopedCostProbe
	pass   scopedCostProbePass
	phase  scopedCostProbePhase
	began  time.Time
	active bool
}

func (p *scopedCostProbe) phase(pass scopedCostProbePass, phase scopedCostProbePhase) scopedCostProbeClock {
	p.mu.Lock()
	p.phases[pass][phase].started++
	p.mu.Unlock()
	return scopedCostProbeClock{probe: p, pass: pass, phase: phase, began: time.Now(), active: true}
}

func (c *scopedCostProbeClock) next(phase scopedCostProbePhase) {
	c.finish(true)
	*c = c.probe.phase(c.pass, phase)
}

func (c *scopedCostProbeClock) finish(completed bool) {
	if !c.active {
		return
	}
	elapsed := time.Since(c.began)
	c.probe.mu.Lock()
	c.probe.phases[c.pass][c.phase].record(elapsed, !completed, "", nil)
	c.probe.mu.Unlock()
	c.active = false
}

type scopedCostProbeDBKey scopedCostProbeOp

type scopedCostProbeDBSpan struct {
	context.Context
	pass  scopedCostProbePass
	op    scopedCostProbeOp
	began time.Time
	sql   string
}

func (s *scopedCostProbeDBSpan) Value(key any) any {
	if key == scopedCostProbeDBKey(s.op) {
		return s
	}
	return s.Context.Value(key)
}

func (p *scopedCostProbe) start(ctx context.Context, op scopedCostProbeOp, sql string) context.Context {
	pass, _ := ctx.Value(scopedCostRequest{}).(scopedCostProbePass)
	p.mu.Lock()
	p.database[pass][op].started++
	p.mu.Unlock()
	return &scopedCostProbeDBSpan{Context: ctx, pass: pass, op: op, began: time.Now(), sql: sql}
}

func (p *scopedCostProbe) end(ctx context.Context, op scopedCostProbeOp, conn *pgx.Conn, err error) {
	span, ok := ctx.Value(scopedCostProbeDBKey(op)).(*scopedCostProbeDBSpan)
	if !ok {
		return
	}
	elapsed := time.Since(span.began)
	p.mu.Lock()
	p.database[span.pass][op].record(elapsed, err != nil, span.sql, conn)
	p.mu.Unlock()
}

func (p *scopedCostProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return p.start(ctx, scopedCostProbeQuery, data.SQL)
}

func (p *scopedCostProbe) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	p.end(ctx, scopedCostProbeQuery, conn, data.Err)
}

func (p *scopedCostProbe) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return p.start(ctx, scopedCostProbeBatch, "")
}

func (p *scopedCostProbe) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	span, ok := ctx.Value(scopedCostProbeDBKey(scopedCostProbeBatch)).(*scopedCostProbeDBSpan)
	if !ok {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if data.ReadStartTime.IsZero() {
		p.untimedBatch++
		return
	}
	metric := &p.database[span.pass][scopedCostProbeBatchRead]
	metric.started++
	metric.record(time.Since(data.ReadStartTime), data.Err != nil, data.SQL, conn)
}

func (p *scopedCostProbe) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	p.end(ctx, scopedCostProbeBatch, conn, data.Err)
}

func (p *scopedCostProbe) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return p.start(ctx, scopedCostProbePrepare, data.SQL)
}

func (p *scopedCostProbe) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	p.end(ctx, scopedCostProbePrepare, conn, data.Err)
}

func (p *scopedCostProbe) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	return p.start(ctx, scopedCostProbeCopy, "")
}

func (p *scopedCostProbe) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	p.end(ctx, scopedCostProbeCopy, conn, data.Err)
}

func (p *scopedCostProbe) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	return p.start(ctx, scopedCostProbeAcquire, "")
}

func (p *scopedCostProbe) TraceAcquireEnd(ctx context.Context, _ *pgxpool.Pool, data pgxpool.TraceAcquireEndData) {
	p.end(ctx, scopedCostProbeAcquire, data.Conn, data.Err)
}

func (p *scopedCostProbe) TraceConnectStart(ctx context.Context, _ pgx.TraceConnectStartData) context.Context {
	return p.start(ctx, scopedCostProbeConnect, "")
}

func (p *scopedCostProbe) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	p.end(ctx, scopedCostProbeConnect, data.Conn, data.Err)
}

func (p *scopedCostProbe) report(t *testing.T, began time.Time) {
	elapsed := time.Since(began)
	p.mu.Lock()
	phases, database, untimed := p.phases, p.database, p.untimedBatch
	p.mu.Unlock()
	t.Logf("v143-text summary body_failed=%t elapsed_ns=%d untimed_batch_reads=%d", t.Failed(), elapsed, untimed)
	passes := [...]string{"other", "warming", "cold", "warm", "kept", "not modified"}
	phaseNames := [...]string{"clone", "seed-server", "seed-reads", "seed-quiesce", "counted-rig", "cold-pre-quiet", "cold-reset", "cold-dial", "pre-quiet", "before-counters", "serve", "post-quiet", "after-counters"}
	opNames := [...]string{"query", "batch", "batch-result-read", "prepare", "copy", "acquire", "connect"}
	for pass, name := range passes {
		for phase, metric := range phases[pass] {
			if metric.started != 0 {
				t.Logf("v143-text phase=%s pass=%q started=%d ended=%d interrupted=%d total_ns=%d max_ns=%d", phaseNames[phase], name,
					metric.started, metric.ended, metric.failed, metric.total, metric.longest)
			}
		}
		for op, metric := range database[pass] {
			if metric.started != 0 {
				t.Logf("v143-text db=%s pass=%q started=%d ended=%d errors=%d total_ns=%d max_ns=%d max_pid=%d max_sql_bytes=%d max_sql_prefix=%q", opNames[op], name,
					metric.started, metric.ended, metric.failed, metric.total, metric.longest, metric.pid, metric.sqlBytes, string(metric.sql[:min(metric.sqlBytes, len(metric.sql))]))
			}
		}
	}
}

type scopedCostGuard struct {
	mu        sync.Mutex
	measuring bool
	foreign   []string
}

func (g *scopedCostGuard) begin() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.measuring, g.foreign = true, nil
}

func (g *scopedCostGuard) end() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.measuring = false
	return g.foreign
}

func (g *scopedCostGuard) note(ctx context.Context, sql string) {
	if ctx.Value(scopedCostRequest{}) != nil || strings.HasPrefix(sql, "select cardinality(array[") {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.measuring {
		compact := strings.Join(strings.Fields(sql), " ")
		g.foreign = append(g.foreign, compact[:min(len(compact), 160)])
	}
}

func (g *scopedCostGuard) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.note(ctx, data.SQL)
	return ctx
}

func (*scopedCostGuard) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (g *scopedCostGuard) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			g.note(ctx, queued.SQL)
		}
	}
	return ctx
}

func (*scopedCostGuard) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*scopedCostGuard) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (g *scopedCostGuard) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	g.note(ctx, data.SQL)
	return ctx
}

func (*scopedCostGuard) TracePrepareEnd(context.Context, *pgx.Conn, pgx.TracePrepareEndData) {}

func (g *scopedCostGuard) TraceCopyFromStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	g.note(ctx, "copy into "+data.TableName.Sanitize())
	return ctx
}

func (*scopedCostGuard) TraceCopyFromEnd(context.Context, *pgx.Conn, pgx.TraceCopyFromEndData) {}

func compareScopedReadCosts(t *testing.T, reads []scopedRead, costs map[string]map[string]scopedReadCount) {
	t.Helper()
	inventory := make(map[string]bool, 2*len(reads))
	for _, read := range reads {
		for _, trees := range []bool{false, true} {
			inventory[scopedReadVariant(read, trees)] = true
		}
	}
	if *updateTextReadCosts {
		if t.Failed() {
			t.Fatalf("not writing %s: a read of this run failed", scopedReadCostsGolden)
		}
		var unmeasured []string
		for _, name := range slices.Sorted(maps.Keys(inventory)) {
			_, cold := costs[name]["cold"]
			_, warm := costs[name]["warm"]
			if !cold || !warm {
				unmeasured = append(unmeasured, name)
			}
		}
		if len(unmeasured) != 0 {
			t.Fatalf("not writing %s: this run measured no cold and warm pass of %d reads of the inventory, the budget must hold "+
				"every read (run the whole test, with no -run narrowing it): %s", scopedReadCostsGolden, len(unmeasured),
				strings.Join(unmeasured, "; "))
		}
		encoded, err := json.MarshalIndent(costs, "", "  ")
		if err != nil {
			t.Fatalf("encode the budget: %v", err)
		}
		if err := os.MkdirAll(filepath.Dir(scopedReadCostsGolden), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(scopedReadCostsGolden, append(encoded, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", scopedReadCostsGolden, err)
		}
		t.Logf("wrote %s", scopedReadCostsGolden)
		return
	}
	data, err := os.ReadFile(scopedReadCostsGolden)
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no budget at %s: it holds the count of each read; write it with -update-text-read-costs and commit "+
			"what it writes, giving the reason in the pull request", scopedReadCostsGolden)
	}
	if err != nil {
		t.Fatalf("read %s: %v", scopedReadCostsGolden, err)
	}
	var golden map[string]map[string]scopedReadCount
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatalf("decode %s: %v", scopedReadCostsGolden, err)
	}
	for _, name := range slices.Sorted(maps.Keys(costs)) {
		budget, ok := golden[name]
		if !ok {
			t.Errorf("%s has no budget", name)
			continue
		}
		for _, pass := range slices.Sorted(maps.Keys(costs[name])) {
			count := costs[name][pass]
			want, ok := budget[pass]
			switch {
			case !ok:
				t.Errorf("%s %s: %d statements and %d round trips, and the budget holds no such pass", name, pass, count.Statements, count.RoundTrips)
			case count != want:
				t.Errorf("%s %s: %d statements and %d round trips, the budget holds %d and %d: a change that intends to "+
					"move a count writes %s again with -update-text-read-costs and gives the reason in its pull request, "+
					"and every other change must match it", name, pass,
					count.Statements, count.RoundTrips, want.Statements, want.RoundTrips, scopedReadCostsGolden)
			}
		}
		for pass := range budget {
			if _, ok := costs[name][pass]; !ok {
				t.Errorf("%s: the budget holds a %s pass, which this run did not measure", name, pass)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(golden)) {
		if !inventory[name] {
			t.Errorf("the budget holds %s, which is no read of the inventory", name)
		}
	}
}
