package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

func TestEveryBackgroundRoomStatementIsBounded(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	cases := backgroundCensusCases()
	inventory := newRoomSync(newTestServiceOn(t, database)).handlers()
	for _, handler := range inventory {
		if len(handler.channels) == 0 {
			t.Error("room sync supplied a lane with no channel to identify it")
			continue
		}
		for _, channel := range handler.channels {
			if channel.notified == nil {
				t.Errorf("%s: missing notification callback", channel.name)
				continue
			}
			runBackgroundCase(t, database, cases, channel.name)
		}
		key := handler.channels[0].name
		if handler.connected != nil {
			runBackgroundCase(t, database, cases, key+"/connected")
		}
		if (handler.nextWake == nil) != (handler.woke == nil) {
			t.Errorf("%s: nextWake and woke must be supplied together", key)
		}
		if handler.woke != nil {
			runBackgroundCase(t, database, cases, key+"/woke")
		}
	}
	runBackgroundCase(t, database, cases, "persistLastActor")
	for name := range cases {
		t.Errorf("%s: fixture did not match a background callback", name)
	}
}

type backgroundCensusCase func(*backgroundCensusFixture) (run func(), wantSQL []string)

type backgroundCensusFixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	service  *Service
	lane     *roomSyncLane
	invoke   func(string)
	room     string
	issue    string
	waited   backgroundLockWait
	number   int
}

func runBackgroundCase(t *testing.T, database *store.Store, cases map[string]backgroundCensusCase, name string) {
	t.Helper()
	prepare, ok := cases[name]
	if !ok {
		t.Errorf("%s: supplied callback has no census fixture", name)
		return
	}
	number := len(cases)
	delete(cases, name)
	t.Run(name, func(t *testing.T) {
		recorded, trace := newBackgroundTraceStore(t, database)
		deps := testServiceDeps(recorded)
		deps.Settle = time.Hour
		deps.NoCompactionQueue = true
		service := New(deps)
		service.SetFormGate(formKept)
		t.Cleanup(func() {
			if err := service.Shutdown(context.Background()); err != nil {
				t.Errorf("shut down the document service: %v", err)
			}
		})
		f := &backgroundCensusFixture{
			t: t, ctx: poolguard.ForConcurrentWorker(testwait.Context(t)), database: database,
			service: service, number: number, issue: fmt.Sprintf("DOC-%d", number),
		}
		if name != "persistLastActor" {
			f.bind(name)
		}
		run, want := prepare(f)
		testwait.Until(t, "the setup's room-appends connection warm-up to finish", func() (bool, bool) {
			warming := service.warmingAppends.Load()
			return warming, !warming
		})
		first := len(trace.sent.Statements())
		run()
		statements := trace.sent.Statements()
		if gaps := trace.sent.Blind(); len(gaps) != 0 {
			t.Errorf("PostgreSQL wire recording lost coverage: %q", gaps)
		}
		connections := trace.connections(t, statements, first)
		checkBackgroundStatements(t, statements[first:], connections, first, roomSyncSenderApplicationPrefix+service.processID)
		succeeded := func(sql string, pid uint32) bool {
			for i := first; i < len(statements); i++ {
				if stmt := statements[i]; stmt.Failed || stmt.SQL != sql {
					continue
				}
				if conn := connections[i]; conn != nil && (pid == 0 || conn.PgConn().PID() == pid) {
					return true
				}
			}
			return false
		}
		for _, sql := range want {
			if !succeeded(sql, 0) {
				t.Errorf("callback did not send a successful PostgreSQL statement %q", sql)
			}
		}
		if wait := f.waited; wait.pid != 0 && !succeeded(wait.sql, wait.pid) {
			t.Errorf("the statement waiting on the fixture's lock did not succeed on backend %d: %q", wait.pid, wait.sql)
		}
	})
}

