package docs

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// backendStatement is one SQL statement sent to Postgres, tagged with its backend PID, whether
// the connection was dedicated via set_config('application_name', ...) (Pool.Dedicated), and the
// pool or application_name that identifies where the connection came from.
//
// In store/pool.go, Pool.Rooms sets application_name="dispatch-rooms", Pool.RoomAppends sets
// "dispatch-room-appends", and Pool.Compaction sets "dispatch-compaction". The shared pool
// (store.Open) sets no application_name in RuntimeParams (""), and Pool.Listener also starts with
// "" until Pool.Dedicated runs set_config('application_name', $1, false). So a connection with an
// empty RuntimeParams["application_name"] and no set_config call is recorded as pool "shared".
type backendStatement struct {
	seq       int
	pid       uint32
	conn      *pgx.Conn
	pool      string
	dedicated bool
	sql       string
	args      []any
}

func (s backendStatement) names(room string) bool {
	for _, arg := range s.args {
		if fmt.Sprint(arg) == room {
			return true
		}
	}
	return false
}

type backendLockTracer struct {
	mu          sync.Mutex
	nextSeq     int
	dedicatedAs map[*pgx.Conn]string
	statements  []backendStatement
}

func newBackendLockTracer() *backendLockTracer {
	return &backendLockTracer{dedicatedAs: make(map[*pgx.Conn]string)}
}

func (t *backendLockTracer) recordOne(conn *pgx.Conn, sql string, args []any) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if strings.Contains(strings.ToLower(sql), "set_config('application_name'") && len(args) > 0 {
		t.dedicatedAs[conn] = fmt.Sprint(args[0])
	}
	appName, dedicated := t.dedicatedAs[conn]
	pool := appName
	if !dedicated {
		if cfg := conn.Config(); cfg != nil {
			pool = cfg.RuntimeParams["application_name"]
		}
		if pool == "" {
			pool = "shared"
		}
	}
	var pid uint32
	if pgConn := conn.PgConn(); pgConn != nil {
		pid = pgConn.PID()
	}
	t.nextSeq++
	t.statements = append(t.statements, backendStatement{
		seq:       t.nextSeq,
		pid:       pid,
		conn:      conn,
		pool:      pool,
		dedicated: dedicated,
		sql:       sql,
		args:      slices.Clone(args),
	})
}

func (t *backendLockTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.recordOne(conn, data.SQL, data.Args)
	return ctx
}

func (t *backendLockTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *backendLockTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		t.recordOne(conn, q.SQL, q.Arguments)
	}
	return ctx
}

func (t *backendLockTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t *backendLockTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (t *backendLockTracer) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.statements)
}

func (t *backendLockTracer) since(mark int) []backendStatement {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Clone(t.statements[mark:])
}

func isSessionAdvisoryLockSQL(sql string) bool {
	lower := strings.ToLower(sql)
	return strings.Contains(lower, "pg_advisory_lock(") || strings.Contains(lower, "pg_try_advisory_lock(")
}

func isBeginSQL(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "begin")
}

func isCommitSQL(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "commit")
}

func isRollbackSQL(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "rollback")
}

// writeSQL matches a statement that writes rows: an insert, an update or a delete, alone or as a
// data-modifying CTE.
var writeSQL = regexp.MustCompile(`(?i)\b(insert\s+into|delete\s+from|update\s+\w+(\s+\w+)?\s+set)\b`)

// transactionEnd is the first `commit` or `rollback` in rest, the statements a connection sent
// after one of its own, or "<none>" where it sent neither.
func transactionEnd(rest []backendStatement) string {
	for _, s := range rest {
		if isCommitSQL(s.sql) || isRollbackSQL(s.sql) {
			return strings.TrimSpace(s.sql)
		}
	}
	return "<none>"
}

func oneLine(sql string) string {
	return strings.Join(strings.Fields(sql), " ")
}

