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

// updateTextReadCosts writes the budget the cost test compares against. It is a flag of its own,
// not the package's -update (updateFixtures), so a run of -update to refresh the other fixtures
// never moves a count. The budget holds the count of each read: a change that intends to move a
// count writes the budget again with -update-text-read-costs and gives the reason in its pull
// request, and every other change must match the budget.
var updateTextReadCosts = flag.Bool("update-text-read-costs", false,
	"write "+scopedReadCostsGolden+", the statements and round trips each text read sends: only for a change that "+
		"intends to move a count, whose pull request gives the reason; every other change must match it")

// scopedReadCostsGolden is the budget: for each read of the inventory and of scopedCostOnlyReads,
// with and without the trees header, and each pass (scopedCostRig.measureRead), the statements the
// server ran and the exchanges on the wire it waited for.
const scopedReadCostsGolden = "testdata/text-read-costs.json"

// scopedReadCount is what one pass of one read cost.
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

// scopedCostOnlyReads are the reads the budget holds beside the inventory's: the batched read of
// the names of many references, GET /api/v1/reference-targets and its /api/v2 sibling. Their
// members name each text by its reference and a page draws those names with no text source, so
// they carry no question_document and the document test has no case of them. Each reads one batch
// of a comment, an ask and a message of the seed, a comment on a project document among them.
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

// scopedCostPasses are the passes of a read, in the order they run.
var scopedCostPasses = []string{"cold", "warm", "kept", "not modified"}

// scopedCostRig is the counted server: its store's every connection records what it sends
// (sent), its shared pool holds one connection so a warm pass reads on the connection the cold
// pass dialled, its pools never ping a connection before they hand it out, its document service
// runs no compaction queue, and guard refuses any statement of another caller while a read is
// counted.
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

// measureRead counts one read: once to warm what the process keeps beside its connections (its
// display trees and documents) and is no part of the count; then on a cold connection, on the same
// connection warm, each with nothing kept; then from the kept answer, and as the 304 of the warm
// answer's validator, where the read has them.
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

// measure counts one read of target: the statements the server ran and the exchanges it waited
// for between the quiet before the read and the quiet once the work the read started has ended.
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
	count := scopedReadCount{Statements: len(r.sent.Statements()) - statements}
	for _, trip := range r.sent.RoundTripsSince(trips) {
		if trip.Kind != storetest.RoundTripStartup {
			count.RoundTrips++
		}
	}
	return response, count
}

// serve sends one read of target as alice, with her session cookie, marked as the counted read's
// (scopedCostRequest), and fails unless it answers status.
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

// coldConnections, once the database is quiet, closes the idle connections of the counted store's
// shared pool and of its separate pools that are store pools (TextTrees, Outbox), and resets its
// other separate pools (Rooms, RoomAppends, Compaction, Horizon), whose Reset closes every
// connection, a busy one once it is released; a separate pool not opened yet is opened to be
// closed. It then dials the shared pool's one connection again, so the next read runs on a
// physical connection that has prepared nothing, and its startup is no part of the read's count.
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

// scopedCostRequest marks the context of a counted read: every statement sent on a context
// derived from it is the read's, its detached work's included (detachedFrom keeps the values).
type scopedCostRequest struct{}

// scopedCostGuard notes, while a read is counted, each statement sent on the counted store's
// connections on a context that is not the read's: a background worker's, which would land in the
// read's count. The overwrite of a released connection's large arguments runs on a context of its
// own (store's argumentReleaser) and is the releasing read's.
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

// compareScopedReadCosts writes the budget under -update-text-read-costs, and otherwise holds
// every count of every read this run measured to it exactly, failing on a pass either side lacks.
//
// Both judge what is missing against the inventory, reads (each with and without the trees
// header, scopedReadVariant), never against what this run measured: a run that -run narrowed to
// some reads measures only those. The budget is written only when every read of the inventory was
// measured, cold and warm, so a narrowed run never writes a budget that holds its reads alone; and
// a read the budget holds that is no read of the inventory fails, while a read of the inventory
// this run did not select is not judged (a selected read that failed before its count was taken
// has failed already).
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