func (f *backgroundCensusFixture) bind(name string) {
	f.t.Helper()
	subject, callback, _ := strings.Cut(name, "/")
	for _, handler := range newRoomSync(f.service).handlers() {
		for _, channel := range handler.channels {
			if channel.name != subject {
				continue
			}
			f.lane = newRoomSyncLane(handler)
			if handler.attach != nil {
				handler.attach(f.lane)
			}
			switch callback {
			case "":
				f.invoke = func(payload string) { channel.notified(f.ctx, payload) }
			case "connected":
				f.invoke = func(string) { handler.connected(f.ctx) }
			case "woke":
				f.invoke = func(string) { handler.woke(f.ctx) }
			}
			return
		}
	}
	f.t.Fatalf("no callback in the real room-sync registry for %s", name)
}

func (f *backgroundCensusFixture) document() *proofHistory {
	f.t.Helper()
	f.room = createIssueDocument(f.t, f.database, f.number, "First.\n")
	writer := newProofHistory(f.t, 101)
	appendUpdates(f.t, NewPgVersioned(f.database), f.room, writer.write("First.\n"))
	if err := f.service.warmLiveDocument(f.ctx, f.room); err != nil {
		f.t.Fatalf("warm the document room: %v", err)
	}
	if f.service.srv.GetDoc(f.room) == nil {
		f.t.Fatal("the census document has no resident room")
	}
	if f.lane != nil {
		f.drain()
	}
	return writer
}

func (f *backgroundCensusFixture) drain() {
	f.t.Helper()
	for turns := 0; ; turns++ {
		work := f.lane.pop()
		if work == nil {
			return
		}
		if turns >= 20 {
			f.t.Fatal("room callback did not finish its queued turns")
		}
		work(f.ctx)
	}
}

func (f *backgroundCensusFixture) nextTurn() func() {
	f.t.Helper()
	work := f.lane.pop()
	if work == nil {
		f.t.Fatal("the room callback did not enqueue its document turn")
	}
	return func() { work(f.ctx) }
}

func startBackgroundCallback(run func()) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	return done
}

type backgroundLockWait struct {
	pid uint32
	sql string
}

func (f *backgroundCensusFixture) observeLockWait(holder pgx.Tx, done <-chan struct{}, whileBlocked func()) {
	f.t.Helper()
	holderPID := holder.Conn().PgConn().PID()
	observing := poolguard.ForConcurrentWorker(f.ctx)
	defer func() {
		releaseBackgroundPGLock(f.t, holder)
		testwait.Receive(f.t, "the background callback to return after releasing its lock", done)
	}()
	f.waited = testwait.Until(f.t, "the background callback's PostgreSQL lock wait", func() (backgroundLockWait, bool) {
		select {
		case <-done:
			f.t.Fatal("the background callback returned before waiting on the fixture's lock")
		default:
		}
		var waiter backgroundLockWait
		err := f.database.Pool.QueryRow(observing, `
			select a.pid, a.query from pg_stat_activity a
			where a.datname = current_database() and a.wait_event_type = 'Lock'
			  and $1 = any(pg_blocking_pids(a.pid))
		`, holderPID).Scan(&waiter.pid, &waiter.sql)
		if err != nil && err != pgx.ErrNoRows {
			f.t.Fatalf("read the statement waiting on the fixture's lock: %v", err)
		}
		return waiter, err == nil && waiter.pid != 0 && waiter.sql != ""
	})
	if whileBlocked != nil {
		whileBlocked()
	}
}

func (f *backgroundCensusFixture) payload(value any) string {
	f.t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(encoded)
}

func (f *backgroundCensusFixture) requireClosed() {
	f.t.Helper()
	if f.service.srv.GetDoc(f.room) != nil {
		f.t.Errorf("the background callback did not close room %s", f.room)
	}
}

