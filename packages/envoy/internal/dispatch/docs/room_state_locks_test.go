package docs

import (
	"context"
	"errors"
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

	"github.com/sjawhar/envoy/internal/dispatch/docs/roomowner"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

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

func opensATake(sql string) bool {
	line := oneLine(sql)
	return line == oneLine(store.SaveStatementTimeout) || line == oneLine(store.LiftDefaultStatementTimeout+", clock_timestamp()") ||
		line == "select clock_timestamp()"
}

func isTransactionDeadline(sql string) bool {
	return oneLine(sql) == oneLine(store.LimitTransactionToDeadlineQuery)
}

func isLockWaitSetting(sql string) bool {
	return opensATake(sql) || oneLine(sql) == oneLine(store.RestoreStatementTimeout)
}

func isCommitSQL(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "commit")
}

func isRollbackSQL(sql string) bool {
	return strings.EqualFold(strings.TrimSpace(sql), "rollback")
}

var writeSQL = regexp.MustCompile(`(?i)\b(insert\s+into|delete\s+from|update\s+\w+(\s+\w+)?\s+set)\b`)

var ownershipSQL = regexp.MustCompile(`(?i)\bowner\b`)

func ownershipWritesAlone(t *testing.T, what string, stmts []backendStatement, room string) int {
	t.Helper()
	open, writes := make(map[*pgx.Conn]bool), 0
	for _, s := range stmts {
		switch {
		case isBeginSQL(s.sql):
			open[s.conn] = true
		case isCommitSQL(s.sql) || isRollbackSQL(s.sql):
			open[s.conn] = false
		case ownershipSQL.MatchString(s.sql) && writeSQL.MatchString(s.sql) && s.names(room):
			if open[s.conn] {
				t.Fatalf("%s: ownership write %q on pool=%q pid=%d ran inside a transaction, want it alone: it would hold the row that an append waits for under the document's lock",
					what, oneLine(s.sql), s.pool, s.pid)
			}
			writes++
		}
	}
	return writes
}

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

func assertSingleTxWriterLock(t *testing.T, what string, stmts []backendStatement, room, wantPool string, wantTry bool) {
	t.Helper()
	ownershipWritesAlone(t, what, stmts, room)
	assertRoomTxWriterLock(t, what, stmts, room, wantPool, wantTry, wantPool == "dispatch-compaction")
}

