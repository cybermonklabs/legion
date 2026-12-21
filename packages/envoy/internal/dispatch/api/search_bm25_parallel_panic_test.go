package api

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// kindScanPanicPool is the pool a panic test's split takes its extra connections from: a pool of
// its own on database's database, traced by trace, so the test counts the split's connections
// alone. The test server's pool also serves the server's background work (the term statistics
// refresh, the document compaction queue), which takes and returns connections while the test
// runs, so a count of that pool's connections in use moves by work that is not the split's: on
// 2026-12-21 it fell from 2 to 1 under a panicking plan that leaked nothing.
func kindScanPanicPool(t *testing.T, database *store.Store, trace *searchKindPanicTracer) *store.Store {
	t.Helper()
	extras := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	warmKindScanPool(t, extras, 8)
	return extras
}

// A scan's panic must reach the search's caller after all scans have ended and returned their
// connections. A panic on an errgroup worker without recovery instead terminates the process.
type searchKindPanicTracer struct {
	armed    atomic.Bool
	acquire  atomic.Int64
	pid      uint32
	own      bool
	setup    bool
	panicked any
	export   bool
}

func (s *searchKindPanicTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !s.armed.Load() {
		return ctx
	}
	matches := strings.Contains(data.SQL, "bm25_get_current_score()") && (conn.PgConn().PID() == s.pid) == s.own
	if s.setup {
		matches = strings.Contains(data.SQL, "set transaction snapshot ")
	} else if s.export {
		matches = data.SQL == "select pg_export_snapshot()"
	}
	if matches && s.armed.CompareAndSwap(true, false) {
		panic(s.panicked)
	}
	return ctx
}

func (*searchKindPanicTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type searchKindAcquirePanicKey struct{}

func (s *searchKindPanicTracer) TraceAcquireStart(ctx context.Context, _ *pgxpool.Pool, _ pgxpool.TraceAcquireStartData) context.Context {
	if ctx.Value(searchKindAcquirePanicKey{}) == true && s.acquire.Load() > 0 && s.acquire.Add(-1) == 0 {
		panic(s.panicked)
	}
	return ctx
}

func (*searchKindPanicTracer) TraceAcquireEnd(context.Context, *pgxpool.Pool, pgxpool.TraceAcquireEndData) {
}

func TestAPanickingKindScanReleasesItsConnectionsBeforeReachingTheCaller(t *testing.T) {
	// Not parallel: it needs and checks all of searchKindScanSlots.
	for _, test := range []struct {
		name       string
		own, setup bool
	}{
		{name: "own kind", own: true},
		{name: "extra kind"},
		{name: "extra transaction", setup: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			trace := &searchKindPanicTracer{own: test.own, setup: test.setup, panicked: new(int)}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
			createInteractionIssue(t, handler, "PANICKIND", "Sextant calibration", "The sextant drifts.")
			awaitBackgroundWrites(t, served)
			drainSearchItems(t, t.Context(), database)
			served.deps.SearchItemsWorkerRuns = true
			extras := kindScanPanicPool(t, database, trace)
			ctx := poolguard.WithTransactionTracking(t.Context())
			parameters := searchParameters{text: "sextant", limit: searchDefaultLimit, viewer: everyProjectViewer}
			kinds := served.prepareSearchKindRead(ctx, parameters)
			if kinds == nil {
				t.Fatal("the wide search prepared no kind scans")
			}
			testcleanup.Add(t, kinds.close)
			tx, err := served.beginKeywordRead(ctx, parameters, time.Minute)
			if err != nil {
				t.Fatal(err)
			}
			testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
			trace.pid = tx.Conn().PgConn().PID()
			plan := planBM25(ctx, tx, parameters, kinds, extras.Pool)
			if plan.err != nil || plan.split == nil {
				t.Fatalf("the wide search did not reserve its split: err=%v split=%p", plan.err, plan.split)
			}
			if held := extras.Pool.Use().InUse; held != int32(len(kinds.marks)) || held == 0 {
				t.Fatalf("the split holds %d extra connections, want one for each of its %d extra scans", held, len(kinds.marks))
			}
			trace.armed.Store(true)
			var readErr error
			recovered := func() (value any) {
				defer func() { value = recover() }()
				_, readErr = readBM25Planned(ctx, tx, parameters, time.Minute, plan)
				return nil
			}()
			if recovered != trace.panicked || trace.armed.Load() {
				t.Fatalf("the read returned err=%v and panic=%v; want the scan's panic %v", readErr, recovered, trace.panicked)
			}
			kinds.close()
			kinds.close()
			for _, mark := range kinds.marks {
				if poolguard.HoldsPooledConnection(mark) {
					t.Error("the panicking read left a kind scan's connection mark held")
				}
			}
			// A sibling scan the panic cancelled mid-query has its connection closed by pgx, and
			// pgxpool's Release destroys a closed connection through puddle's Destroy, which takes
			// it out of the pool on a goroutine of its own; so the count of connections in use falls
			// just after the read returns. A connection the read never released keeps it up, and the
			// wait fails by its deadline.
			testwait.Eventually(t, "every extra scan's connection back in the pool", func() bool {
				return extras.Pool.Use().InUse == 0
			})
			if !searchKindScanSlots.TryAcquire(searchKindScanConnections) {
				t.Fatal("the panicking read retained kind scan slots")
			}
			searchKindScanSlots.Release(searchKindScanConnections)
		})
	}
}