func backgroundCensusCases() map[string]backgroundCensusCase {
	return map[string]backgroundCensusCase{
		documentHeadChannel:                    backgroundCatchUp(documentHeadChannel),
		documentChangedChannel:                 backgroundReplacedHistory,
		documentHeadChannel + "/connected":     backgroundCatchUp("connected"),
		documentHeadChannel + "/woke":          backgroundCatchUp("woke"),
		documentAwarenessChannel:               backgroundAwareness,
		issueOpenChangedChannel:                backgroundIssueClosed,
		issueOpenChangedChannel + "/connected": backgroundIssueReopened,
		documentRemovedChannel:                 backgroundRemoval(false),
		documentRemovedChannel + "/connected":  backgroundRemoval(true),
		documentRemovedChannel + "/woke":       backgroundRemovalRetry,
		documentQueryChannel:                   backgroundShare,
		documentAnswerChannel:                  backgroundAnswer,
		"persistLastActor":                     backgroundLastActor,
	}
}

func backgroundCatchUp(kind string) backgroundCensusCase {
	return func(f *backgroundCensusFixture) (func(), []string) {
		writer := f.document()
		appendUpdates(f.t, NewPgVersioned(f.database), f.room, writer.write("First.\n\nStored by the other process.\n"))
		rows := storedRows(f.t, f.database, f.room)
		if len(rows) < 2 {
			f.t.Fatalf("catch-up needs two stored updates, got %d", len(rows))
		}
		head := rows[len(rows)-1].version
		cursor := f.service.cursorOf(f.service.srv.GetDoc(f.room))
		if cursor == nil || cursor.heldThrough() >= head {
			f.t.Fatal("fixture did not leave a resident room behind its stored head")
		}
		if kind == "woke" {
			f.service.catchUps.mu.Lock()
			f.service.catchUps.deferred[f.room] = f.service.catchUps.now().Add(-time.Second)
			f.service.catchUps.mu.Unlock()
			if f.lane.handler.nextWake() >= 0 {
				f.t.Fatal("fixture did not arm a due catch-up")
			}
		}
		return func() {
			f.invoke(f.payload(documentHead{R: f.room, V: head, P: "other-process"}))
			f.drain()
			if cursor.heldThrough() != head {
				f.t.Errorf("the resident room caught up through %d, want %d", cursor.heldThrough(), head)
			}
		}, []string{catchUpStatement}
	}
}

func backgroundReplacedHistory(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	replaceStoredHistory(f.t, f.database, f.room, "Rebuilt on the other process.\n")
	return func() {
		read, resume := make(chan struct{}), make(chan struct{})
		readDone := sync.OnceFunc(func() { close(read) })
		releaseRead := sync.OnceFunc(func() { close(resume) })
		defer releaseRead()
		f.service.catchUps.afterRead = func(room string) {
			if room == f.room {
				readDone()
				<-resume
			}
		}
		closeReached := make(chan struct{}, 1)
		f.service.beforeCloseBehindHeadLock = func(room string) {
			if room == f.room {
				signal(closeReached)
			}
		}
		f.invoke(f.room)
		done := startBackgroundCallback(f.nextTurn())
		testwait.Receive(f.t, "the first catch-up read before blocking the history confirmation", read)
		holder := holdBackgroundPGLock(f.t, f.database, "lock table doc_updates in access exclusive mode")
		releaseRead()
		f.observeLockWait(holder, done, func() {
			select {
			case <-closeReached:
				f.t.Error("the room began closing before confirming the replaced history under its lock")
			default:
			}
		})
		f.drain()
		f.requireClosed()
	}, []string{catchUpStatement, documentRoomLockSQL}
}