func assertRoomTxWriterLock(t *testing.T, what string, stmts []backendStatement, room, wantPool string, wantTry, wantOwnership bool) {
	t.Helper()
	assertNoPooledSessionLock(t, what, stmts)
	wantLock := oneLine(queuedStatement(advisorystore.LockDocumentRoom("", advisorystore.Exclusive, advisorystore.Transaction)))
	if wantTry {
		wantLock = oneLine(queuedStatement(advisorystore.LockDocumentRoom("", advisorystore.Tried, advisorystore.Transaction)))
	}
	byBackend := make(map[*pgx.Conn][]backendStatement)
	for _, s := range stmts {
		byBackend[s.conn] = append(byBackend[s.conn], s)
	}
	found := false
	for _, seq := range byBackend {
		lockedAt, under, wrote, checked := -1, 0, false, false
		for i, s := range seq {
			switch {
			case strings.EqualFold(oneLine(s.sql), wantLock) && len(s.args) == 1 && s.args[0] == room:
				if s.dedicated || s.pool != wantPool {
					t.Fatalf("%s: %s ran on pool=%q dedicated=%t (pid=%d), want pooled connection on %q",
						what, wantLock, s.pool, s.dedicated, s.pid, wantPool)
				}
				opened, deadline := i-1, false
				for opened >= 0 && (opensATake(seq[opened].sql) || isTransactionDeadline(seq[opened].sql)) {
					deadline = deadline || isTransactionDeadline(seq[opened].sql)
					opened--
				}
				if opened < 0 || !isBeginSQL(seq[opened].sql) {
					prev := "<none>"
					if opened >= 0 {
						prev = strings.TrimSpace(seq[opened].sql)
					}
					t.Fatalf("%s: %s on pool=%q pid=%d was preceded by %q, want `begin` before it, with nothing between but the statements the registry sends before a take (advisorystore.Batch.Send) and a compaction's transaction deadline",
						what, wantLock, s.pool, s.pid, prev)
				}
				if wantDeadline := wantPool == "dispatch-compaction"; deadline != wantDeadline {
					t.Fatalf("%s: %s on pool=%q pid=%d: transaction deadline between `begin` and the lock = %t, want %t (only compaction bounds its transaction, by store.ServerTransactionBound)",
						what, wantLock, s.pool, s.pid, deadline, wantDeadline)
				}
				found = true
				lockedAt, under, wrote, checked = i, 0, false, false
			case isCommitSQL(s.sql) || isRollbackSQL(s.sql):
				if lockedAt >= 0 && isCommitSQL(s.sql) && under > 0 && !wrote {
					t.Fatalf("%s: the transaction that took %s on pool=%q pid=%d sent %d statements under it and committed no write of room %s",
						what, wantLock, s.pool, s.pid, under, room)
				}
				lockedAt = -1
			case ownershipSQL.MatchString(s.sql) && s.names(room):
				if lockedAt >= 0 {
					checked = true
					under++
				}
			case writeSQL.MatchString(s.sql) && s.names(room):
				if wantOwnership && !checked {
					t.Fatalf("%s: write %q on pool=%q pid=%d was sent before the check of the document's ownership",
						what, oneLine(s.sql), s.pool, s.pid)
				}
				if lockedAt < 0 {
					t.Fatalf("%s: write %q on pool=%q pid=%d was sent outside a transaction that holds %s, want every write of room %s after that lock and before its transaction's commit",
						what, oneLine(s.sql), s.pool, s.pid, wantLock, room)
				}
				if end := transactionEnd(seq[i+1:]); !isCommitSQL(end) {
					t.Fatalf("%s: write %q on pool=%q pid=%d was followed by %q, want the `commit` of the transaction that took %s",
						what, oneLine(s.sql), s.pool, s.pid, end, wantLock)
				}
				wrote = true
				under++
			case lockedAt >= 0 && !isLockWaitSetting(s.sql):
				under++
			}
		}
	}
	if !found {
		t.Fatalf("%s: saw no standalone %s with room argument %s on pool %q", what, wantLock, room, wantPool)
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

func statementsOfSecondPrune(stmts []backendStatement, wantApp, doc2 string) []string {
	var first *pgx.Conn
	var sent []string
	for _, s := range stmts {
		onPrune := s.dedicated && s.pool == wantApp
		if onPrune && first == nil {
			first = s.conn
		}
		if (s.names(doc2) && !ownershipSQL.MatchString(s.sql)) || (onPrune && s.conn != first) {
			sent = append(sent, strings.TrimSpace(s.sql))
		}
	}
	return sent
}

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

func parkedUpdate(client crdt.ClientID) []byte {
	other := crdt.New(crdt.WithClientID(client))
	text := other.GetText("parked")
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 0, "base", nil) })
	atBase := other.StateVector()
	other.Transact(func(txn *crdt.Transaction) { text.Insert(txn, 4, " parked", nil) })
	return crdt.EncodeStateAsUpdateV1(other, atBase)
}