func assertNoPooledSessionLock(t *testing.T, what string, stmts []backendStatement) {
	t.Helper()
	for _, s := range stmts {
		if !s.dedicated && isSessionAdvisoryLockSQL(s.sql) {
			t.Fatalf("%s: pooled connection (pool=%q pid=%d) sent session advisory lock: %s", what, s.pool, s.pid, strings.TrimSpace(s.sql))
		}
	}
}

// assertSingleTxWriterLock asserts, for one single-transaction room writer:
// no session advisory lock on any pooled connection; the writer takes pg_advisory_xact_lock
// (or pg_try_advisory_xact_lock when wantTry is true) as the very first statement after `begin`
// on a connection of wantPool; and every write that names the room is sent on that connection
// after that lock and before the `commit` of the lock's transaction. A transaction that sends
// statements under the lock and commits writes the room in them; one that commits at once after
// the lock passes the lock on (passRoomLock) and writes nothing.
func assertSingleTxWriterLock(t *testing.T, what string, stmts []backendStatement, room, wantPool string, wantTry bool) {
	t.Helper()
	assertNoPooledSessionLock(t, what, stmts)
	wantFn := "pg_advisory_xact_lock(hashtext("
	if wantTry {
		wantFn = "pg_try_advisory_xact_lock(hashtext("
	}
	byBackend := make(map[*pgx.Conn][]backendStatement)
	for _, s := range stmts {
		byBackend[s.conn] = append(byBackend[s.conn], s)
	}
	found := false
	for _, seq := range byBackend {
		// lockedAt is the index in seq of the lock whose transaction is open, -1 while none is;
		// wrote is whether that transaction has written the room yet.
		lockedAt, wrote := -1, false
		for i, s := range seq {
			switch {
			case strings.Contains(strings.ToLower(s.sql), wantFn) && s.names(room):
				if s.dedicated || s.pool != wantPool {
					t.Fatalf("%s: %s ran on pool=%q dedicated=%t (pid=%d), want pooled connection on %q",
						what, wantFn, s.pool, s.dedicated, s.pid, wantPool)
				}
				if i == 0 || !isBeginSQL(seq[i-1].sql) {
					prev := "<none>"
					if i > 0 {
						prev = strings.TrimSpace(seq[i-1].sql)
					}
					t.Fatalf("%s: %s on pool=%q pid=%d was preceded by %q, want `begin` as the immediately preceding statement",
						what, wantFn, s.pool, s.pid, prev)
				}
				found = true
				lockedAt, wrote = i, false
			case isCommitSQL(s.sql) || isRollbackSQL(s.sql):
				if lockedAt >= 0 && isCommitSQL(s.sql) && i > lockedAt+1 && !wrote {
					t.Fatalf("%s: the transaction that took %s on pool=%q pid=%d sent %d statements under it and committed no write of room %s",
						what, wantFn, s.pool, s.pid, i-lockedAt-1, room)
				}
				lockedAt = -1
			case writeSQL.MatchString(s.sql) && s.names(room):
				if lockedAt < 0 {
					t.Fatalf("%s: write %q on pool=%q pid=%d was sent outside a transaction that holds %s, want every write of room %s after that lock and before its transaction's commit",
						what, oneLine(s.sql), s.pool, s.pid, wantFn, room)
				}
				if end := transactionEnd(seq[i+1:]); !isCommitSQL(end) {
					t.Fatalf("%s: write %q on pool=%q pid=%d was followed by %q, want the `commit` of the transaction that took %s",
						what, oneLine(s.sql), s.pool, s.pid, end, wantFn)
				}
				wrote = true
			}
		}
	}
	if !found {
		t.Fatalf("%s: saw no %s for room %s on pool %q", what, wantFn, room, wantPool)
	}
}