func backgroundAwareness(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	server := newTestServer(f.t, f.service)
	connection := admitSocket(f.t, server.URL, f.room, "the local awareness reader")
	requireRoomServes(f.t, connection, f.room, "the local awareness reader")
	if !f.service.holdsRoomForReaders(f.room) {
		f.t.Fatal("the awareness fixture has no reader in the resident room")
	}
	const client = 9003
	encoded := awarenessStates(client, 1, 1, `{"user":{"name":"remote-census-reader"}}`)
	payload := f.payload(awarenessMessage{
		Sender: "other-process", Room: f.room, Data: base64.StdEncoding.EncodeToString(encoded),
	})
	return func() {
		f.invoke(payload)
		aw, ok := f.service.srv.GetAwareness(f.room)
		if !ok {
			f.t.Error("the local reader's room lost its awareness")
			return
		}
		if _, found := aw.GetStates()[client]; !found {
			f.t.Error("the local reader's room did not apply the remote awareness")
		}
	}, nil
}

func backgroundIssueClosed(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	f.oweSettlement(nil)
	state := f.service.lockState(f.room)
	state.lastActor = &backgroundCensusActor
	f.service.unlockState(f.room, state)
	if _, err := f.database.Pool.Exec(f.ctx, `update issues set closed_at = now() where key = $1`, f.issue); err != nil {
		f.t.Fatal(err)
	}
	return func() {
		f.invoke(f.issue)
		f.drain()
		f.requireClosed()
		f.requireLastActor()
	}, []string{issueDocumentsStatement}
}

var backgroundCensusActor = model.Actor{Kind: "user", ID: "background-census-editor"}

func (f *backgroundCensusFixture) oweSettlement(actor *model.Actor) settlementRowFacts {
	f.t.Helper()
	var source any
	if actor != nil {
		source = f.payload(actor)
	}
	if _, err := f.database.Pool.Exec(f.ctx, `
		insert into doc_settlements_pending (artifact_id, last_actor) values ($1, $2::jsonb)
		on conflict (artifact_id) do update set last_actor = excluded.last_actor
	`, f.room, source); err != nil {
		f.t.Fatal(err)
	}
	row, err := readSettlementRowFacts(f.ctx, f.database.Pool, f.room)
	if err != nil || !row.present {
		f.t.Fatalf("seed the pending settlement: %+v (%v)", row, err)
	}
	return row
}

func backgroundIssueReopened(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	f.oweSettlement(&backgroundCensusActor)
	state := f.service.lockState(f.room)
	state.closed, state.lastActor = true, nil
	f.service.unlockState(f.room, state)
	return func() {
		f.invoke("")
		f.drain()
		f.requireClosed()
		state.mu.Lock()
		actor := state.lastActor
		state.mu.Unlock()
		if actor == nil || actor.ID != backgroundCensusActor.ID {
			f.t.Errorf("the reopened issue did not restore the last editor: %+v", actor)
		}
	}, []string{residentIssuesStatement}
}

func backgroundRemoval(reconnect bool) backgroundCensusCase {
	return func(f *backgroundCensusFixture) (func(), []string) {
		f.document()
		markDocumentDeleted(f.t, f.database, f.issue, f.room)
		var want []string
		if reconnect {
			want = []string{residentArtifactsStatement}
		}
		return func() {
			run := func() { f.invoke(f.room) }
			if reconnect {
				f.invoke("")
				run = f.nextTurn()
			}
			holder, err := f.database.Pool.Begin(poolguard.ForConcurrentWorker(f.ctx))
			if err != nil {
				f.t.Fatal(err)
			}
			defer holder.Rollback(f.ctx)
			if err := store.LockOwner(f.ctx, holder, store.IssueOwner(f.issue)); err != nil {
				f.t.Fatal(err)
			}
			f.observeLockWait(holder, startBackgroundCallback(run), nil)
			f.drain()
			f.requireClosed()
		}, want
	}
}

