//go:build testhooks

package dependencies_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

type parkedMark struct{}

type stoppedMark struct{}

var waitsForLock = regexp.MustCompile(`(?i)\bpg_advisory_(xact_)?lock(_shared)?\(|\bfor (no key )?update\b|\bfor (key )?share\b`)

type lockWait struct {
	sql   string
	noted bool
}

type lockWaits struct {
	mu          sync.Mutex
	open        map[uint32][]lockWait
	beforeTrees []lockWait
}

func (waits *lockWaits) add(ctx context.Context, pid uint32, sql string) {
	waits.mu.Lock()
	defer waits.mu.Unlock()
	if strings.HasPrefix(sql, "begin") {
		waits.open[pid] = nil
	}
	if waitsForLock.MatchString(sql) {
		waits.open[pid] = append(waits.open[pid], lockWait{strings.Join(strings.Fields(sql), " "), core.IsDependencyWriteForTest(ctx)})
	}
	if takesATree(sql) {
		waits.beforeTrees = append(waits.beforeTrees, waits.open[pid]...)
		waits.open[pid] = nil
	}
}

type writing struct {
	waits   lockWaits
	stops   func(sql string, args []any) bool
	stopped atomic.Bool
	backend atomic.Uint32
	arrived chan uint32
	resume  func()
	resumed chan struct{}
	answer  chan *httptest.ResponseRecorder
}

func appendsEvent(sql string, _ []any) bool { return strings.Contains(sql, "insert into events") }

var takesATreeInATurn = regexp.MustCompile(fmt.Sprintf(`advisory_xact_lock(_shared)?\(%d, `, advisorystore.DependencyTreeLockNamespace))

func takesATree(sql string) bool {
	return strings.Contains(sql, "select pg_catalog.pg_advisory_xact_lock") || takesATreeInATurn.MatchString(sql)
}

func holdsItsTrees() func(string, []any) bool {
	tookTrees := false
	return func(sql string, _ []any) bool {
		tookTrees = tookTrees || takesATree(sql)
		return tookTrees && strings.HasPrefix(sql, "release savepoint")
	}
}

func start(t *testing.T, handler http.Handler, request *http.Request, stops func(string, []any) bool) *writing {
	t.Helper()
	w := &writing{waits: lockWaits{open: map[uint32][]lockWait{}}, stops: stops, arrived: make(chan uint32, 1), resumed: make(chan struct{}), answer: make(chan *httptest.ResponseRecorder, 1)}
	w.resume = sync.OnceFunc(func() { close(w.resumed) })
	t.Cleanup(w.resume)
	request = request.WithContext(context.WithValue(request.Context(), parkedMark{}, w))
	go func() {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		w.answer <- response
	}()
	return w
}

func (w *writing) arrives(t *testing.T) uint32 {
	t.Helper()
	select {
	case pid := <-w.arrived:
		return pid
	case early := <-w.answer:
		t.Fatalf("the write answered %d %s before it reached its statement", early.Code, early.Body)
	case <-testwait.Context(t).Done():
		t.Fatal("the write never reached its statement")
	}
	return 0
}

func (w *writing) reaches(t *testing.T, step <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-step:
	case early := <-w.answer:
		t.Fatalf("the write answered %d %s before it reached %s", early.Code, early.Body, what)
	case <-testwait.Context(t).Done():
		t.Fatalf("the write never reached %s", what)
	}
}

func (w *writing) waitsBehind(t *testing.T, database *store.Store, by holder) {
	t.Helper()
	testwait.Eventually(t, "the write to wait for a lock of the holder", func() bool {
		select {
		case early := <-w.answer:
			t.Fatalf("the write answered %d %s before it waited for the holder", early.Code, early.Body)
		default:
		}
		var waits bool
		if err := database.Pool.QueryRow(context.Background(), `select $1::int = any(pg_blocking_pids($2::int))`, by.backend, w.backend.Load()).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
}

func (w *writing) answers(t *testing.T) *httptest.ResponseRecorder {
	t.Helper()
	w.resume()
	return testwait.Receive(t, "the write to answer", w.answer)
}

type holder struct {
	tx      pgx.Tx
	backend uint32
}

func (h holder) release(t *testing.T) {
	t.Helper()
	if err := h.tx.Rollback(t.Context()); err != nil {
		t.Fatalf("let the lock go: %v", err)
	}
}

func hold(t *testing.T, database *store.Store, take func(context.Context, pgx.Tx) error) holder {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := take(t.Context(), tx); err != nil {
		t.Fatalf("take the lock that the test holds: %v", err)
	}
	return holder{tx: tx, backend: tx.Conn().PgConn().PID()}
}

func holdTree(t *testing.T, database *store.Store, root string) holder {
	t.Helper()
	return hold(t, database, exclusive(root).take)
}

type parkingTracer struct{}

func (parkingTracer) mark(ctx context.Context, conn *pgx.Conn, sql string, args []any) context.Context {
	w, _ := ctx.Value(parkedMark{}).(*writing)
	if w == nil {
		return ctx
	}
	pid := conn.PgConn().PID()
	w.waits.add(ctx, pid, sql)
	if strings.HasPrefix(sql, "begin") {
		w.backend.Store(pid)
	}
	if w.stops != nil && w.stops(sql, args) && !w.stopped.Swap(true) {
		return context.WithValue(ctx, stoppedMark{}, pid)
	}
	return ctx
}

func (parkingTracer) park(ctx context.Context) {
	pid, stopped := ctx.Value(stoppedMark{}).(uint32)
	if !stopped {
		return
	}
	w := ctx.Value(parkedMark{}).(*writing)
	w.arrived <- pid
	select {
	case <-w.resumed:
	case <-ctx.Done():
	}
}

func (r parkingTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.mark(ctx, conn, data.SQL, data.Args)
}

func (r parkingTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	r.park(ctx)
}

func (r parkingTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		ctx = r.mark(ctx, conn, queued.SQL, queued.Arguments)
	}
	return ctx
}

func (parkingTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r parkingTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	r.park(ctx)
}