func countPruneBackends(t *testing.T, database *store.Store, appNamePrefix string) (int, []string) {
	t.Helper()
	rows, err := database.Pool.Query(testwait.Context(t), `
		select application_name
		from pg_stat_activity
		where datname = current_database() and application_name like $1
	`, appNamePrefix+"%")
	if err != nil {
		t.Fatalf("query pg_stat_activity for %q: %v", appNamePrefix, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect pg_stat_activity names: %v", err)
	}
	return len(names), names
}

func waitForNoPruneBackends(t *testing.T, database *store.Store, appName string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("dedicated prune backend %q to be gone from pg_stat_activity", appName), func() (int, bool) {
		n, _ := countPruneBackends(t, database, appName)
		return n, n == 0
	})
}

// statementsOfSecondPrune is what stmts, traced from before the first of two prunes started, hold
// of the second, on the document doc2: each statement that names doc2, and each one on a prune
// connection (wantApp) other than the first such connection, which is the first prune's.
func statementsOfSecondPrune(stmts []backendStatement, wantApp, doc2 string) []string {
	var first *pgx.Conn
	var sent []string
	for _, s := range stmts {
		onPrune := s.dedicated && s.pool == wantApp
		if onPrune && first == nil {
			first = s.conn
		}
		if s.names(doc2) || (onPrune && s.conn != first) {
			sent = append(sent, strings.TrimSpace(s.sql))
		}
	}
	return sent
}

// waitsForPruneSlot reports whether the goroutine with this id waits for the process's prune slot,
// with its trace: its state is a select and its innermost frame outside the runtime is
// holdPruneRoom, whose one select is the wait for that slot. A prune past the slot is in
// Pool.Dedicated or later, whose frames stand above holdPruneRoom's.
func waitsForPruneSlot(id uint64) (string, bool) {
	header := fmt.Sprintf("goroutine %d ", id)
	for _, trace := range goroutinetest.Traces() {
		if !strings.HasPrefix(trace, header) {
			continue
		}
		state, frames, _ := strings.Cut(trace, "\n")
		if !strings.Contains(state, " [select") {
			return trace, false
		}
		for frame := range strings.Lines(frames) {
			if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "runtime.") {
				continue
			}
			return trace, strings.Contains(frame, ".(*PgVersioned).holdPruneRoom(")
		}
		return trace, false
	}
	return "", false
}

// parkedUpdate is bytes of a document of its own, which the room never applied: what a commit
// parks and storeParked stores on its own (AppendParkedUpdate).
func parkedUpdate(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	text := other.GetText("parked")
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	atBase := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 4, " parked", nil) })
	return crdt.EncodeStateAsUpdateV1(other, atBase)
}

