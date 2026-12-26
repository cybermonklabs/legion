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

func TestEachTextReadKeepsItsStatementsAndRoundTripsInTheFirstThird(t *testing.T) {
	costs := scopedCostsToKeep(t)
	t.Parallel()
	keepScopedReadCosts(t, 0, costs)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsInTheSecondThird(t *testing.T) {
	costs := scopedCostsToKeep(t)
	t.Parallel()
	keepScopedReadCosts(t, 1, costs)
}

func TestEachTextReadKeepsItsStatementsAndRoundTripsInTheLastThird(t *testing.T) {
	costs := scopedCostsToKeep(t)
	t.Parallel()
	keepScopedReadCosts(t, 2, costs)
}

func keepScopedReadCosts(t *testing.T, third int, costs map[string]map[string]scopedReadCount) {
	t.Helper()
	inventory := scopedReadInventory()
	requireScopedReadCoverage(t, inventory)
	reads := slices.Concat(inventory, scopedCostOnlyReads())
	database := storetest.Open(t)
	seedHandler, _, seedDeps := newTestServer(t, testServerOptions{store: database})
	f := seedScopedReads(t, seedHandler, database)
	documents, ok := seedDeps.Docs.(*docs.Service)
	if !ok {
		t.Fatalf("the seed's server runs document service %T, which cannot close its rooms", seedDeps.Docs)
	}
	if err := documents.Quiesce(context.Background()); err != nil {
		t.Fatalf("close the seed's document rooms: %v", err)
	}
	rig := newScopedCostRig(t, database)
	var report strings.Builder
	report.WriteString("| read | pass | statements | round trips |\n| --- | --- | ---: | ---: |\n")
	for _, read := range scopedCostReadsOfThird(reads, third) {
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
	if *updateTextReadCosts {
		return
	}
	golden := compareScopedReadCosts(t, costs)
	requireScopedReadBudgetHoldsOnlyTheInventory(t, reads, golden)
}

func scopedCostReadsOfThird(reads []scopedRead, third int) []scopedRead {
	owners := map[string]int{}
	var owned []scopedRead
	for index, read := range reads {
		owner, found := owners[read.key()]
		if !found {
			owner = index * 3 / len(reads)
			owners[read.key()] = owner
		}
		if owner == third {
			owned = append(owned, read)
		}
	}
	return owned
}

var scopedCostUpdate struct {
	sync.Mutex
	thirds int
	failed bool
	costs  map[string]map[string]scopedReadCount
}

func scopedCostsToKeep(t *testing.T) map[string]map[string]scopedReadCount {
	t.Helper()
	costs := map[string]map[string]scopedReadCount{}
	if !*updateTextReadCosts {
		return costs
	}
	scopedCostUpdate.Lock()
	if scopedCostUpdate.thirds == 0 {
		scopedCostUpdate.failed, scopedCostUpdate.costs = false, map[string]map[string]scopedReadCount{}
	}
	scopedCostUpdate.thirds++
	scopedCostUpdate.Unlock()
	t.Cleanup(func() {
		scopedCostUpdate.Lock()
		defer scopedCostUpdate.Unlock()
		maps.Copy(scopedCostUpdate.costs, costs)
		scopedCostUpdate.failed = scopedCostUpdate.failed || t.Failed()
		scopedCostUpdate.thirds--
		if scopedCostUpdate.thirds == 0 {
			writeScopedReadCosts(t, scopedCostUpdate.failed, scopedCostUpdate.costs)
		}
	})
	return costs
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
}

func newScopedCostRig(t *testing.T, database *store.Store) *scopedCostRig {
	t.Helper()
	sent := new(storetest.SentStatements)
	guard := new(scopedCostGuard)
	recorded := storetest.SentStore(t, database, sent, storetest.SentStoreWithMaxConns(1), func(config *pgxpool.Config) {
		config.MinConns, config.MinIdleConns = 0, 0
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
		tracers := []pgx.QueryTracer{guard}
		if config.ConnConfig.Tracer != nil {
			tracers = []pgx.QueryTracer{config.ConnConfig.Tracer, guard}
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
	return &scopedCostRig{handler: handler, database: database, served: served, pool: recorded.Pool, sent: sent, guard: guard, cookie: cookie}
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
	awaitQuietDatabase(t, r.database, false)
	statements, trips := len(r.sent.Statements()), r.sent.RoundTripCount()
	r.guard.begin()
	response := r.serve(t, target, trees, etag, status, pass)
	awaitQuietDatabase(t, r.database, false)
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
	return response, count
}

func scopedReadConnectionSetup(statement storetest.SentStatement) bool {
	return statement.ConnectionFirst && statement.SQL == store.RecordDefaultStatementTimeoutQuery
}

func (r *scopedCostRig) serve(t *testing.T, target string, trees bool, etag string, status int, pass string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(t.Context(), scopedCostRequest{}, true)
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
	return response
}

func (r *scopedCostRig) coldConnections(t *testing.T) {
	t.Helper()
	ctx := t.Context()
	awaitQuietDatabase(t, r.database, false)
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
	conn, err := r.pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("dial the counted connection: %v", err)
	}
	conn.Release()
}

type scopedCostRequest struct{}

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

func compareScopedReadCosts(t *testing.T, costs map[string]map[string]scopedReadCount) map[string]map[string]scopedReadCount {
	t.Helper()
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
	return golden
}

func requireScopedReadBudgetHoldsOnlyTheInventory(t *testing.T, reads []scopedRead, golden map[string]map[string]scopedReadCount) {
	t.Helper()
	inventory := scopedCostVariants(reads)
	for _, name := range slices.Sorted(maps.Keys(golden)) {
		if !inventory[name] {
			t.Errorf("the budget holds %s, which is no read of the inventory", name)
		}
	}
}

func writeScopedReadCosts(t *testing.T, failed bool, costs map[string]map[string]scopedReadCount) {
	t.Helper()
	if failed {
		t.Errorf("not writing %s: a read of this run failed", scopedReadCostsGolden)
		return
	}
	var unmeasured []string
	inventory := scopedCostVariants(slices.Concat(scopedReadInventory(), scopedCostOnlyReads()))
	for _, name := range slices.Sorted(maps.Keys(inventory)) {
		_, cold := costs[name]["cold"]
		_, warm := costs[name]["warm"]
		if !cold || !warm {
			unmeasured = append(unmeasured, name)
		}
	}
	if len(unmeasured) != 0 {
		t.Errorf("not writing %s: this run measured no cold and warm pass of %d reads of the inventory, the budget must hold "+
			"every read (run the three TestEachTextReadKeepsItsStatementsAndRoundTrips tests whole, with no -run narrowing "+
			"their reads): %s", scopedReadCostsGolden, len(unmeasured), strings.Join(unmeasured, "; "))
		return
	}
	encoded, err := json.MarshalIndent(costs, "", "  ")
	if err != nil {
		t.Errorf("encode the budget: %v", err)
		return
	}
	if err := os.MkdirAll(filepath.Dir(scopedReadCostsGolden), 0o755); err != nil {
		t.Error(err)
		return
	}
	if err := os.WriteFile(scopedReadCostsGolden, append(encoded, '\n'), 0o644); err != nil {
		t.Errorf("write %s: %v", scopedReadCostsGolden, err)
		return
	}
	t.Logf("wrote %s", scopedReadCostsGolden)
}

func scopedCostVariants(reads []scopedRead) map[string]bool {
	variants := make(map[string]bool, 2*len(reads))
	for _, read := range reads {
		for _, trees := range []bool{false, true} {
			variants[scopedReadVariant(read, trees)] = true
		}
	}
	return variants
}