func newTracedRoom(t *testing.T, updates int) (*store.Store, *Service, *PgVersioned, *backendLockTracer, string) {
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

func TestNoRoomWriterHoldsASessionLockOnAPooledConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("snapshot", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 1)
		state := newProofHistory(t, 302).write("Snapshot.\n")
		mark := tracer.mark()
		if _, err := versioned.CaptureSnapshot(ctx, artifactID, "snap", state); err != nil {
			t.Fatalf("CaptureSnapshot: %v", err)
		}
		assertSingleTxWriterLock(t, "snapshot", tracer.since(mark), artifactID, "shared", false)
	})

	t.Run("history delete", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 1)
		mark := tracer.mark()
		if err := versioned.Delete(ctx, artifactID); err != nil {
			t.Fatalf("Delete: %v", err)
		}
		assertSingleTxWriterLock(t, "history delete", tracer.since(mark), artifactID, "shared", false)
	})

	t.Run("rebuild", func(t *testing.T) {
		traced, service, versioned, tracer, artifactID := newTracedRoom(t, 2)
		stored, err := versioned.historyHead(ctx, artifactID)
		if err != nil {
			t.Fatalf("read the history before rebuild: %v", err)
		}
		claim := judged(t, versioned, traced.Pool, artifactID)
		seed := newProofHistory(t, 309).write("Rebuilt.\n")
		var report RebuildReport
		mark := tracer.mark()
		if err := joinedWrite(service, func(joined context.Context) error {
			var err error
			report, err = versioned.RebuildTx(joined, ledgerFrom(joined).tx, artifactID,
				persistence.Version(stored.head), stored.generation, seed, claim)
			return err
		}); err != nil {
			t.Fatalf("RebuildTx: %v", err)
		}
		assertRoomTxWriterLock(t, "rebuild", tracer.since(mark), artifactID, "shared", false, true)
		if report.RemovedUpdates != 2 || report.Head != stored.head+1 {
			t.Fatalf("rebuild report = %+v, want two updates replaced at head %d", report, stored.head+1)
		}
		if rows := storedRows(t, traced, artifactID); len(rows) != 1 {
			t.Fatalf("rebuild left %d stored rows, want its seed alone", len(rows))
		}
		if got := docMarkdown(loadDocument(t, versioned, artifactID).Doc); got != "Rebuilt.\n" {
			t.Fatalf("rebuilt document = %q, want %q", got, "Rebuilt.\n")
		}
	})

	t.Run("rebuild with a stale ownership claim", func(t *testing.T) {
		traced, service, versioned, tracer, artifactID := newTracedRoom(t, 2)
		stored, err := versioned.historyHead(ctx, artifactID)
		if err != nil {
			t.Fatalf("read the history before rebuild: %v", err)
		}
		claim := judged(t, versioned, traced.Pool, artifactID)
		if _, err := newTakingProcess(traced).takeRoom(ctx, traced.Pool, artifactID); err != nil {
			t.Fatalf("take the document after the rebuild judged its owner: %v", err)
		}
		standing, err := roomowner.Read(ctx, traced.Pool, artifactID)
		if err != nil {
			t.Fatalf("read the new owner's fence: %v", err)
		}
		before := storedRows(t, traced, artifactID)
		seed := newProofHistory(t, 310).write("Refused rebuild.\n")
		mark := tracer.mark()
		err = joinedWrite(service, func(joined context.Context) error {
			_, err := versioned.RebuildTx(joined, ledgerFrom(joined).tx, artifactID,
				persistence.Version(stored.head), stored.generation, seed, claim)
			return err
		})
		if !errors.Is(err, ErrDocumentLive) {
			t.Fatalf("RebuildTx with a stale ownership claim = %v, want ErrDocumentLive", err)
		}
		assertRoomTxWriterLock(t, "refused rebuild", tracer.since(mark), artifactID, "shared", false, true)
		requireRowsAsStored(t, traced, artifactID, before)
		if after, err := roomowner.Read(ctx, traced.Pool, artifactID); err != nil || after != standing {
			t.Fatalf("refused rebuild changed the ownership from %+v to %+v: %v", standing, after, err)
		}
	})

	t.Run("prune", func(t *testing.T) {
		traced, service, versioned, tracer, artifactID := newTracedRoom(t, 2)
		wantApp := "dispatch-prune " + service.ProcessID()
		state := newProofHistory(t, 303).write("Paragraph 1.\n")
		mark := tracer.mark()
		if err := versioned.PruneAfter(ctx, artifactID, persistence.Version(1), state); err != nil {
			t.Fatalf("PruneAfter: %v", err)
		}
		stmts := tracer.since(mark)
		assertNoPooledSessionLock(t, "prune", stmts)
		if writes := ownershipWritesAlone(t, "prune", stmts, artifactID); writes != 2 {
			t.Fatalf("prune sent %d ownership writes, want its take and its give-up", writes)
		}

		var backend *pgx.Conn
		var pid uint32
		var locked, inTransaction, checked, wroteCheckpoint, deletedUpdates bool
		var locks, unlocks, commits int
		sessionLock := strings.ToLower(oneLine(sentStatement(advisorystore.LockDocumentRoom("", advisorystore.Exclusive, advisorystore.Session))))
		for _, s := range stmts {
			if !s.dedicated || s.pool != wantApp {
				if s.names(artifactID) && !ownershipSQL.MatchString(s.sql) {
					t.Fatalf("prune statement %q ran on pool=%q dedicated=%t (pid=%d), want dedicated connection %q",
						strings.TrimSpace(s.sql), s.pool, s.dedicated, s.pid, wantApp)
				}
				continue
			}
			if backend == nil {
				backend, pid = s.conn, s.pid
			}
			if s.conn != backend || s.pid != pid {
				t.Fatalf("prune moved from connection %p pid=%d to %p pid=%d, want one dedicated backend through both commits",
					backend, pid, s.conn, s.pid)
			}
			sql := strings.ToLower(oneLine(s.sql))
			switch {
			case sql == sessionLock && len(s.args) == 1 && s.args[0] == artifactID:
				if locked || inTransaction || commits != 0 {
					t.Fatalf("prune took its session lock with locked=%t inTransaction=%t commits=%d, want it before both transactions", locked, inTransaction, commits)
				}
				locked = true
				locks++
			case sql == "select pg_advisory_unlock(hashtext($1))" && len(s.args) == 1 && s.args[0] == artifactID:
				if !locked || inTransaction || commits != 2 {
					t.Fatalf("prune released its session lock with locked=%t inTransaction=%t commits=%d, want it after both commits", locked, inTransaction, commits)
				}
				locked = false
				unlocks++
			case isBeginSQL(s.sql):
				if !locked || inTransaction || commits >= 2 {
					t.Fatalf("prune began a transaction with locked=%t inTransaction=%t commits=%d, want two transactions under one session lock", locked, inTransaction, commits)
				}
				inTransaction, checked = true, false
			case isCommitSQL(s.sql):
				if !locked || !inTransaction || (commits == 0 && !wroteCheckpoint) || (commits == 1 && !deletedUpdates) {
					t.Fatalf("prune committed with locked=%t inTransaction=%t priorCommits=%d checkpoint=%t deletedUpdates=%t, want checkpoint then finishing commits under the same lock",
						locked, inTransaction, commits, wroteCheckpoint, deletedUpdates)
				}
				inTransaction = false
				commits++
			case isRollbackSQL(s.sql):
				t.Fatalf("successful prune sent rollback on its dedicated backend: %s", s.sql)
			case s.names(artifactID):
				if !locked || !inTransaction {
					t.Fatalf("prune sent room statement %q outside a transaction under its session lock", oneLine(s.sql))
				}
				if ownershipSQL.MatchString(s.sql) {
					checked = true
				} else if writeSQL.MatchString(s.sql) && !checked {
					t.Fatalf("prune sent write %q before its transaction's check of the document's ownership", oneLine(s.sql))
				}
				if strings.Contains(sql, "insert into doc_checkpoints") {
					if commits != 0 {
						t.Fatalf("prune wrote its checkpoint after %d commits, want it in the first transaction", commits)
					}
					wroteCheckpoint = true
				}
				if strings.Contains(sql, "delete from doc_updates") {
					if commits != 1 {
						t.Fatalf("prune deleted updates after %d commits, want it in the second transaction", commits)
					}
					deletedUpdates = true
				}
			}
		}
		if pid == 0 || locks != 1 || unlocks != 1 || commits != 2 || locked || inTransaction {
			t.Fatalf("prune on %q: pid=%d locks=%d unlocks=%d commits=%d locked=%t inTransaction=%t, want one backend holding one session lock across both commits",
				wantApp, pid, locks, unlocks, commits, locked, inTransaction)
		}
		waitForNoPruneBackends(t, traced, wantApp)
	})

	t.Run("take and give-up", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 1)
		mark := tracer.mark()
		if _, err := versioned.takeRoom(ctx, versioned.pool(), artifactID); err != nil {
			t.Fatalf("takeRoom: %v", err)
		}
		versioned.giveUpUnlessOpen(versioned.pool(), artifactID)
		stmts := tracer.since(mark)
		assertNoPooledSessionLock(t, "take and give-up", stmts)
		if writes := ownershipWritesAlone(t, "take and give-up", stmts, artifactID); writes != 2 {
			t.Fatalf("the take and the give-up sent %d ownership writes, want 2", writes)
		}
	})

	t.Run("browser batch", func(t *testing.T) {
		traced, service, _, tracer, artifactID := newTracedRoom(t, 1)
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
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 1)
		update := newProofHistory(t, 304).write("Given update.\n")
		mark := tracer.mark()
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID, []BrowserUpdate{{Update: update, ContentChanged: true}}); err != nil {
			t.Fatalf("AppendUpdatesWithCredit: %v", err)
		}
		assertSingleTxWriterLock(t, "append of given updates", tracer.since(mark), artifactID, "dispatch-room-appends", false)
	})
}