// TestNoRoomWriterHoldsASessionLockOnAPooledConnection:
// every single-transaction room writer takes a transaction advisory lock as the first statement
// after `begin` on its pool (try form for a compaction that does not wait) and sends its writes of
// the room after that lock and before that transaction's commit, no room writer holds a session
// advisory lock on a pooled connection, and PruneAfter runs on a dedicated connection named
// `dispatch-prune <processID>` behind a capacity-1 semaphore and closes it when done.
func TestNoRoomWriterHoldsASessionLockOnAPooledConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	setupTraced := func(t *testing.T, updates int) (*store.Store, *Service, *PgVersioned, *backendLockTracer, string) {
		t.Helper()
		base := storetest.Open(t)
		tracer := newBackendLockTracer()
		traced := storetest.TracedStore(t, base, tracer)
		artifactID := createDocument(t, traced, "Line 1.\n")
		deps := testServiceDeps(traced)
		deps.Settle = time.Hour
		service := New(deps)
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		versioned := service.persistence.(*PgVersioned)
		history := newProofHistory(t, 301)
		seeded := make([][]byte, 0, updates)
		for i := range updates {
			seeded = append(seeded, history.write(fmt.Sprintf("Paragraph %d.\n", i+1)))
		}
		appendUpdates(t, versioned, artifactID, seeded...)
		return traced, service, versioned, tracer, artifactID
	}

	t.Run("snapshot", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 1)
		state := newProofHistory(t, 302).write("Snapshot.\n")
		mark := tracer.mark()
		if _, err := versioned.CaptureSnapshot(ctx, artifactID, "snap", state); err != nil {
			t.Fatalf("CaptureSnapshot: %v", err)
		}
		assertSingleTxWriterLock(t, "snapshot", tracer.since(mark), artifactID, "shared", false)
	})

	t.Run("history delete", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 1)
		mark := tracer.mark()
		if err := versioned.Delete(ctx, artifactID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		assertSingleTxWriterLock(t, "history delete", tracer.since(mark), artifactID, "shared", false)
	})

	t.Run("prune", func(t *testing.T) {
		traced, service, versioned, tracer, artifactID := setupTraced(t, 2)
		wantApp := "dispatch-prune " + service.ProcessID()
		state := newProofHistory(t, 303).write("Paragraph 1.\n")
		mark := tracer.mark()
		if err := versioned.PruneAfter(ctx, artifactID, persistence.Version(1), state); err != nil {
			t.Fatalf("PruneAfter: %v", err)
		}
		stmts := tracer.since(mark)
		assertNoPooledSessionLock(t, "prune", stmts)

		var sawPruneLock, sawPruneUnlock bool
		for _, s := range stmts {
			if !s.names(artifactID) {
				continue
			}
			if !s.dedicated || s.pool != wantApp {
				t.Fatalf("prune statement %q ran on pool=%q dedicated=%t (pid=%d), want dedicated connection %q",
					strings.TrimSpace(s.sql), s.pool, s.dedicated, s.pid, wantApp)
			}
			lower := strings.ToLower(s.sql)
			if strings.Contains(lower, "pg_advisory_lock(hashtext(") {
				sawPruneLock = true
			}
			if strings.Contains(lower, "pg_advisory_unlock(hashtext(") {
				sawPruneUnlock = true
			}
		}
		if !sawPruneLock || !sawPruneUnlock {
			t.Fatalf("prune on %q: sawLock=%t sawUnlock=%t, want both on dedicated connection", wantApp, sawPruneLock, sawPruneUnlock)
		}
		waitForNoPruneBackends(t, traced, wantApp)
	})

	t.Run("browser batch", func(t *testing.T) {
		traced, service, _, tracer, artifactID := setupTraced(t, 1)
		server := newTestServer(t, service)
		peer := connectWriter(t, server.URL, artifactID, "alice")
		if err := peer.WaitForText(peerMarkdown, "Paragraph 1.\n", roomWait(t)); err != nil {
			t.Fatalf("wait for peer sync: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)

		headBefore := storedHead(t, traced, artifactID)
		mark := tracer.mark()
		typeOver(t, peer, "Paragraph 1.", "Paragraph 1 edited.")
		testwait.Until(t, "browser batch to append past head", func() (int64, bool) {
			h := storedHead(t, traced, artifactID)
			return h, h > headBefore
		})
		waitForLandedAppends(t, service, artifactID)
		assertSingleTxWriterLock(t, "browser batch", tracer.since(mark), artifactID, "dispatch-room-appends", false)
	})

	t.Run("append of given updates", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 1)
		update := newProofHistory(t, 304).write("Given update.\n")
		mark := tracer.mark()
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID, []BrowserUpdate{{Update: update, ContentChanged: true}}); err != nil {
			t.Fatalf("AppendUpdatesWithCredit: %v", err)
		}
		assertSingleTxWriterLock(t, "append of given updates", tracer.since(mark), artifactID, "dispatch-room-appends", false)
	})

	t.Run("parked append", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 1)
		parked := parkedUpdate(305)

		mark := tracer.mark()
		if _, err := versioned.AppendParkedUpdate(ctx, artifactID, parked); err != nil {
			t.Fatalf("AppendParkedUpdate: %v", err)
		}
		assertSingleTxWriterLock(t, "parked append", tracer.since(mark), artifactID, "dispatch-room-appends", false)
	})

	t.Run("compaction that does not wait", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 2)
		mark := tracer.mark()
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, false)
		if err != nil || res.outcome != compactCompacted {
			t.Fatalf("compactRoom(wait=false) = (%+v, %v), want compactCompacted", res, err)
		}
		assertSingleTxWriterLock(t, "compaction that does not wait", tracer.since(mark), artifactID, "dispatch-compaction", true)
	})

	t.Run("compaction that waits", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 2)
		mark := tracer.mark()
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
		if err != nil || res.outcome != compactCompacted {
			t.Fatalf("compactRoom(wait=true) = (%+v, %v), want compactCompacted", res, err)
		}
		assertSingleTxWriterLock(t, "compaction that waits", tracer.since(mark), artifactID, "dispatch-compaction", false)
	})

	t.Run("passRoomLock with nothing to fold", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := setupTraced(t, 1)
		mark := tracer.mark()
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
		if err != nil || res.outcome != compactNothing {
			t.Fatalf("compactRoom(nothing to fold, wait=true) = (%+v, %v), want compactNothing", res, err)
		}
		assertSingleTxWriterLock(t, "passRoomLock with nothing to fold", tracer.since(mark), artifactID, "dispatch-compaction", false)
	})

	t.Run("two prunes of two documents at once", func(t *testing.T) {
		traced, service, versioned, tracer, doc1 := setupTraced(t, 2)
		doc2 := createDocument(t, traced, "Doc 2.\n")
		h2 := newProofHistory(t, 306)
		appendUpdates(t, versioned, doc2, h2.write("Doc2 line 1.\n"), h2.write("Doc2 line 2.\n"))
		wantApp := "dispatch-prune " + service.ProcessID()

		// Hold FOR UPDATE on doc1's row above target=1 so prune 1 commits tx 1 and parks inside tx 2.
		holderConn, err := traced.Pool.Listener(ctx)
		if err != nil {
			t.Fatalf("open holder connection: %v", err)
		}
		testcleanup.Add(t, func() { _ = holderConn.Close(context.Background()) })
		holderTx, err := holderConn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin holder tx: %v", err)
		}
		testcleanup.Add(t, func() { _ = holderTx.Rollback(context.Background()) })
		var v int64
		if err := holderTx.QueryRow(ctx, `
			select version from doc_updates where artifact_id = $1 and version > 1 for update
		`, doc1).Scan(&v); err != nil {
			t.Fatalf("lock doc1 update above target: %v", err)
		}
		holderPID := int32(holderConn.PgConn().PID())

		mark := tracer.mark()
		state1 := newProofHistory(t, 307).write("Paragraph 1.\n")
		state2 := newProofHistory(t, 308).write("Doc2 line 1.\n")
		prune1Err := make(chan error, 1)
		prune2Err := make(chan error, 1)
		go func() {
			prune1Err <- versioned.PruneAfter(ctx, doc1, persistence.Version(1), state1)
		}()
		testwait.Until(t, "first prune tx 2 to wait on holder's row lock on doc_updates", func() (int, bool) {
			var waiters int
			if err := traced.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity
				where datname = current_database()
				  and `+lockwaittest.WaitingOn("transactionid")+`
				  and array_position(pg_blocking_pids(pid), $1) is not null
				  and query ilike '%delete from doc_updates%'
			`, holderPID).Scan(&waiters); err != nil {
				t.Fatalf("read first prune waiter: %v", err)
			}
			return waiters, waiters >= 1
		})

		// While prune 1 is parked in tx 2 holding the process's one prune slot, prune 2 on a second
		// document must wait for that slot in holdPruneRoom and send nothing. That wait is a
		// goroutine's and no statement's, so it is read from prune 2's own goroutine trace
		// (goroutinetest), found by its id; a prune 2 that gets a connection of its own or
		// returns while prune 1 still holds the slot fails here.
		prune2Goroutine := make(chan uint64, 1)
		go func() {
			prune2Goroutine <- goroutinetest.ID()
			prune2Err <- versioned.PruneAfter(ctx, doc2, persistence.Version(1), state2)
		}()
		prune2ID := testwait.Receive(t, "the second prune's goroutine to start", prune2Goroutine)
		testwait.Until(t, "the second prune to wait for the process's prune slot while the first holds it", func() (string, bool) {
			if len(prune2Err) > 0 {
				t.Fatalf("the second prune returned (%v) while the first held the process's one prune slot", <-prune2Err)
			}
			if sent := statementsOfSecondPrune(tracer.since(mark), wantApp, doc2); len(sent) > 0 {
				t.Fatalf("the second prune sent %q while the first held the process's one prune slot", sent)
			}
			return waitsForPruneSlot(prune2ID)
		})

		// Released, prune 1 finishes and gives back the slot; prune 2 then takes it and finishes,
		// on a connection that opened after prune 1's last statement (the spans below).
		if err := holderTx.Rollback(ctx); err != nil {
			t.Fatalf("release doc1 holder lock: %v", err)
		}
		if err := testwait.Receive(t, "first prune to finish", prune1Err); err != nil {
			t.Fatalf("first prune: %v", err)
		}
		if err := testwait.Receive(t, "second prune to finish once the first gave back the slot", prune2Err); err != nil {
			t.Fatalf("second prune: %v", err)
		}

		stmts := tracer.since(mark)
		assertNoPooledSessionLock(t, "two prunes", stmts)

		// Verify both prunes ran on dedicated dispatch-prune backends whose lifetimes did not overlap.
		type span struct{ first, last int }
		spans := make(map[*pgx.Conn]span)
		for _, s := range stmts {
			if !s.dedicated || s.pool != wantApp {
				continue
			}
			cur, ok := spans[s.conn]
			if !ok {
				spans[s.conn] = span{first: s.seq, last: s.seq}
			} else {
				cur.last = s.seq
				spans[s.conn] = cur
			}
		}
		if len(spans) != 2 {
			t.Fatalf("distinct dedicated %q connections used for two prunes = %d, want 2", wantApp, len(spans))
		}
		ordered := slices.Collect(maps.Values(spans))
		if ordered[0].first > ordered[1].first {
			ordered[0], ordered[1] = ordered[1], ordered[0]
		}
		if ordered[1].first <= ordered[0].last {
			t.Fatalf("two concurrent prunes overlapped on dedicated connections: first=[%d..%d], second=[%d..%d]; semaphore must hold at most one prune backend at a time",
				ordered[0].first, ordered[0].last, ordered[1].first, ordered[1].last)
		}
		waitForNoPruneBackends(t, traced, wantApp)
	})
}

// waitForAdvisoryLockWaiter waits until a backend of the test's own database waits on an advisory
// lock (lockwaittest.WaitingOn, read from pg_locks, which docs/testing.md's "A test reads a lock
// wait from pg_locks" requires), or until the writer has answered on done, which it leaves there
// for its caller to read. Each writer heldOff runs holds a database of its own with no service on
// it, so the only session that can be waiting on an advisory lock of it is that writer, and a
// writer that answers first waited on no lock of the document.
func waitForAdvisoryLockWaiter(t *testing.T, database *store.Store, what string, done <-chan error) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		if len(done) > 0 {
			return -1, true
		}
		var waiting int
		// Not testwait.Context: a read under it fails at the give-up before the wait can name what
		// it waited for.
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
		`).Scan(&waiting); err != nil {
			t.Fatalf("read the sessions waiting on an advisory lock: %v", err)
		}
		return waiting, waiting > 0
	})
}

