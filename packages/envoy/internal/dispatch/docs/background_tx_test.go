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
		checkBackgroundStatements(t, statements[first:], connections, first)
		for _, fragment := range want {
			found := false
			for _, stmt := range statements[first:] {
				if !stmt.Failed && strings.Contains(stmt.SQL, fragment) {
					found = true
					break
				}
			}
			if !found {
				t.Errorf("callback did not send a successful PostgreSQL statement containing %q", fragment)
			}
		}
		if name == documentQueryChannel {
			f.requireShareAnswer(statements[first:], connections, first)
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
		}, []string{"from bounds"}
	}
}

func backgroundReplacedHistory(f *backgroundCensusFixture) (func(), []string) {
	f.document()
	replaceStoredHistory(f.t, f.database, f.room, "Rebuilt on the other process.\n")
	return func() {
		f.invoke(f.room)
		f.drain()
		f.requireClosed()
	}, []string{"from bounds", "coalesce(min(version), 0), coalesce(max(version), 0)"}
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
	if _, err := f.database.Pool.Exec(f.ctx, `update issues set closed_at = now() where key = $1`, f.issue); err != nil {
		f.t.Fatal(err)
	}
	return func() {
		f.invoke(f.issue)
		f.drain()
		f.requireClosed()
	}, []string{"join issues", "select marked_at, last_actor from doc_settlements_pending"}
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
	}, []string{"join issues", "select last_actor from doc_settlements_pending"}
}

func backgroundRemoval(reconnect bool) backgroundCensusCase {
	return func(f *backgroundCensusFixture) (func(), []string) {
		f.document()
		markDocumentDeleted(f.t, f.database, f.issue, f.room)
		want := []string{"as owner_lock"}
		if reconnect {
			want = append(want, "artifact_retirements")
		}
		return func() {
			f.invoke(f.room)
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
	}, []string{"from doc_updates", "delete from doc_updates"}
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
	payload := f.payload(roomQuery{ID: backgroundShareID, Sender: "other-process", Room: f.room, Kind: roomQueryShare})
	return func() { f.invoke(payload) }, []string{"max(d.delete_count)", "pg_notify"}
}

func (f *backgroundCensusFixture) requireShareAnswer(statements []storetest.SentStatement, connections map[int]*pgx.Conn, offset int) {
	f.t.Helper()
	for i, stmt := range statements {
		if stmt.Failed || stmt.SQL != `select pg_notify($1, $2)` {
			continue
		}
		channel, _ := stmt.Text(0)
		payload, _ := stmt.Text(1)
		var answer roomAnswerPart
		if channel == documentAnswerChannel && json.Unmarshal([]byte(payload), &answer) == nil &&
			answer.ID == backgroundShareID && answer.Process == f.service.processID && answer.Holds && answer.Last {
			if conn := connections[offset+i]; conn == nil || conn != f.service.roomSyncSender.conn {
				f.t.Error("the share answer did not use the dedicated room-sync sender")
			}
			return
		}
	}
	f.t.Error("the share callback did not send a room answer for the resident document")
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
		_, actor, err := readOwedSettlement(f.ctx, f.database.Pool, f.room)
		if err != nil || actor == nil || actor.ID != backgroundCensusActor.ID {
			f.t.Errorf("read back the closing editor: %+v (%v)", actor, err)
		}
	}, []string{"doc_settlements_pending"}
}

const backgroundLimitsSQL = `select set_config('transaction_timeout', $1, true), set_config('statement_timeout', $1, true), set_config('lock_timeout', $1, true)`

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

func checkBackgroundStatements(t *testing.T, statements []storetest.SentStatement, connections map[int]*pgx.Conn, offset int) {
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
		application, _ := statement.Text(0)
		if sql == storetest.PoolPing ||
			(sql == `select set_config('application_name', $1, false)` && strings.HasPrefix(application, roomSyncSenderApplicationPrefix)) ||
			(statement.ConnectionFirst && sql == store.RecordDefaultStatementTimeoutQuery) {
			continue
		}
		conn := connections[offset+i]
		if conn == nil {
			t.Errorf("cannot identify the PostgreSQL connection for %q", sql)
			continue
		}
		pool := conn.Config().RuntimeParams["application_name"]
		if open[conn] == needsLimits {
			limit, _ := statement.Text(0)
			span, err := time.ParseDuration(limit)
			if sql != backgroundLimitsSQL || statement.Failed || err != nil || span <= 0 || span > 5*time.Second {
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
