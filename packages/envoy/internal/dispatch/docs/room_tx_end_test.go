package docs

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// contextEnder ends the context a room writer runs under at one point of the writer's own
// transaction: once the pipeline that queued the statement at names for its document has
// answered. It records the backend that pipeline ran on, which is the writer's connection. pgx
// reports each statement of a pipeline once its answer is read and the pipeline's end after the
// last of them, so the context has ended before the writer's next statement is sent.
type contextEnder struct {
	room   string
	at     func(sql string) bool
	cancel context.CancelFunc

	mu      sync.Mutex
	marked  map[*pgx.Conn]bool
	ended   atomic.Bool
	backend atomic.Uint32
}

func (e *contextEnder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (e *contextEnder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (e *contextEnder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (e *contextEnder) TraceBatchQuery(_ context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	if !e.at(data.SQL) || len(data.Args) == 0 || data.Args[0] != any(e.room) {
		return
	}
	e.mu.Lock()
	e.marked[conn] = true
	e.mu.Unlock()
}

func (e *contextEnder) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	e.mu.Lock()
	marked := e.marked[conn]
	delete(e.marked, conn)
	e.mu.Unlock()
	if marked && e.ended.CompareAndSwap(false, true) {
		e.backend.Store(conn.PgConn().PID())
		e.cancel()
	}
}

// opensTheRoomTx is the statement of the pipeline that opens a room writer's transaction
// (withRoomTx): the document's lock, waited for or tried.
func opensTheRoomTx(sql string) bool {
	return sql == lockRoomTxStatement || sql == tryLockRoomTxStatement
}

// A room writer's transaction holds the document's lock until it ends, so its end - the rollback
// of a transaction its writer did not commit, and the commit of a compaction that passes the lock
// on - is the lock's release, and it runs under a bound of its own (duty.LeaseCall), not under the
// writer's context. A context that has ended sends nothing: the transaction would stay open on
// its connection with the lock, and the pool would then close that connection rather than keep it.
// Here the writer's context ends at a point of its transaction, and the writer still ends that
// transaction: its connection stays in its pool, idle, holding no advisory lock.
func TestARoomWritersTransactionEndsAndKeepsItsConnectionOnceItsCallersContextHasEnded(t *testing.T) {
	t.Parallel()

	setup := func(t *testing.T, at func(sql string) bool) (*PgVersioned, *store.Store, string, context.Context, *contextEnder) {
		t.Helper()
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "# Bounded")
		ctx, cancel := context.WithCancel(context.Background())
		testcleanup.Add(t, cancel)
		ender := &contextEnder{room: artifactID, at: at, cancel: cancel, marked: make(map[*pgx.Conn]bool)}
		return NewPgVersioned(storetest.TracedStore(t, database, ender)), database, artifactID, ctx, ender
	}

	// requireKept requires the writer's connection to be in its pool still, its transaction ended
	// and no advisory lock held. A connection the pool closed is gone from pg_stat_activity, or
	// still inside its transaction while the close is under way, and never idle.
	requireKept := func(t *testing.T, what string, database *store.Store, ender *contextEnder) {
		t.Helper()
		if !ender.ended.Load() {
			t.Fatalf("%s: the writer's context never ended at the point the test names, so nothing here tests its transaction's end", what)
		}
		backend := int64(ender.backend.Load())
		var state string
		var advisory int
		err := database.Pool.QueryRow(context.Background(), `
			select a.state, (select count(*) from pg_locks l where l.pid = a.pid and l.locktype = 'advisory')::int
			from pg_stat_activity a
			where a.pid = $1 and a.datname = current_database()
		`, backend).Scan(&state, &advisory)
		if errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("%s: the writer's connection (backend %d) is gone: its pool closed it rather than keep it", what, backend)
		}
		if err != nil {
			t.Fatalf("%s: read the writer's backend: %v", what, err)
		}
		if state != "idle" {
			t.Fatalf("%s: the writer's connection (backend %d) is %q, want idle: its transaction did not end before its pool took it back", what, backend, state)
		}
		if advisory != 0 {
			t.Fatalf("%s: the writer's connection (backend %d) holds %d advisory locks, want none", what, backend, advisory)
		}
	}

	t.Run("a compaction that waits and has nothing to fold passes the lock it holds", func(t *testing.T) {
		t.Parallel()
		versioned, database, artifactID, ctx, ender := setup(t, opensTheRoomTx)
		result, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
		if err != nil {
			t.Fatalf("the compaction = %v, want nil: it held the document's lock, and giving the lock back is not its caller's to stop", err)
		}
		if result.outcome != compactNothing {
			t.Fatalf("the compaction ended %v, want compactNothing: a document with no stored row has nothing to fold", result.outcome)
		}
		requireKept(t, "the pass of the lock", database, ender)
	})

	t.Run("a compaction that does not wait leaves a busy lock", func(t *testing.T) {
		t.Parallel()
		versioned, database, artifactID, ctx, ender := setup(t, opensTheRoomTx)
		history := newProofHistory(t, 501)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("One.\n"), history.write("One.\n\nTwo.\n"))
		holder, err := database.Pool.Begin(context.Background())
		if err != nil {
			t.Fatalf("begin the holder of the document's lock: %v", err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(context.Background(), lockRoomTxStatement, artifactID); err != nil {
			t.Fatalf("hold the document's lock: %v", err)
		}
		result, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, false)
		if err != nil {
			t.Fatalf("the compaction = %v, want nil with compactBusy", err)
		}
		if result.outcome != compactBusy {
			t.Fatalf("the compaction ended %v, want compactBusy: another holder has the document's lock", result.outcome)
		}
		requireKept(t, "the rollback after a busy lock", database, ender)
	})

	t.Run("a history delete whose context ends before its commit rolls back", func(t *testing.T) {
		t.Parallel()
		versioned, database, artifactID, ctx, ender := setup(t, func(sql string) bool {
			return sql == announceDocumentReplacementStatement
		})
		history := newProofHistory(t, 502)
		appendUpdates(t, NewPgVersioned(database), artifactID, history.write("Kept.\n"))
		err := versioned.Delete(ctx, artifactID)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("the delete = %v, want its commit refused for the ended context", err)
		}
		var stored int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, artifactID).Scan(&stored); err != nil {
			t.Fatalf("count the document's stored updates: %v", err)
		}
		if stored != 1 {
			t.Fatalf("the document holds %d stored updates after a delete that never committed, want its 1", stored)
		}
		requireKept(t, "the rollback of a commit never sent", database, ender)
	})
}