// waitForRoomBatchOnDocumentLock waits until a connection of the room-appends pool, the one a
// room's batch runs on, waits for artifactID's own lock, hashtext(artifactID), which the build
// before holds (holdDocumentLock), or until ended reports that the batch got past that lock
// without waiting on it. A service runs beside the batch on the database, and its other writers,
// a settlement or a compaction, take advisory locks too, so a waiter on any advisory lock need not
// be the batch. The wait is read from pg_locks by the lock's key, split as pg_locks splits a
// one-key advisory lock: classid its high 32 bits, objid its low 32, objsubid 1.
func waitForRoomBatchOnDocumentLock(t *testing.T, database *store.Store, artifactID string, ended func() bool) {
	t.Helper()
	testwait.Until(t, "the room's batch to wait on the build before's lock", func() (int, bool) {
		if ended() {
			return -1, true
		}
		var waiting int
		// Not testwait.Context: a read under it fails at the give-up before the wait can name what
		// it waited for.
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = 'dispatch-room-appends'
			  and l.locktype = 'advisory' and not l.granted and l.objsubid = 1
			  and l.classid::bigint = ((hashtext($1)::bigint >> 32) & 4294967295)
			  and l.objid::bigint = (hashtext($1)::bigint & 4294967295)
		`, artifactID).Scan(&waiting); err != nil {
			t.Fatalf("read the room-appends sessions waiting on the document's lock: %v", err)
		}
		return waiting, waiting > 0
	})
}

// TestTheBuildBeforesSessionLockHoldsOffEveryRoomWriter: the
// lock key is the one the build before this one takes, hashtext(room), so the two builds exclude
// each other while they serve one database. The test holds that build's own statement,
// `select pg_advisory_lock(hashtext($1))`, on a connection of its own (holdDocumentLock). Every
// room writer of this build that waits for the lock then queues on it and finishes once it is let
// go, whatever form of the lock it takes; the one writer that does not wait, a compaction with
// wait false, answers compactBusy at once and leaves every row as it was stored, and a new
// attempt once the lock is let go compacts.
func TestTheBuildBeforesSessionLockHoldsOffEveryRoomWriter(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	// seedDocument is a document of its own database with updates stored updates past its seed.
	seedDocument := func(t *testing.T, client crdt.ClientID, updates int) (*store.Store, *PgVersioned, string) {
		t.Helper()
		database := storetest.Open(t)
		versioned := NewPgVersioned(database)
		artifactID := createDocument(t, database, "Line 1.\n")
		history := newProofHistory(t, client)
		seeded := make([][]byte, 0, updates)
		for i := range updates {
			seeded = append(seeded, history.write(fmt.Sprintf("Paragraph %d.\n", i+1)))
		}
		appendUpdates(t, versioned, artifactID, seeded...)
		return database, versioned, artifactID
	}

	// heldOff runs the writer while the test holds the build before's lock on the document: it
	// must queue on that lock, answer nothing while it is held, and finish once it is let go.
	heldOff := func(t *testing.T, database *store.Store, artifactID, what string, run func() error) {
		t.Helper()
		release := holdDocumentLock(t, database, artifactID)
		done := make(chan error, 1)
		go func() { done <- run() }()
		waitForAdvisoryLockWaiter(t, database, what+" to wait on the build before's lock", done)
		select {
		case err := <-done:
			t.Fatalf("%s answered %v while the build before held the document's lock: it waited on no lock of the document", what, err)
		default:
		}
		release()
		if err := testwait.Receive(t, what+" to finish once the build before's lock was let go", done); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}

	t.Run("snapshot", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 321, 1)
		state := newProofHistory(t, 322).write("Snapshot.\n")
		heldOff(t, database, artifactID, "the snapshot", func() error {
			_, err := versioned.CaptureSnapshot(ctx, artifactID, "snap", state)
			return err
		})
	})

	t.Run("history delete", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 323, 1)
		heldOff(t, database, artifactID, "the history delete", func() error {
			return versioned.Delete(ctx, artifactID)
		})
	})

	t.Run("prune", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 324, 2)
		state := newProofHistory(t, 325).write("Paragraph 1.\n")
		heldOff(t, database, artifactID, "the prune", func() error {
			return versioned.PruneAfter(ctx, artifactID, persistence.Version(1), state)
		})
	})

	t.Run("append of given updates", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 326, 1)
		update := newProofHistory(t, 327).write("Given update.\n")
		heldOff(t, database, artifactID, "the append of given updates", func() error {
			_, err := versioned.AppendUpdatesWithCredit(ctx, artifactID, []BrowserUpdate{{Update: update, ContentChanged: true}})
			return err
		})
	})

	t.Run("parked append", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 328, 1)
		parked := parkedUpdate(329)
		heldOff(t, database, artifactID, "the parked append", func() error {
			_, err := versioned.AppendParkedUpdate(ctx, artifactID, parked)
			return err
		})
	})

	t.Run("compaction that waits", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 330, 2)
		heldOff(t, database, artifactID, "the compaction that waits", func() error {
			res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
			if err == nil && res.outcome != compactCompacted {
				return fmt.Errorf("compactRoom(wait=true) = %+v, want compactCompacted", res)
			}
			return err
		})
	})

	t.Run("passRoomLock with nothing to fold", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 331, 1)
		heldOff(t, database, artifactID, "the compaction with nothing to fold", func() error {
			res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
			if err == nil && res.outcome != compactNothing {
				return fmt.Errorf("compactRoom(nothing to fold, wait=true) = %+v, want compactNothing", res)
			}
			return err
		})
	})

	t.Run("browser batch", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, "Line 1.\n")
		deps := testServiceDeps(database)
		deps.Settle = time.Hour
		service := New(deps)
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		versioned := service.persistence.(*PgVersioned)
		if _, err := versioned.AppendUpdate(ctx, artifactID, newProofHistory(t, 332).write("Paragraph 1.\n")); err != nil {
			t.Fatalf("seed the document: %v", err)
		}
		server := newTestServer(t, service)
		peer := connectWriter(t, server.URL, artifactID, "alice")
		if err := peer.WaitForText(peerMarkdown, "Paragraph 1.\n", roomWait(t)); err != nil {
			t.Fatalf("wait for peer sync: %v", err)
		}
		waitForLandedAppends(t, service, artifactID)

		head := storedHead(t, database, artifactID)
		release := holdDocumentLock(t, database, artifactID)
		typeOver(t, peer, "Paragraph 1.", "Paragraph 1 edited.")
		ended := func() bool {
			return storedHead(t, database, artifactID) != head || service.roomFailure(artifactID) != nil
		}
		waitForRoomBatchOnDocumentLock(t, database, artifactID, ended)
		if moved := storedHead(t, database, artifactID); moved != head {
			t.Fatalf("the room stored version %d while the build before held the document's lock, want nothing past %d", moved, head)
		}
		if err := service.roomFailure(artifactID); err != nil {
			t.Fatalf("the room failed while the build before held the document's lock, want its batch waiting on that lock: %v", err)
		}
		release()
		testwait.Until(t, "the room's batch to store its updates once the build before's lock was let go", func() (int64, bool) {
			stored := storedHead(t, database, artifactID)
			return stored, stored > head
		})
	})

	t.Run("compaction that does not wait", func(t *testing.T) {
		database, versioned, artifactID := seedDocument(t, 333, 2)
		before := storedRows(t, database, artifactID)
		release := holdDocumentLock(t, database, artifactID)
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, false)
		if err != nil || res.outcome != compactBusy {
			t.Fatalf("compactRoom(wait=false) under the build before's lock = (%+v, %v), want compactBusy", res, err)
		}
		requireRowsAsStored(t, database, artifactID, before)
		release()
		res, err = versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, false)
		if err != nil || res.outcome != compactCompacted {
			t.Fatalf("compactRoom(wait=false) once the lock was let go = (%+v, %v), want compactCompacted", res, err)
		}
	})
}