func backgroundRemovalRetry(f *backgroundCensusFixture) (func(), []string) {
	writer := f.document()
	appendUpdates(f.t, NewPgVersioned(f.database), f.room, writer.write("First.\n\nSecond.\n"))
	before := storedRows(f.t, f.database, f.room)
	if len(before) < 2 {
		f.t.Fatalf("room-close compaction needs two stored updates, got %d", len(before))
	}
	ageUpdatesThrough(f.t, f.database, f.room, before[len(before)-1].version, time.Hour)
	markDocumentDeleted(f.t, f.database, f.issue, f.room)
	return func() {
		f.cancelRemovalLockWait()
		testwait.Until(f.t, "the real removal retry to become due", func() (time.Duration, bool) {
			wait := f.lane.handler.nextWake()
			return wait, wait < 0
		})
		f.invoke("")
		f.drain()
		f.requireClosed()
		if after := storedRows(f.t, f.database, f.room); len(after) != 1 {
			f.t.Errorf("delete retry left %d stored rows; room close should compact the %d aged rows into one", len(after), len(before))
		}
	}, nil
}

func (f *backgroundCensusFixture) cancelRemovalLockWait() {
	f.t.Helper()
	holder, err := f.database.Pool.Begin(poolguard.ForConcurrentWorker(f.ctx))
	if err != nil {
		f.t.Fatal(err)
	}
	defer holder.Rollback(f.ctx)
	if err := store.LockOwner(f.ctx, holder, store.IssueOwner(f.issue)); err != nil {
		f.t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for _, channel := range f.lane.handler.channels {
			if channel.name == documentRemovedChannel {
				channel.notified(f.ctx, f.room)
			}
		}
	}()
	canceled := testwait.Until(f.t, "the removal's owner-lock wait to receive a PostgreSQL cancel", func() (bool, bool) {
		select {
		case <-done:
			return false, true
		default:
		}
		var canceled bool
		if err := holder.QueryRow(f.ctx, `
			select coalesce(bool_or(pg_cancel_backend(pid)), false)
			from pg_locks where not granted and pg_backend_pid() = any(pg_blocking_pids(pid))
		`).Scan(&canceled); err != nil {
			f.t.Fatal(err)
		}
		return canceled, canceled
	})
	if !canceled {
		f.t.Fatal("the removal returned before PostgreSQL canceled its owner-lock wait")
	}
	testwait.Receive(f.t, "the canceled removal notice", done)
	if f.lane.handler.nextWake() == 0 || f.service.srv.GetDoc(f.room) == nil {
		f.t.Fatal("the canceled close did not leave a retry for the resident room")
	}
}

const backgroundShareID = "background-census-share"

func backgroundShare(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	listener, err := f.database.Pool.Listener(f.ctx)
	if err != nil {
		f.t.Fatalf("open a PostgreSQL listener for the share answer: %v", err)
	}
	f.t.Cleanup(func() { _ = listener.Close(f.ctx) })
	if _, err := listener.Exec(f.ctx, "listen "+pgx.Identifier{documentAnswerChannel}.Sanitize()); err != nil {
		f.t.Fatalf("listen for the share answer: %v", err)
	}

	payload := f.payload(roomQuery{ID: backgroundShareID, Sender: "other-process", Room: f.room, Kind: roomQueryShare})
	return func() {
		holder := holdBackgroundPGLock(f.t, f.database, "lock table artifact_deletions in access exclusive mode")
		f.observeLockWait(holder, startBackgroundCallback(func() { f.invoke(payload) }), nil)
		f.requireShareAnswer(listener)
	}, nil
}

func (f *backgroundCensusFixture) requireShareAnswer(listener *pgx.Conn) {
	f.t.Helper()
	ctx, cancel := context.WithTimeout(f.ctx, roomSyncSendTimeout)
	defer cancel()
	notification, err := listener.WaitForNotification(ctx)
	if err != nil {
		f.t.Fatalf("receive the share answer from PostgreSQL: %v", err)
	}
	var answer roomAnswerPart
	if notification.Channel != documentAnswerChannel || json.Unmarshal([]byte(notification.Payload), &answer) != nil ||
		answer.ID != backgroundShareID || answer.Process != f.service.processID || !answer.Holds || !answer.Last {
		f.t.Errorf("the share callback did not send a room answer for the resident document: %+v", notification)
	}
	if conn := f.service.roomSyncSender.conn; conn == nil || notification.PID != conn.PgConn().PID() {
		f.t.Error("the share answer did not use the dedicated room-sync sender")
	}
}

