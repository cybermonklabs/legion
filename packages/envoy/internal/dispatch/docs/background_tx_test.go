//go:build testhooks

package docs

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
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
	excused := 0
	for _, lane := range backgroundLanes(newRoomSync(newTestServiceOn(t, database)).handlers()) {
		handler := lane.handler
		for _, channel := range handler.channels {
			if channel.notified == nil {
				t.Errorf("%s: missing notification callback", channel.name)
				continue
			}
			excused += runBackgroundCase(t, database, cases, channel.name)
		}
		if handler.overflowed != nil {
			excused += runBackgroundCase(t, database, cases, lane.name+"/overflowed")
		}
		if (handler.nextWake == nil) != (handler.woke == nil) {
			t.Errorf("%s: nextWake and woke must be supplied together", lane.name)
		}
		if handler.woke != nil {
			excused += runBackgroundCase(t, database, cases, lane.name+"/woke")
		}
	}
	for _, name := range backgroundBusCallbacks {
		excused += runBackgroundCase(t, database, cases, name)
	}
	for name := range cases {
		t.Errorf("%s: fixture did not match a background callback", name)
	}
	t.Logf("the census excused %d reads of the server's clock, each directly before a BEGIN of its own call on its wire connection", excused)
}

type backgroundLane struct {
	name    string
	handler roomSyncHandler
}

const (
	backgroundCatchUpLane   = "catch-ups"
	backgroundAwarenessLane = "awareness"
)

func backgroundLanes(handlers struct{ catchUps, awareness roomSyncHandler }) []backgroundLane {
	return []backgroundLane{{name: backgroundCatchUpLane, handler: handlers.catchUps}, {name: backgroundAwarenessLane, handler: handlers.awareness}}
}

const (
	backgroundHeadSignal     = "Signalled/" + string(roombus.ChangeHead)
	backgroundReplacedSignal = "Signalled/" + string(roombus.ChangeHead) + "/replaced"
	backgroundIssueSignal    = "Signalled/" + string(roombus.ChangeIssue)
	backgroundRemovedSignal  = "Signalled/" + string(roombus.ChangeRemoved)
	backgroundIssueReread    = "Reread/issue"
	backgroundRemovedReread  = "Reread/removed"
	backgroundShareQuery     = "Queried/" + string(roombus.QueryShare)
)

var backgroundBusCallbacks = []string{
	backgroundHeadSignal, backgroundReplacedSignal, backgroundIssueSignal, backgroundRemovedSignal,
	backgroundIssueReread, backgroundRemovedReread, backgroundShareQuery,
}

type backgroundCensusCase func(*backgroundCensusFixture) (run func(), wantSQL []string)

type backgroundCensusFixture struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	service  *Service
	lane     *roomSyncLane
	invoke   func(payload any)
	answer   roombus.Answer
	answered bool
	room     string
	issue    string
	waited   backgroundLockWait
	number   int
	unloadMu sync.Mutex
	unloaded map[string]chan struct{}
}

func runBackgroundCase(t *testing.T, database *store.Store, cases map[string]backgroundCensusCase, name string) int {
	t.Helper()
	prepare, ok := cases[name]
	if !ok {
		t.Errorf("%s: supplied callback has no census fixture", name)
		return 0
	}
	number := len(cases)
	delete(cases, name)
	excused := 0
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
		unload := service.srv.OnUnloadDocument
		service.srv.OnUnloadDocument = func(ctx context.Context, room string) {
			unload(ctx, room)
			f.noteUnloaded(room)
		}
		f.bind(name)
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
		connections, beforeBegin := trace.connections(t, statements, first)
		excused = len(beforeBegin)
		checkBackgroundStatements(t, statements[first:], connections, beforeBegin, first)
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
		if t.Failed() {
			trace.log(t, statements, connections, first)
		}
	})
	return excused
}