func TestAPanickingKindAcquireReturnsItsEntireSlotReservation(t *testing.T) {
	// Not parallel: it needs and checks all of searchKindScanSlots.
	for _, panicAt := range []int64{1, 2} {
		t.Run(strconv.FormatInt(panicAt, 10), func(t *testing.T) {
			trace := &searchKindPanicTracer{panicked: new(int)}
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
			createInteractionIssue(t, handler, "PANICACQ", "Sextant calibration", "The sextant drifts.")
			awaitBackgroundWrites(t, served)
			drainSearchItems(t, t.Context(), database)
			served.deps.SearchItemsWorkerRuns = true
			extras := kindScanPanicPool(t, database, trace)
			ctx := context.WithValue(poolguard.WithTransactionTracking(t.Context()), searchKindAcquirePanicKey{}, true)
			kinds := served.prepareSearchKindRead(ctx, searchParameters{text: "sextant", viewer: everyProjectViewer})
			if kinds == nil || len(kinds.marks) < int(panicAt) {
				t.Fatal("the wide search prepared too few scans to reach the acquire panic")
			}
			testcleanup.Add(t, kinds.close)
			trace.acquire.Store(panicAt)
			recovered := func() (value any) {
				defer func() { value = recover() }()
				_, _ = kinds.acquire(extras.Pool)
				return nil
			}()
			if recovered != trace.panicked {
				t.Fatalf("the acquire raised %v, want %v", recovered, trace.panicked)
			}
			kinds.close()
			kinds.close()
			if held := extras.Pool.Use().InUse; held != 0 {
				t.Errorf("the panicking acquire left %d extra connections in use, want 0", held)
			}
			for _, mark := range kinds.marks {
				if poolguard.HoldsPooledConnection(mark) {
					t.Error("the panicking acquire left a connection mark held")
				}
			}
			if !searchKindScanSlots.TryAcquire(searchKindScanConnections) {
				t.Fatal("the panicking acquire retained some of its slot reservation")
			}
			searchKindScanSlots.Release(searchKindScanConnections)
		})
	}
}

func TestAPanickingSnapshotExportLeavesNoReservedKindScan(t *testing.T) {
	// Not parallel: it needs and checks all of searchKindScanSlots.
	trace := &searchKindPanicTracer{export: true, panicked: new(int)}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	createInteractionIssue(t, handler, "PANICEXP", "Sextant calibration", "The sextant drifts.")
	awaitBackgroundWrites(t, served)
	drainSearchItems(t, t.Context(), database)
	served.deps.SearchItemsWorkerRuns = true
	extras := kindScanPanicPool(t, database, trace)
	ctx := poolguard.WithTransactionTracking(t.Context())
	parameters := searchParameters{text: "sextant", limit: searchDefaultLimit, viewer: everyProjectViewer}
	kinds := served.prepareSearchKindRead(ctx, parameters)
	if kinds == nil {
		t.Fatal("the wide search prepared no kind scans")
	}
	testcleanup.Add(t, kinds.close)
	tx, err := served.beginKeywordRead(ctx, parameters, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.WithoutCancel(ctx)) })
	trace.armed.Store(true)
	recovered := func() (value any) {
		defer func() { value = recover() }()
		_ = planBM25(ctx, tx, parameters, kinds, extras.Pool)
		return nil
	}()
	if recovered != trace.panicked || trace.armed.Load() {
		t.Fatalf("the plan raised %v, want the export panic %v", recovered, trace.panicked)
	}
	kinds.close()
	kinds.close()
	if held := extras.Pool.Use().InUse; held != 0 {
		t.Errorf("the panicking plan left %d extra connections in use, want 0", held)
	}
	for _, mark := range kinds.marks {
		if poolguard.HoldsPooledConnection(mark) {
			t.Error("the panicking plan left a connection mark held")
		}
	}
	if !searchKindScanSlots.TryAcquire(searchKindScanConnections) {
		t.Fatal("the panicking plan retained kind scan slots")
	}
	searchKindScanSlots.Release(searchKindScanConnections)
}