func TestNoParkedAppendCompactionOrQueuedPruneHoldsASessionLockOnAPooledConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("parked append", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 1)
		parked := parkedUpdate(305)

		mark := tracer.mark()
		if _, err := versioned.AppendParkedUpdate(ctx, artifactID, parked); err != nil {
			t.Fatalf("AppendParkedUpdate: %v", err)
		}
		assertSingleTxWriterLock(t, "parked append", tracer.since(mark), artifactID, "dispatch-room-appends", false)
	})

	t.Run("compaction that does not wait", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 2)
		mark := tracer.mark()
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, false)
		if err != nil || res.outcome != compactCompacted {
			t.Fatalf("compactRoom(wait=false) = (%+v, %v), want compactCompacted", res, err)
		}
		assertSingleTxWriterLock(t, "compaction that does not wait", tracer.since(mark), artifactID, "dispatch-compaction", true)
	})

	t.Run("compaction that waits", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 2)
		mark := tracer.mark()
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
		if err != nil || res.outcome != compactCompacted {
			t.Fatalf("compactRoom(wait=true) = (%+v, %v), want compactCompacted", res, err)
		}
		assertSingleTxWriterLock(t, "compaction that waits", tracer.since(mark), artifactID, "dispatch-compaction", false)
	})

	t.Run("passRoomLock with nothing to fold", func(t *testing.T) {
		_, _, versioned, tracer, artifactID := newTracedRoom(t, 1)
		mark := tracer.mark()
		res, err := versioned.compactRoom(ctx, artifactID, compactRule{keep: 1}, true)
		if err != nil || res.outcome != compactNothing {
			t.Fatalf("compactRoom(nothing to fold, wait=true) = (%+v, %v), want compactNothing", res, err)
		}
		assertSingleTxWriterLock(t, "passRoomLock with nothing to fold", tracer.since(mark), artifactID, "dispatch-compaction", false)
	})

	t.Run("two prunes of two documents at once", func(t *testing.T) {
		traced, service, versioned, tracer, doc1 := newTracedRoom(t, 2)
		doc2 := createDocument(t, traced, "Doc 2.\n")
		h2 := newProofHistory(t, 306)
		appendUpdates(t, versioned, doc2, h2.write("Doc2 line 1.\n"), h2.write("Doc2 line 2.\n"))
		wantApp := "dispatch-prune " + service.ProcessID()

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

func waitForAdvisoryLockWaiter(t *testing.T, database *store.Store, what string, done <-chan error) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) {
		if len(done) > 0 {
			return -1, true
		}
		var waiting int
		if err := database.Pool.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
		`).Scan(&waiting); err != nil {
			t.Fatalf("read the sessions waiting on an advisory lock: %v", err)
		}
		return waiting, waiting > 0
	})
}

func waitForRoomBatchOnDocumentLock(t *testing.T, database *store.Store, artifactID string, ended func() bool) {
	t.Helper()
	testwait.Until(t, "the room's batch to wait on the build before's lock", func() (int, bool) {
		if ended() {
			return -1, true
		}
		var waiting int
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

func TestTheBuildBeforesSessionLockHoldsOffEveryRoomWriter(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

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

	t.Run("rebuild", func(t *testing.T) {
		database, _, artifactID := seedDocument(t, 334, 2)
		deps := testServiceDeps(database)
		deps.Settle = time.Hour
		service := New(deps)
		testcleanup.Add(t, func() { _ = service.Shutdown(context.Background()) })
		versioned := service.persistence.(*PgVersioned)
		stored, err := versioned.historyHead(ctx, artifactID)
		if err != nil {
			t.Fatalf("read the history before rebuild: %v", err)
		}
		claim := judged(t, versioned, database.Pool, artifactID)
		seed := newProofHistory(t, 335).write("Rebuilt.\n")
		heldOff(t, database, artifactID, "the rebuild", func() error {
			return joinedWrite(service, func(joined context.Context) error {
				_, err := versioned.RebuildTx(joined, ledgerFrom(joined).tx, artifactID,
					persistence.Version(stored.head), stored.generation, seed, claim)
				return err
			})
		})
		if got := docMarkdown(loadDocument(t, versioned, artifactID).Doc); got != "Rebuilt.\n" {
			t.Fatalf("rebuilt document = %q, want %q", got, "Rebuilt.\n")
		}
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