func (r *backgroundWireTrace) log(t *testing.T, statements []storetest.SentStatement, connections map[int]*pgx.Conn, first int) {
	t.Helper()
	for i := first; i < len(statements); i++ {
		t.Logf("wire %d on %s, failed %t %s: %.160s", i, backgroundConnection(connections[i], statements[i].Connection), statements[i].Failed, statements[i].Code, backgroundSQL(statements[i].SQL))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, call := range r.calls {
		if call.end >= first {
			t.Logf("pgx call [%d, %d) on %s, failed %t: %.160q", call.first, call.end, backgroundConnection(call.conn, call.wire), call.failed, call.sql)
		}
	}
}

func (f *backgroundCensusFixture) bind(name string) {
	f.t.Helper()
	handlers := newRoomSync(f.service).handlers()
	for _, lane := range backgroundLanes(handlers) {
		handler := lane.handler
		for _, channel := range handler.channels {
			if channel.name == name {
				f.attach(handler)
				f.invoke = func(payload any) { channel.notified(f.ctx, payload.(string)) }
				return
			}
		}
		switch name {
		case lane.name + "/overflowed":
			f.attach(handler)
			f.invoke = func(any) { handler.overflowed() }
			return
		case lane.name + "/woke":
			f.attach(handler)
			f.invoke = func(any) { handler.woke(f.ctx) }
			return
		}
	}
	callback, detail, _ := strings.Cut(name, "/")
	switch callback {
	case "Signalled":
		change, _, _ := strings.Cut(detail, "/")
		if roombus.Change(change) == roombus.ChangeHead {
			f.attach(handlers.catchUps)
		}
		f.invoke = func(payload any) {
			signal := payload.(roombus.Signal)
			signal.Sender, signal.Change = "other-process", roombus.Change(change)
			f.service.Signalled(f.ctx, signal)
		}
		return
	case "Reread":
		f.invoke = func(any) { f.service.Reread() }
		return
	case "Queried":
		f.invoke = func(payload any) {
			query := payload.(roombus.Query)
			query.Sender, query.Kind = "other-process", roombus.QueryKind(detail)
			f.answer, f.answered = f.service.Queried(f.ctx, query)
		}
		return
	}
	f.t.Fatalf("no callback in the real room-sync registry or room bus receiver for %s", name)
}

func (f *backgroundCensusFixture) attach(handler roomSyncHandler) {
	f.lane = newRoomSyncLane(handler)
	if handler.attach != nil {
		handler.attach(f.lane)
	}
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
	holderPID := store.BackendPID(holder)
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
			where a.datname = current_database() and $1 = any(pg_blocking_pids(a.pid))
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

func (f *backgroundCensusFixture) withRoomWork(run func()) {
	f.t.Helper()
	ctx, cancel := context.WithCancel(f.ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		f.service.roomReread.work.Run(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(f.t, "the room work queue to stop", stopped)
	}()
	run()
}

func (f *backgroundCensusFixture) rereadPass() {
	f.t.Helper()
	select {
	case <-f.service.roomReread.asked:
	default:
		f.t.Fatal("the overflow did not ask for a reread of the process's rooms")
	}
	f.service.roomReread.pass(f.ctx)
}

func (f *backgroundCensusFixture) roomClosed() <-chan struct{} {
	return f.unloadedRoom(f.room)
}

func (f *backgroundCensusFixture) unloadedRoom(room string) chan struct{} {
	f.unloadMu.Lock()
	defer f.unloadMu.Unlock()
	if f.unloaded == nil {
		f.unloaded = make(map[string]chan struct{})
	}
	done, ok := f.unloaded[room]
	if !ok {
		done = make(chan struct{})
		f.unloaded[room] = done
	}
	return done
}

func (f *backgroundCensusFixture) noteUnloaded(room string) {
	done := f.unloadedRoom(room)
	f.unloadMu.Lock()
	defer f.unloadMu.Unlock()
	select {
	case <-done:
	default:
		close(done)
	}
}

func (f *backgroundCensusFixture) awaitRoomClosed(what string) {
	f.t.Helper()
	testwait.Receive(f.t, what, f.roomClosed())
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
		documentAwarenessChannel:              backgroundAwareness,
		backgroundCatchUpLane + "/overflowed": backgroundCatchUp("overflowed"),
		backgroundCatchUpLane + "/woke":       backgroundCatchUp("woke"),
		backgroundHeadSignal:                  backgroundCatchUp("signalled"),
		backgroundReplacedSignal:              backgroundReplacedHistory,
		backgroundIssueSignal:                 backgroundIssueClosed,
		backgroundIssueReread:                 backgroundIssueReopened,
		backgroundRemovedSignal:               backgroundRemoval(false),
		backgroundRemovedReread:               backgroundRemoval(true),
		backgroundShareQuery:                  backgroundShare,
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
		if kind == "overflowed" {
			return func() {
				f.invoke(nil)
				f.withRoomWork(func() {
					f.rereadPass()
					testwait.Until(f.t, "the reread to catch the resident room up", func() (int64, bool) {
						held := cursor.heldThrough()
						return held, held == head
					})
				})
			}, []string{currentRoomsStatement, catchUpStatement}
		}
		return func() {
			f.invoke(roombus.Signal{Room: f.room, Generation: cursor.historyGeneration(), Head: uint64(head)})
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
	stored, err := readHistoryHead(f.ctx, f.database.Pool, f.room)
	if err != nil {
		f.t.Fatalf("read the replaced history's head: %v", err)
	}
	if cursor := f.service.cursorOf(f.service.srv.GetDoc(f.room)); cursor == nil || stored.generation <= cursor.historyGeneration() {
		f.t.Fatal("fixture did not replace the stored history of the resident room")
	}
	return func() {
		read, resume := make(chan struct{}), make(chan struct{})
		readDone := sync.OnceFunc(func() { close(read) })
		releaseRead := sync.OnceFunc(func() { close(resume) })
		defer releaseRead()
		f.service.catchUps.afterRead = func(room string) {
			if room == f.room {
				readDone()
				if _, released := testwait.Within(resume, 10*time.Second); !released {
					f.t.Error("the background census fixture did not release the catch-up read within 10 seconds")
				}
			}
		}
		closeReached := make(chan struct{}, 1)
		f.service.beforeCloseBehindHeadLock = func(room string) {
			if room == f.room {
				signal(closeReached)
			}
		}
		f.invoke(roombus.Signal{Room: f.room, Generation: stored.generation, Head: uint64(stored.head)})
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
	}, []string{catchUpStatement, backgroundRoomLockSQL}
}

func backgroundAwareness(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	server := newTestServer(f.t, f.service)
	connection := admitSocket(f.t, server.URL, f.room, "the local awareness reader")
	requireRoomServes(f.t, connection, f.room, "the local awareness reader")
	if !f.service.hasLocalConnection(f.room) || !f.service.roomHeld(f.room) {
		f.t.Fatal("the awareness fixture has no reader in the resident room")
	}
	const client = 9003
	encoded := awarenessStates(client, 1, 1, `{"user":{"name":"remote-census-reader"}}`)
	payload, err := postgresAwareness(f.service.roomSeal, f.payload(awarenessMessage{
		Sender: "other-process", Room: f.room, Data: base64.StdEncoding.EncodeToString(encoded), Order: 1,
	}), f.service.clock.Now())
	if err != nil {
		f.t.Fatal(err)
	}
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
	f.oweSettlement(&backgroundCensusActor)
	state := f.service.lockState(f.room)
	state.settling++
	f.service.unlockState(f.room, state)
	f.t.Cleanup(func() {
		state.mu.Lock()
		state.settling--
		f.service.unlockState(f.room, state)
	})
	if _, err := f.database.Pool.Exec(f.ctx, `update issues set closed_at = now() where key = $1`, f.issue); err != nil {
		f.t.Fatal(err)
	}
	return func() {
		f.invoke(roombus.Signal{Issue: f.issue})
		f.withRoomWork(func() { f.awaitRoomClosed("the issue's work to close its document's room") })
		f.requireLastActor()
	}, []string{issueDocumentsStatement, backgroundRoomLockSQL}
}

var backgroundCensusActor = model.Actor{Kind: "user", ID: "background-census-editor"}

func (f *backgroundCensusFixture) oweSettlement(actor *model.Actor) {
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
}

func backgroundIssueReopened(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	f.oweSettlement(&backgroundCensusActor)
	state := f.service.lockState(f.room)
	state.closed = true
	f.service.unlockState(f.room, state)
	return func() {
		f.invoke(nil)
		f.withRoomWork(func() {
			f.rereadPass()
			f.awaitRoomClosed("the reread to close the room of the reopened issue")
		})
		f.requireLastActor()
	}, []string{currentRoomsStatement}
}

func backgroundRemoval(pass bool) backgroundCensusCase {
	return func(f *backgroundCensusFixture) (func(), []string) {
		writer := f.document()
		var before []updateRow
		var want []string
		if pass {
			appendUpdates(f.t, NewPgVersioned(f.database), f.room, writer.write("First.\n\nSecond.\n"))
			before = storedRows(f.t, f.database, f.room)
			if len(before) < 2 {
				f.t.Fatalf("room-close compaction needs two stored updates, got %d", len(before))
			}
			ageUpdatesThrough(f.t, f.database, f.room, before[len(before)-1].version, time.Hour)
			want = []string{currentRoomsStatement}
		}
		markDocumentDeleted(f.t, f.database, f.issue, f.room)
		return func() {
			holder, err := f.database.Pool.Begin(poolguard.ForConcurrentWorker(f.ctx))
			if err != nil {
				f.t.Fatal(err)
			}
			defer holder.Rollback(f.ctx)
			if err := store.LockOwner(f.ctx, holder, store.IssueOwner(f.issue)); err != nil {
				f.t.Fatal(err)
			}
			f.withRoomWork(func() {
				if pass {
					f.invoke(nil)
					f.rereadPass()
				} else {
					f.invoke(roombus.Signal{Room: f.room})
				}
				f.observeLockWait(holder, f.roomClosed(), nil)
			})
			f.requireClosed()
			if pass {
				if after := storedRows(f.t, f.database, f.room); len(after) != 1 {
					f.t.Errorf("the pass's close left %d stored rows; the room close should compact the %d aged rows into one", len(after), len(before))
				}
			}
		}, want
	}
}

const backgroundShareID = "background-census-share"

func backgroundShare(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	query := roombus.Query{ID: backgroundShareID, Room: f.room}
	return func() {
		holder := holdBackgroundPGLock(f.t, f.database, "lock table artifact_deletions in access exclusive mode")
		f.observeLockWait(holder, startBackgroundCallback(func() { f.invoke(query) }), nil)
		f.requireShareAnswer()
	}, nil
}

func (f *backgroundCensusFixture) requireShareAnswer() {
	f.t.Helper()
	if !f.answered || !f.answer.Holds || f.answer.TooLarge {
		f.t.Errorf("the share callback did not answer for the resident document: answered %t, %+v", f.answered, f.answer)
	}
}

func (f *backgroundCensusFixture) requireLastActor() {
	f.t.Helper()
	owed, actor, err := readOwedSettlement(f.ctx, f.database.Pool, f.room)
	if err != nil || !owed || actor == nil || actor.ID != backgroundCensusActor.ID {
		f.t.Errorf("read back the stored editor: owed=%t, actor=%+v (%v)", owed, actor, err)
	}
}

type backgroundTraceKey struct{}

type backgroundTraceCall struct {
	conn       *pgx.Conn
	wire       int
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
	wire, _ := r.sent.ConnectionOf(conn)
	return context.WithValue(ctx, backgroundTraceKey{}, backgroundTraceCall{
		conn: conn, wire: wire, first: len(r.sent.Statements()), sql: sql,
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

var (
	backgroundLiftIn  = backgroundSQL("savepoint dispatch_lifted_prepare; " + store.LiftDefaultStatementTimeout)
	backgroundLiftOut = "rollback to savepoint dispatch_lifted_prepare; release savepoint dispatch_lifted_prepare"
)

const backgroundBatchClock = "select clock_timestamp()"

func backgroundSQL(sql string) string {
	return strings.ToLower(strings.Join(strings.Fields(sql), " "))
}

func (r *backgroundWireTrace) connections(t testing.TB, statements []storetest.SentStatement, first int) (map[int]*pgx.Conn, map[int]bool) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	connections := make(map[int]*pgx.Conn)
	beforeBegin := make(map[int]bool)
	lifts := make(map[int]map[*pgx.Conn]bool)
	for _, call := range r.calls {
		if call.end < first || (call.end == first && call.first < first) {
			continue
		}
		if call.first < first || call.end > len(statements) {
			t.Errorf("PostgreSQL call crossed the census boundary: %q", call.sql)
			continue
		}
		if call.wire == 0 {
			t.Errorf("a pgx call on %s has no wire connection number: %q", backgroundConnection(call.conn, 0), call.sql)
			continue
		}
		counts := make(map[string]int)
		for _, sql := range call.sql {
			counts[sql]++
		}
		matches := make(map[string][]int)
		var sent, wired []int
		for i := call.first; i < call.end; i++ {
			if statements[i].Connection != call.wire {
				continue
			}
			wired = append(wired, i)
			if sql := statements[i].SQL; counts[sql] != 0 {
				matches[sql] = append(matches[sql], i)
			} else if sql := backgroundSQL(sql); sql == backgroundLiftIn || sql == backgroundLiftOut {
				if lifts[i] == nil {
					lifts[i] = make(map[*pgx.Conn]bool)
				}
				lifts[i][call.conn] = true
				continue
			}
			sent = append(sent, i)
		}
		stopped := call.failed && skippedAfterFailure(statements, sent, call.sql)
		for _, i := range clockReadsBeforeBegin(statements, wired, counts) {
			beforeBegin[i] = true
		}
		for sql, count := range counts {
			indices := matches[sql]
			if len(indices) != count && (!stopped || len(indices) > count) {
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
	for i, conns := range lifts {
		if connections[i] != nil || len(conns) != 1 {
			continue
		}
		for conn := range conns {
			connections[i] = conn
		}
	}
	return connections, beforeBegin
}

func clockReadsBeforeBegin(statements []storetest.SentStatement, wired []int, queued map[string]int) []int {
	var reads []int
	for k := 0; k+1 < len(wired); k++ {
		read, next := statements[wired[k]], statements[wired[k+1]]
		begins := backgroundSQL(next.SQL)
		if backgroundSQL(read.SQL) == backgroundBatchClock && queued[read.SQL] != 0 && queued[next.SQL] != 0 &&
			(begins == "begin" || strings.HasPrefix(begins, "begin ")) {
			reads = append(reads, wired[k])
		}
	}
	return reads
}

func backgroundConnection(conn *pgx.Conn, wire int) string {
	if conn == nil || conn.PgConn() == nil {
		return fmt.Sprintf("wire connection %d", wire)
	}
	return fmt.Sprintf("pool %q (backend %d, wire connection %d)", conn.Config().RuntimeParams["application_name"], conn.PgConn().PID(), wire)
}

func skippedAfterFailure(statements []storetest.SentStatement, observed []int, queued []string) bool {
	if len(observed) == 0 || len(observed) >= len(queued) || !statements[observed[len(observed)-1]].Failed {
		return false
	}
	for k, i := range observed {
		if statements[i].SQL != queued[k] || k < len(observed)-1 && statements[i].Failed {
			return false
		}
	}
	return true
}

func TestTheCensusExcusesOnlyTheStatementsAFailedPipelineSkips(t *testing.T) {
	t.Parallel()
	queued := []string{"select 1", "select 2", "select 3"}
	for _, c := range []struct {
		name string
		wire []storetest.SentStatement
		want bool
	}{
		{"the statements after the failed one are missing", []storetest.SentStatement{{SQL: "select 1"}, {SQL: "select 2", Failed: true}}, true},
		{"a statement before the failed one is missing", []storetest.SentStatement{{SQL: "select 2", Failed: true}}, false},
		{"a statement is missing after one that did not fail", []storetest.SentStatement{{SQL: "select 1"}, {SQL: "select 2"}}, false},
		{"the statements arrived out of order", []storetest.SentStatement{{SQL: "select 2"}, {SQL: "select 1", Failed: true}}, false},
		{"a statement failed before the last one", []storetest.SentStatement{{SQL: "select 1", Failed: true}, {SQL: "select 2", Failed: true}}, false},
		{"no statement is missing", []storetest.SentStatement{{SQL: "select 1"}, {SQL: "select 2"}, {SQL: "select 3", Failed: true}}, false},
	} {
		observed := make([]int, len(c.wire))
		for i := range c.wire {
			observed[i] = i
		}
		if got := skippedAfterFailure(c.wire, observed, queued); got != c.want {
			t.Errorf("%s: excused = %v, want %v", c.name, got, c.want)
		}
	}
}

type backgroundCensusRecorder struct {
	*testing.T
	mu       sync.Mutex
	messages []string
}

func (r *backgroundCensusRecorder) Errorf(format string, args ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.messages = append(r.messages, fmt.Sprintf(format, args...))
}

func (r *backgroundCensusRecorder) Fatalf(format string, args ...any) {
	r.Errorf(format, args...)
	r.T.Fatalf(format, args...)
}

func TestTheCensusExcusesOnlyRoomOwnershipWritesOnTheCompactionPool(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	main, err := database.Pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer main.Release()
	pool, err := database.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	compaction, err := pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer compaction.Release()

	const take = "with taken as (update doc_room_state set owner = $2 where artifact_id = $1 returning artifact_id) select artifact_id from taken"
	const update = "update artifacts set name = $2 where id = $1"
	for _, row := range []struct {
		name string
		conn *pgx.Conn
		sql  string
		want string
	}{
		{name: "ownership write on compaction", conn: compaction.Conn(), sql: take},
		{name: "ownership write on main", conn: main.Conn(), sql: take, want: "SQL outside a bounded transaction"},
		{name: "other write on compaction", conn: compaction.Conn(), sql: update, want: "SQL outside a bounded transaction"},
	} {
		t.Run(row.name, func(t *testing.T) {
			statements := []storetest.SentStatement{{SQL: row.sql, Connection: 1}}
			trace := &backgroundWireTrace{calls: []backgroundTraceCall{{conn: row.conn, wire: 1, first: 0, end: 1, sql: []string{row.sql}}}}
			recorder := &backgroundCensusRecorder{T: t}
			connections, beforeBegin := trace.connections(recorder, statements, 0)
			checkBackgroundStatements(recorder, statements, connections, beforeBegin, 0)
			if row.want == "" {
				if len(recorder.messages) != 0 {
					t.Errorf("the census refused the ownership write: %q", recorder.messages)
				}
				return
			}
			if len(recorder.messages) != 1 || !strings.Contains(recorder.messages[0], row.want) {
				t.Errorf("the census reported %q, want one error containing %q", recorder.messages, row.want)
			}
		})
	}
}

func TestTheCensusExcusesAClockReadOnlyWhereItsConnectionsNextStatementIsABeginOfItsCall(t *testing.T) {
	t.Parallel()
	on := func(wire int, sql string) storetest.SentStatement {
		return storetest.SentStatement{SQL: sql, Connection: wire}
	}
	conn := new(pgx.Conn)
	queued := []string{backgroundBatchClock, "begin"}
	for _, c := range []struct {
		name    string
		wire    []storetest.SentStatement
		calls   []backgroundTraceCall
		refused bool
	}{
		{
			"a pool ping on the read's connection comes between the read and the BEGIN of its call",
			[]storetest.SentStatement{on(1, backgroundBatchClock), on(1, storetest.PoolPing), on(1, "begin")},
			[]backgroundTraceCall{{conn: conn, wire: 1, first: 0, end: 3, sql: queued}},
			true,
		},
		{
			"a pool ping on another connection comes between the read and the BEGIN of its call",
			[]storetest.SentStatement{on(1, backgroundBatchClock), on(2, storetest.PoolPing), on(1, "begin")},
			[]backgroundTraceCall{{conn: conn, wire: 1, first: 0, end: 3, sql: queued}},
			false,
		},
		{
			"the read ends one call and the BEGIN starts the next call on its connection",
			[]storetest.SentStatement{on(1, backgroundBatchClock), on(1, "begin")},
			[]backgroundTraceCall{
				{conn: conn, wire: 1, first: 0, end: 1, sql: []string{backgroundBatchClock}},
				{conn: conn, wire: 1, first: 1, end: 2, sql: []string{"begin"}},
			},
			true,
		},
		{
			"the BEGIN of its call follows the read on its connection",
			[]storetest.SentStatement{on(1, backgroundBatchClock), on(1, "begin")},
			[]backgroundTraceCall{{conn: conn, wire: 1, first: 0, end: 2, sql: queued}},
			false,
		},
		{
			"another statement of its call comes between the read and the BEGIN",
			[]storetest.SentStatement{on(1, backgroundBatchClock), on(1, "select 1"), on(1, "begin")},
			[]backgroundTraceCall{{conn: conn, wire: 1, first: 0, end: 3, sql: []string{backgroundBatchClock, "select 1", "begin"}}},
			true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			recorder := &backgroundCensusRecorder{T: t}
			trace := &backgroundWireTrace{calls: c.calls}
			connections, beforeBegin := trace.connections(recorder, c.wire, 0)
			checkBackgroundStatements(recorder, c.wire, connections, beforeBegin, 0)
			var clock []string
			for _, message := range recorder.messages {
				if strings.Contains(message, backgroundBatchClock) {
					clock = append(clock, message)
				}
			}
			if refused := len(clock) != 0; refused != c.refused {
				t.Errorf("the census refused the read of the server's clock: %t (%q), want %t; all its errors: %q", refused, clock, c.refused, recorder.messages)
			}
		})
	}
}

func TestTheCensusExcusesAShortFailedCallOnlyWhenItsConnectionSentAPrefixOfItsQueue(t *testing.T) {
	t.Parallel()
	on := func(wire int, sql string, failed bool) storetest.SentStatement {
		return storetest.SentStatement{SQL: sql, Connection: wire, Failed: failed}
	}
	conn := new(pgx.Conn)
	queued := []string{"select 1", "select 2", "select 3"}
	for _, c := range []struct {
		name    string
		wire    []storetest.SentStatement
		refused bool
	}{
		{
			"the statements after the failed one are missing",
			[]storetest.SentStatement{on(1, "select 1", false), on(1, "select 2", true)},
			false,
		},
		{
			"a pool ping on the call's connection comes before the failed statement",
			[]storetest.SentStatement{on(1, "select 1", false), on(1, storetest.PoolPing, false), on(1, "select 2", true)},
			true,
		},
		{
			"a pool ping on another connection comes before the failed statement",
			[]storetest.SentStatement{on(1, "select 1", false), on(2, storetest.PoolPing, false), on(1, "select 2", true)},
			false,
		},
		{
			"a statement failed before the last one",
			[]storetest.SentStatement{on(1, "select 1", true), on(1, "select 2", true)},
			true,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			recorder := &backgroundCensusRecorder{T: t}
			trace := &backgroundWireTrace{calls: []backgroundTraceCall{{conn: conn, wire: 1, first: 0, end: len(c.wire), sql: queued, failed: true}}}
			connections, beforeBegin := trace.connections(recorder, c.wire, 0)
			checkBackgroundStatements(recorder, c.wire, connections, beforeBegin, 0)
			var missing []string
			for _, message := range recorder.messages {
				if strings.Contains(message, "cannot assign") {
					missing = append(missing, message)
				}
			}
			if refused := len(missing) != 0; refused != c.refused {
				t.Errorf("the census refused the short failed call: %t (%q), want %t; all its errors: %q", refused, missing, c.refused, recorder.messages)
			}
		})
	}
}

func compactionOwnershipWrite(conn *pgx.Conn, sql string) bool {
	return writeSQL.MatchString(sql) && ownershipSQL.MatchString(sql) && strings.Contains(sql, "update doc_room_state ") &&
		conn.PgConn() != nil && conn.Config().RuntimeParams["application_name"] == "dispatch-compaction"
}

func checkBackgroundStatements(t testing.TB, statements []storetest.SentStatement, connections map[int]*pgx.Conn, beforeBegin map[int]bool, offset int) {
	t.Helper()
	type phase int
	const (
		outside phase = iota
		needsLimits
		bounded
		unbounded
	)
	open := make(map[*pgx.Conn]phase)
	lifted := make(map[*pgx.Conn]bool)
	type owed struct {
		sql  string
		left int
	}
	parts := make(map[*pgx.Conn]owed)
	clocked := make(map[int]bool)
	for i, statement := range statements {
		sql := backgroundSQL(statement.SQL)
		opens := sql == "begin" || strings.HasPrefix(sql, "begin ")
		if clocked[statement.Connection] {
			delete(clocked, statement.Connection)
			if !opens {
				t.Errorf("SQL outside a bounded transaction on wire connection %d: %q, and %q after it, not a BEGIN", statement.Connection, backgroundBatchClock, sql)
			}
		}
		if sql == storetest.PoolPing ||
			(statement.ConnectionFirst && sql == store.RecordDefaultStatementTimeoutQuery) {
			continue
		}
		conn := connections[offset+i]
		if conn == nil {
			t.Errorf("cannot identify the PostgreSQL connection for %q", sql)
			continue
		}
		who := backgroundConnection(conn, statement.Connection)
		if rest := parts[conn]; rest.left > 0 {
			parts[conn] = owed{rest.sql, rest.left - 1}
			if sql == rest.sql {
				continue
			}
			t.Errorf("a simple query on %s recorded fewer statements than its text holds: %q", who, rest.sql)
			delete(parts, conn)
		}
		switch {
		case sql == backgroundLiftIn:
			if statement.Failed || open[conn] != bounded || lifted[conn] {
				t.Errorf("a lifted prepare on %s outside a bounded transaction", who)
			}
			lifted[conn] = true
			parts[conn] = owed{sql, strings.Count(sql, ";")}
			continue
		case sql == backgroundLiftOut:
			if statement.Failed || !lifted[conn] {
				t.Errorf("the end of a lifted prepare on %s without its start", who)
			}
			delete(lifted, conn)
			parts[conn] = owed{sql, strings.Count(sql, ";")}
			continue
		case lifted[conn]:
			t.Errorf("a statement on %s ran under a lifted statement timeout: %q", who, sql)
		}
		if open[conn] == needsLimits {
			limit, _ := statement.Text(0)
			span, err := time.ParseDuration(limit)
			if statement.SQL != store.LimitTransactionToDeadlineQuery || statement.Failed || err != nil || span <= 0 || span > 5*time.Second {
				t.Errorf("first statement after BEGIN on %s did not set server transaction limits of at most 5s: %q (limit %q)",
					who, sql, limit)
				open[conn] = unbounded
			} else {
				open[conn] = bounded
				continue
			}
		}
		switch {
		case opens:
			if statement.Failed || open[conn] != outside {
				t.Errorf("unexpected BEGIN: %q (SQLSTATE %s)", sql, statement.Code)
			}
			open[conn] = needsLimits
		case sql == "commit" || sql == "rollback":
			if open[conn] == outside {
				t.Errorf("%q without a recorded BEGIN", sql)
			}
			delete(open, conn)
		case open[conn] == outside && sql == backgroundBatchClock && !statement.Failed && beforeBegin[offset+i]:
			clocked[statement.Connection] = true
		case open[conn] == outside && compactionOwnershipWrite(conn, sql):
		case open[conn] == outside:
			t.Errorf("SQL outside a bounded transaction on %s: %q", who, sql)
		}
	}
	if len(open) != 0 {
		t.Errorf("%d PostgreSQL transactions have no recorded COMMIT or ROLLBACK", len(open))
	}
	if len(lifted) != 0 {
		t.Errorf("%d lifted prepares have no recorded end", len(lifted))
	}
	if len(clocked) != 0 {
		t.Errorf("%d reads of the server's clock (%q) outside a transaction have no BEGIN after them", len(clocked), backgroundBatchClock)
	}
}