func backgroundAnswer(f *backgroundCensusFixture) (func(), []string) {
	const id, process = "background-census-answer", "other-process"
	pending := &pendingRoomQuery{
		waiting: map[string]*roomAnswerParts{process: {parts: make(map[int]roomAnswerPart), last: -1}},
		done:    make(chan struct{}),
	}
	f.service.roomQueries.pending[id] = pending
	payload := f.payload(roomAnswerPart{ID: id, Process: process, Holds: true, Part: 0, Last: true})
	return func() {
		f.invoke(payload)
		select {
		case <-pending.done:
			if len(pending.answers) != 1 || pending.answers[0].process != process || !pending.answers[0].holds {
				f.t.Errorf("the waiting query got the wrong answer: %+v", pending.answers)
			}
		default:
			f.t.Error("the room answer did not complete the waiting query")
		}
	}, nil
}

func backgroundLastActor(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	row := f.oweSettlement(nil)
	state := f.service.lockState(f.room)
	state.closed = true
	snapshot := closeSnapshot{row: row, creditSeq: state.creditSeq.Load(), lastActor: &backgroundCensusActor}
	f.service.unlockState(f.room, state)
	return func() {
		written, err := f.service.persistLastActor(f.ctx, f.room, snapshot)
		if err != nil || !written {
			f.t.Errorf("persistLastActor did not persist the closing editor: written=%t, %v", written, err)
		}
		f.requireLastActor()
	}, nil
}

func (f *backgroundCensusFixture) requireLastActor() {
	f.t.Helper()
	owed, actor, err := readOwedSettlement(f.ctx, f.database.Pool, f.room)
	if err != nil || !owed || actor == nil || actor.ID != backgroundCensusActor.ID {
		f.t.Errorf("read back the closing editor: owed=%t, actor=%+v (%v)", owed, actor, err)
	}
}

type backgroundTraceKey struct{}

type backgroundTraceCall struct {
	conn       *pgx.Conn
	first, end int
	sql        []string
	failed     bool
}

type backgroundWireTrace struct {
	sent  storetest.SentStatements
	mu    sync.Mutex
	calls []backgroundTraceCall
}

func newBackgroundTraceStore(t *testing.T, database *store.Store) (*store.Store, *backgroundWireTrace) {
	t.Helper()
	trace := &backgroundWireTrace{}
	traced := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.ConnConfig.Tracer = trace
	})
	return storetest.SentStore(t, traced, &trace.sent), trace
}

func (r *backgroundWireTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return r.start(ctx, conn, []string{data.SQL})
}

func (r *backgroundWireTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	r.finish(ctx, data.Err)
}

func (r *backgroundWireTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	sql := make([]string, 0, data.Batch.Len())
	for _, query := range data.Batch.QueuedQueries {
		sql = append(sql, query.SQL)
	}
	return r.start(ctx, conn, sql)
}

func (*backgroundWireTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *backgroundWireTrace) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	r.finish(ctx, data.Err)
}

func (r *backgroundWireTrace) start(ctx context.Context, conn *pgx.Conn, sql []string) context.Context {
	return context.WithValue(ctx, backgroundTraceKey{}, backgroundTraceCall{
		conn: conn, first: len(r.sent.Statements()), sql: sql,
	})
}

func (r *backgroundWireTrace) finish(ctx context.Context, err error) {
	call := ctx.Value(backgroundTraceKey{}).(backgroundTraceCall)
	call.end = len(r.sent.Statements())
	call.failed = err != nil
	r.mu.Lock()
	r.calls = append(r.calls, call)
	r.mu.Unlock()
}

func (r *backgroundWireTrace) connections(t *testing.T, statements []storetest.SentStatement, first int) map[int]*pgx.Conn {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	connections := make(map[int]*pgx.Conn)
	for _, call := range r.calls {
		if call.end < first || (call.end == first && call.first < first) {
			continue
		}
		if call.first < first || call.end > len(statements) {
			t.Errorf("PostgreSQL call crossed the census boundary: %q", call.sql)
			continue
		}
		counts := make(map[string]int)
		for _, sql := range call.sql {
			counts[sql]++
		}
		matches := make(map[string][]int)
		canceled := false
		for i := call.first; i < call.end; i++ {
			if sql := statements[i].SQL; counts[sql] != 0 {
				matches[sql] = append(matches[sql], i)
				canceled = canceled || (statements[i].Failed && statements[i].Code == "57014")
			}
		}
		for sql, count := range counts {
			indices := matches[sql]
			if len(indices) != count && (!call.failed || !canceled || len(indices) > count) {
				t.Errorf("cannot assign %d wire statements to %d pgx statements: %q", len(indices), count, sql)
				continue
			}
			for _, i := range indices {
				if connections[i] != nil {
					t.Errorf("more than one pgx call sent wire statement %q", sql)
				}
				connections[i] = call.conn
			}
		}
	}
	return connections
}

var backgroundApplicationNameSetting = regexp.MustCompile(`^select (pg_catalog\.)?set_config\s*\(\s*'application_name'\s*,\s*\$1\s*,\s*false\s*\)$`)

func checkBackgroundStatements(t *testing.T, statements []storetest.SentStatement, connections map[int]*pgx.Conn, offset int, senderName string) {
	t.Helper()
	type phase int
	const (
		outside phase = iota
		needsLimits
		bounded
		unbounded
	)
	open := make(map[*pgx.Conn]phase)
	for i, statement := range statements {
		sql := strings.ToLower(strings.Join(strings.Fields(statement.SQL), " "))
		if sql == storetest.PoolPing ||
			(statement.ConnectionFirst && sql == store.RecordDefaultStatementTimeoutQuery) {
			continue
		}
		conn := connections[offset+i]
		if conn == nil {
			t.Errorf("cannot identify the PostgreSQL connection for %q", sql)
			continue
		}
		if open[conn] == outside && !statement.Failed && backgroundApplicationNameSetting.MatchString(sql) {
			application, _ := statement.Text(0)
			if application == senderName && conn.PgConn().ParameterStatus("application_name") == senderName {
				continue
			}
		}
		pool := conn.Config().RuntimeParams["application_name"]
		if open[conn] == needsLimits {
			limit, _ := statement.Text(0)
			span, err := time.ParseDuration(limit)
			if statement.SQL != store.LimitTransactionToDeadlineQuery || statement.Failed || err != nil || span <= 0 || span > 5*time.Second {
				t.Errorf("first statement after BEGIN on pool %q (backend %d) did not set server transaction limits of at most 5s: %q (limit %q)",
					pool, conn.PgConn().PID(), sql, limit)
				open[conn] = unbounded
			} else {
				open[conn] = bounded
				continue
			}
		}
		switch {
		case sql == "begin" || strings.HasPrefix(sql, "begin "):
			if statement.Failed || open[conn] != outside {
				t.Errorf("unexpected BEGIN: %q (SQLSTATE %s)", sql, statement.Code)
			}
			open[conn] = needsLimits
		case sql == "commit" || sql == "rollback":
			if open[conn] == outside {
				t.Errorf("%q without a recorded BEGIN", sql)
			}
			delete(open, conn)
		case open[conn] == outside:
			t.Errorf("SQL outside a bounded transaction on pool %q (backend %d): %q", pool, conn.PgConn().PID(), sql)
		}
	}
	if len(open) != 0 {
		t.Errorf("%d PostgreSQL transactions have no recorded COMMIT or ROLLBACK", len(open))
	}
}
