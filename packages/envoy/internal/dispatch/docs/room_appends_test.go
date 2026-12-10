package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A browser's keystrokes reach the store through the room's persistence, one call per update
// (PersistCoalesceWindow = -1). The tests here are about what those calls cost the database and
// what they leave in it when a room's updates queue up behind each other: the store takes the
// updates a room has queued together, in one transaction on connections of the rooms' own, and
// leaves exactly the rows the same updates stored one at a time leave.

// statementTracer records every round trip the connections of one store make to Postgres: each
// statement sent on its own (pgx.QueryTracer) and each pipeline (pgx.BatchTracer), a pipeline
// being one round trip however many statements it carries. It is installed on the store's
// connection configuration (storetest.Traced), and every pool the store opens later is opened from a
// copy of that configuration (store.Pool.separate), so it sees the shared pool's connections and
// those of the rooms pool and of any pool of the rooms' own alike.
//
// A test asks it three things. How many round trips a browser append makes holding its document's
// lock (lockedAppends): the span, on one connection, from the session pg_advisory_lock of the
// document to its pg_advisory_unlock, both included, for each span that wrote a row of doc_updates
// - one span per append transaction, which is how the store takes a room's updates. How many
// statements of some text the store sent for one document (statements), such as a lock statement.
// And which backend sent an append's opening lock (lockingBackend).
//
// What it does not count is a statement's preparation. pgx describes a statement it has not seen
// on a connection before in a round trip of its own, once per connection and statement text, so
// that round trip is a property of a connection's first use, not of what the code sends each time.
// The count is of the statements and pipelines the code sends, which is what the code decides.
type statementTracer struct {
	mu    sync.Mutex
	trips []tracedTrip
}

// tracedTrip is one statement, or one pipeline of statements, a connection sent.
type tracedTrip struct {
	conn       *pgx.Conn
	statements []tracedStatement
	pipeline   bool
}

type tracedStatement struct {
	sql  string
	args []any
}

// names reports whether the statement's first argument is room, as every statement of a
// document's lock and rows passes it.
func (statement tracedStatement) names(room string) bool {
	return len(statement.args) > 0 && fmt.Sprint(statement.args[0]) == room
}

func (t *statementTracer) record(conn *pgx.Conn, statements []tracedStatement, pipeline bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.trips = append(t.trips, tracedTrip{conn: conn, statements: statements, pipeline: pipeline})
}

func (t *statementTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.record(conn, []tracedStatement{{sql: data.SQL, args: data.Args}}, false)
	return ctx
}

func (t *statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *statementTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]tracedStatement, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, tracedStatement{sql: queued.SQL, args: queued.Arguments})
	}
	t.record(conn, statements, true)
	return ctx
}

func (t *statementTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t *statementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// mark is where the round trips recorded from now on start, for a later count since it.
func (t *statementTracer) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.trips)
}

// lockedAppends is, for each append transaction of room's document since mark, how many round trips
// its connection made from its session lock of the document to that lock's release, both included:
// each span between a pg_advisory_lock and a pg_advisory_unlock of the document, on one connection,
// that wrote a row of doc_updates.
func (t *statementTracer) lockedAppends(room string, since int) []int {
	t.mu.Lock()
	defer t.mu.Unlock()
	type span struct {
		trips   int
		appends bool
	}
	open := make(map[*pgx.Conn]*span)
	var appends []int
	for _, trip := range t.trips[since:] {
		current := open[trip.conn]
		if current == nil {
			for _, statement := range trip.statements {
				if strings.Contains(statement.sql, "pg_advisory_lock(hashtext(") && statement.names(room) {
					current = &span{}
					open[trip.conn] = current
					break
				}
			}
			if current == nil {
				continue
			}
		}
		current.trips++
		for _, statement := range trip.statements {
			if strings.Contains(statement.sql, "insert into doc_updates") {
				current.appends = true
			}
		}
		for _, statement := range trip.statements {
			if strings.Contains(statement.sql, "pg_advisory_unlock(hashtext(") && statement.names(room) {
				if current.appends {
					appends = append(appends, current.trips)
				}
				delete(open, trip.conn)
				break
			}
		}
	}
	return appends
}

// statements is how many statements naming room, whose text contains text, were sent since mark,
// a pipeline's counted one by one.
func (t *statementTracer) statements(room, text string, since int) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	count := 0
	for _, trip := range t.trips[since:] {
		for _, statement := range trip.statements {
			if strings.Contains(statement.sql, text) && statement.names(room) {
				count++
			}
		}
	}
	return count
}

// lockingBackend waits for the append's opening pipeline. A compaction takes the same session
// lock but sends the statement on its own.
func (t *statementTracer) lockingBackend(tb *testing.T, room string, since int) uint32 {
	tb.Helper()
	return testwait.Until(tb, fmt.Sprintf("the backend sending the append's session lock for %s", room), func() (uint32, bool) {
		return t.findLockingBackend(room, since)
	})
}

// findLockingBackend reads the same opening pipeline without waiting, so a caller can also
// observe that the append has already landed.
func (t *statementTracer) findLockingBackend(room string, since int) (uint32, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, trip := range t.trips[since:] {
		if !trip.pipeline || len(trip.statements) == 0 {
			continue
		}
		if first := trip.statements[0]; strings.Contains(first.sql, "pg_advisory_lock(hashtext(") && first.names(room) {
			return trip.conn.PgConn().PID(), true
		}
	}
	return 0, false
}

// holdRoomAppendLock takes the document lock for a test that needs to inspect its waiters
// through the holder's transaction (storetest.WaitForQueuedBehind).
func holdRoomAppendLock(t *testing.T, database *store.Store, artifactID string) (pgx.Tx, func()) {
	t.Helper()
	ctx := context.Background()
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction holding the document's lock: %v", err)
	}
	unlock := sync.OnceFunc(func() {
		if err := holder.Rollback(ctx); err != nil {
			t.Errorf("release the document lock: %v", err)
		}
	})
	testcleanup.Add(t, unlock)
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(hashtext($1))`, artifactID); err != nil {
		t.Fatalf("take the document lock: %v", err)
	}
	return holder, unlock
}

// storedVersionsAfter is every version of artifactID's stored updates past after, in order.
func storedVersionsAfter(t *testing.T, database *store.Store, artifactID string, after int64) []int64 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select version from doc_updates where artifact_id = $1 and version > $2 order by version
	`, artifactID, after)
	if err != nil {
		t.Fatalf("read the document's stored versions: %v", err)
	}
	versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatalf("read the document's stored versions: %v", err)
	}
	return versions
}

// typeInRoom is a keystroke of actor's browser, connected on connection, in artifactID's resident
// room: the room applies it with actor connected, so its update observer credits actor alone, and
// ygo's persistence takes it from there. Unlike editAsConnectedPeer it does not warm the room
// first - a warm is a Server.Apply, whose injection check reads the issue through the shared pool
// (allowInject) - so the store's own work for the keystroke is all the keystroke costs.
func typeInRoom(t *testing.T, service *Service, artifactID string, connection uint64, actor model.Actor, edit func(*pmdoc.Node) *pmdoc.Node) *crdt.Doc {
	t.Helper()
	service.addConnection(artifactID, connection, actor)
	defer service.removeConnection(artifactID, connection)
	return editAsPeer(t, service, artifactID, edit)
}

// A room whose browser types twenty keystrokes while its first append waits for the document's
// lock - another writer holds it, as a settlement or a live write does - queues the other nineteen
// behind that append. Stored one at a time, each of them takes a connection of the shared request
// pool and about ten round trips under the document's lock, so a person typing costs the API's
// requests a connection per keystroke. The queued updates are stored together instead: in fewer
// transactions than updates, as consecutive rows in the order the room applied them, each
// transaction in at most three round trips, and on connections of the rooms' own, so the shared
// pool hands the room none.
func TestQueuedBrowserUpdatesOfOneRoomCommitInOneTransactionOffTheSharedPool(t *testing.T) {
	t.Parallel()
	const queued = 20
	ctx := context.Background()
	database := storetest.Open(t)
	tracer := &statementTracer{}
	traced := storetest.TracedStore(t, database, tracer)
	// The test's own reads and its hold of the document's lock go through a store of their own,
	// so the traced store's shared pool counts the room's acquisitions alone.
	observer := storetest.SecondProcess(t, database)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, traced)
	// The keystrokes go straight into the room's document while another connection holds the
	// document's lock (typeInRoom, editAsPeer), so ygo's idle sweep must not retire the room under
	// them (holdRoomsResident).
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	before := storedHead(t, observer, artifactID)

	holder, unlock := holdRoomAppendLock(t, observer, artifactID)
	since := tracer.mark()
	sharedBefore := traced.Pool.Stat().AcquireCount()
	for keystroke := range queued {
		typeInRoom(t, service, artifactID, 1, alice, appendBlocks(t, fmt.Sprintf("Keystroke %d.\n", keystroke)))
	}
	storetest.WaitForQueuedBehind[struct{}](t, holder, tracer.lockingBackend(t, artifactID, since), nil)
	unlock()
	testwait.Until(t, "every queued update to be stored (stored head)", func() (int64, bool) {
		head := storedHead(t, observer, artifactID)
		return head, head >= before+queued
	})
	waitForLandedAppends(t, service, artifactID)
	sharedAcquired := traced.Pool.Stat().AcquireCount() - sharedBefore

	versions := storedVersionsAfter(t, observer, artifactID, before)
	want := make([]int64, 0, queued)
	for version := before + 1; version <= before+queued; version++ {
		want = append(want, version)
	}
	if !slices.Equal(versions, want) {
		t.Errorf("the queued updates are stored at versions %v, want the consecutive %v", versions, want)
	}
	transactions := tracer.lockedAppends(artifactID, since)
	switch {
	case len(transactions) == 0:
		t.Errorf("no append transaction of the document was seen under its session lock, so nothing here counts what it says")
	case len(transactions) >= queued:
		t.Errorf("the %d queued updates committed in %d transactions, want fewer than %d", queued, len(transactions), queued)
	}
	for index, trips := range transactions {
		if trips > 3 {
			t.Errorf("append transaction %d of %d made %d round trips under the document's lock (all of them: %v), want at most 3",
				index+1, len(transactions), trips, transactions)
			break
		}
	}
	if sharedAcquired != 0 {
		t.Errorf("the room took %d connections of the shared request pool to store its %d updates, want none", sharedAcquired, queued)
	}
}

// creditedStep is one browser update of a credit scenario: who was connected while the room
// applied it, nobody when author is nil, and beside it a second connection when beside is not
// nil, so no one peer made the update and both are credited with it; and whether a committed
// version listed its credit before its append took it (UpdateCredit.take answers include=false
// then).
type creditedStep struct {
	author   *model.Actor
	beside   *model.Actor
	consumed bool
}

// storeCreditedUpdates makes steps' updates in artifactID's room and returns the head the store
// stood at before them. together queues every update behind the document's lock, held by another
// connection until all of them are in the room, so the store takes them as one queue; otherwise
// each is stored before the next is made. A consumed step's credit is marked consumed while its
// append waits for that lock, as a version that listed it and committed first would leave it.
func storeCreditedUpdates(t *testing.T, service *Service, tracer *statementTracer, observer *store.Store, artifactID string, steps []creditedStep, together bool) int64 {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	base := storedHead(t, observer, artifactID)
	var unlock func()
	var holder pgx.Tx
	var since int
	if together {
		holder, unlock = holdRoomAppendLock(t, observer, artifactID)
		since = tracer.mark()
	}
	for index, step := range steps {
		if !together {
			unlock = holdDocumentLock(t, observer, artifactID)
		}
		edit := appendBlocks(t, fmt.Sprintf("Update %d.\n", index))
		if step.beside != nil {
			service.addConnection(artifactID, uint64(len(steps)+index+1), *step.beside)
		}
		if step.author != nil {
			typeInRoom(t, service, artifactID, uint64(index+1), *step.author, edit)
		} else {
			editAsPeer(t, service, artifactID, edit)
		}
		if step.beside != nil {
			service.removeConnection(artifactID, uint64(len(steps)+index+1))
		}
		if step.consumed {
			state := service.lockState(artifactID)
			record := state.inflight[state.creditSeq.Load()]
			if record != nil {
				record.consumed = true
			}
			service.unlockState(artifactID, state)
			if record == nil {
				t.Fatalf("update %d's credit is not in flight while its append waits for the document's lock", index)
			}
		}
		if !together {
			unlock()
			waitForLandedAppends(t, service, artifactID)
		}
	}
	if together {
		storetest.WaitForQueuedBehind[struct{}](t, holder, tracer.lockingBackend(t, artifactID, since), nil)
		unlock()
		waitForLandedAppends(t, service, artifactID)
	}
	return base
}

// creditRows is what a document's updates left of their credit: its pending authors, each with the
// update that recorded it counted from base, and its pending settlement's latest edit source and
// latest person sender, with that person's id.
type creditRows struct {
	authors      []string
	owed         bool
	lastActor    string
	lastPerson   string
	lastPersonID string
}

func creditRowsSince(t *testing.T, database *store.Store, artifactID string, base int64) creditRows {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select actor_kind || '/' || actor_id || ' at update ' || (written_through - $2)
		from doc_pending_authors where artifact_id = $1 order by 1
	`, artifactID, base)
	if err != nil {
		t.Fatalf("read the document's pending authors: %v", err)
	}
	authors, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document's pending authors: %v", err)
	}
	var lastActor, lastPerson, lastPersonID *string
	err = database.Pool.QueryRow(ctx, `
		select last_actor::text, last_person::text, last_person->>'id' from doc_settlements_pending where artifact_id = $1
	`, artifactID).Scan(&lastActor, &lastPerson, &lastPersonID)
	if errors.Is(err, pgx.ErrNoRows) {
		return creditRows{authors: authors}
	}
	if err != nil {
		t.Fatalf("read the document's pending settlement: %v", err)
	}
	found := creditRows{authors: authors, owed: true}
	if lastActor != nil {
		found.lastActor = *lastActor
	}
	if lastPerson != nil {
		found.lastPerson = *lastPerson
	}
	if lastPersonID != nil {
		found.lastPersonID = *lastPersonID
	}
	return found
}

// The rows a room's queued updates leave are the rows the same updates leave stored one at a time:
// a pending author per credited update, recorded at that update's own version, none for a credit a
// committed version already listed, and a pending settlement whose latest edit source is the last
// credited update's actor when that update names one, and is kept otherwise, and whose latest
// person sender is what the credited updates do to it in order by latestPersonOf: a person's
// update names that person, a two-peer update crediting a person clears it, and a session's update
// leaves it (updateOwedStatement). Each scenario is made twice on two documents, queued and one at
// a time.
func TestABatchLeavesThePendingAuthorRowsOneAtATimeAppendsLeave(t *testing.T) {
	t.Parallel()
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	carol := model.Actor{Kind: "session", ID: "carol"}
	dave := model.Actor{Kind: "session", ID: "dave"}
	// person is the id of the latest person sender the steps leave, "" for none.
	cases := []struct {
		name   string
		steps  []creditedStep
		person string
	}{
		{name: "credits not consumed", steps: []creditedStep{{author: &alice}, {author: &bob}, {author: &alice}, {author: &carol}}, person: "alice"},
		{name: "credits consumed", steps: []creditedStep{{author: &alice, consumed: true}, {author: &bob}, {author: &carol, consumed: true}, {author: &alice}}, person: "alice"},
		{name: "the last credit consumed", steps: []creditedStep{{author: &alice}, {author: &bob, consumed: true}}, person: "alice"},
		{name: "no connected author", steps: []creditedStep{{author: &alice}, {}, {author: &bob}, {}}, person: "bob"},
		{name: "a person's update before a session's", steps: []creditedStep{{author: &bob}, {author: &carol}}, person: "bob"},
		{name: "a two-peer update clears the person a session's update then keeps", steps: []creditedStep{{author: &alice}, {author: &bob, beside: &carol}, {author: &dave}}, person: ""},
		{name: "a two-peer update of sessions keeps the person", steps: []creditedStep{{author: &alice}, {author: &carol, beside: &dave}}, person: "alice"},
	}
	database := storetest.Open(t)
	observer := storetest.SecondProcess(t, database)
	tracer := &statementTracer{}
	service, _ := newTestServiceInstance(t, storetest.TracedStore(t, database, tracer))
	// Each scenario's updates go straight into the room's document while another connection holds
	// the document's lock (storeCreditedUpdates, editAsPeer), so ygo's idle sweep must not retire
	// the room under them (holdRoomsResident).
	holdRoomsResident(t, service)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			// Not parallel: the credit scenarios share this database and service.
			queuedDoc := createDocument(t, database, "# First")
			oneByOneDoc := createDocument(t, database, "# First")
			for _, artifactID := range []string{queuedDoc, oneByOneDoc} {
				seedServiceText(t, service, artifactID, "First.\n")
				settleCurrentGeneration(t, service, artifactID)
			}
			queuedBase := storeCreditedUpdates(t, service, tracer, observer, queuedDoc, test.steps, true)
			oneByOneBase := storeCreditedUpdates(t, service, tracer, observer, oneByOneDoc, test.steps, false)
			queued := creditRowsSince(t, observer, queuedDoc, queuedBase)
			oneByOne := creditRowsSince(t, observer, oneByOneDoc, oneByOneBase)
			if !slices.Equal(queued.authors, oneByOne.authors) || queued.owed != oneByOne.owed || queued.lastActor != oneByOne.lastActor {
				t.Errorf("the queued updates left pending authors %q and a pending settlement %t naming %q; one at a time the same updates left %q, %t, %q",
					queued.authors, queued.owed, queued.lastActor, oneByOne.authors, oneByOne.owed, oneByOne.lastActor)
			}
			if queued.lastPerson != oneByOne.lastPerson {
				t.Errorf("the queued updates left a pending settlement whose latest person sender is %q; one at a time the same updates left %q",
					queued.lastPerson, oneByOne.lastPerson)
			}
			if queued.lastPersonID != test.person || oneByOne.lastPersonID != test.person {
				t.Errorf("the latest person sender is %q queued and %q one at a time, want %q", queued.lastPersonID, oneByOne.lastPersonID, test.person)
			}
			if got := storedHead(t, observer, queuedDoc) - queuedBase; got != int64(len(test.steps)) {
				t.Errorf("the queued updates are stored as %d rows, want %d", got, len(test.steps))
			}
		})
	}
}

// failDocumentCommits makes every commit that wrote a row of artifactID's doc_updates fail at
// commit, as a commit the database refuses does: the trigger is deferred to the commit, so every
// statement of the transaction succeeds and the commit is what errors.
func failDocumentCommits(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		create function fail_document_commit() returns trigger language plpgsql as $$
		begin
			raise exception 'the test fails this document''s commit';
		end
		$$
	`); err != nil {
		t.Fatalf("create the commit-failing trigger function: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, fmt.Sprintf(`
		create constraint trigger fail_document_commit after insert on doc_updates
		deferrable initially deferred for each row
		when (new.artifact_id = '%s')
		execute function fail_document_commit()
	`, artifactID)); err != nil {
		t.Fatalf("create the commit-failing trigger: %v", err)
	}
}

// A room whose queued updates the store cannot take - the gate refuses them, the room's stored
// history replaced under it, or their commit fails - stores none of them, and every one of them
// ends exactly once: the first one's call fails the room and returns the error, and each other
// meets the failed room on its own call and is dropped, its credit landed, its pending and
// durable counts ended. That holds for the one ygo hands on late, after the failed room's
// eviction has handed its record over to the one registered in its place: it is still gated on
// the instance it was made in, so it is refused rather than stored with no gate at all. The
// three updates are recorded and handed to the room's persistence here as the room's own
// observer and ygo's worker do, so the test decides when each call is made.
//
// A room merely behind the head is not one of these cases: the gate admits a browser's updates
// from a room whose stored history is intact, and the room's cursor folds them in once catch-up
// fills the gap (gateAppend). What it refuses is a room whose history was replaced under it, a
// rebuild on another process here.
func TestAGateRefusalOrFailedCommitStoresNothingOfTheBatchAndEachUpdateEndsOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// fail makes the store refuse the room's next append.
		fail func(t *testing.T, database *store.Store, artifactID string)
	}{
		{name: "the gate refuses the batch", fail: func(t *testing.T, database *store.Store, artifactID string) {
			replaceStoredHistory(t, database, artifactID, "Rebuilt.\n")
		}},
		{name: "the batch's commit fails", fail: failDocumentCommits},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			service, _ := newTestServiceInstance(t, database)
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			instance := service.instanceOf(live)
			if instance == nil {
				t.Fatal("the resident room lists no instance")
			}
			test.fail(t, database, artifactID)
			before := storedHead(t, database, artifactID)

			// The failed room's eviction waits until the update the failure drops has been handed
			// on, so the last update is handed on after the hand-over, as a late call of ygo's is.
			evicting := make(chan struct{})
			letEviction := make(chan struct{})
			var evictOnce, letOnce sync.Once
			release := func() { letOnce.Do(func() { close(letEviction) }) }
			testcleanup.Add(t, release)
			service.beforeFailedEviction = func(room string) {
				if room != artifactID {
					return
				}
				evictOnce.Do(func() { close(evicting) })
				<-letEviction
			}

			bob := model.Actor{Kind: "user", ID: "bob"}
			service.addConnection(artifactID, 11, bob)
			testcleanup.Add(t, func() { service.removeConnection(artifactID, 11) })
			updates := make([][]byte, 3)
			credits := make([]*UpdateCredit, 3)
			// A browser's update names the peer ygo applied it for; a nil origin is ygo's own
			// cleanup, which credits no one (creditContentChange).
			browser := &browserOrigin{}
			for index := range updates {
				_, updates[index] = peerEdit(t, live, appendBlocks(t, fmt.Sprintf("Queued %d.\n", index)))
				credits[index] = service.creditContentChange(artifactID, browser, &instance.hold, nil)
				service.queueUpdateClass(artifactID, updates[index],
					documentUpdateClass{seq: uint64(index + 1), contentChanged: true, durable: true, credit: credits[index], cursor: &instance.cursor}, false)
			}
			failed := service.room(artifactID)
			adapter := &servicePersistenceAdapter{store: service.persistence, service: service}

			if err := adapter.StoreUpdateContext(ctx, artifactID, updates[0]); err == nil {
				t.Error("the first queued update's call returned no error, want the store's refusal")
			}
			if failed.failure() == nil {
				t.Error("the room did not fail on the refused updates")
			}
			if err := adapter.StoreUpdateContext(ctx, artifactID, updates[1]); err != nil {
				t.Errorf("the second queued update's call on the failed room = %v, want it dropped", err)
			}
			testwait.Receive(t, "the failed room's eviction to start", evicting)
			release()
			if err := service.awaitRoomRecovery(ctx, artifactID); err != nil {
				t.Fatalf("wait for the failed room's eviction: %v", err)
			}
			successor := service.room(artifactID)
			if successor == failed {
				t.Fatal("the failed room's record was kept, so no late call is made after a hand-over")
			}
			// ygo's late call, after the hand-over: refused, its room's failure ending as the first.
			_ = adapter.StoreUpdateContext(ctx, artifactID, updates[2])
			if err := service.awaitRoomRecovery(ctx, artifactID); err != nil {
				t.Fatalf("wait for the record's own eviction: %v", err)
			}

			if head := storedHead(t, database, artifactID); head != before {
				t.Errorf("the store's head is %d after the refused updates, want %d: something of them was stored", head, before)
			}
			for index, credit := range credits {
				credit.state.mu.Lock()
				done := credit.done
				credit.state.mu.Unlock()
				if !done {
					t.Errorf("queued update %d's credit never landed", index)
				}
			}
			for _, record := range []struct {
				name  string
				state *roomState
			}{
				{"the failed room's record", failed},
				{"the record that replaced it", successor},
				{"the document's record now", service.room(artifactID)},
			} {
				record.state.mu.Lock()
				pending, appends, inflight := record.state.pendingUpdates, record.state.durableAppends.Load(), len(record.state.inflight)
				record.state.mu.Unlock()
				if pending != 0 || appends != 0 || inflight != 0 {
					t.Errorf("%s counts %d pending updates, %d durable appends and %d in-flight credits, want none", record.name, pending, appends, inflight)
				}
			}
		})
	}
}

// A room's queue holds more than one room's updates at times: a published live write's update,
// already durable, which the room's persistence must skip by its suppression slot, and an update a
// retired instance of the room made, gated on that instance and not the resident one. Two peers
// type around both, while the first peer's append is held so the rest queue behind it. The live
// write stores the room's unstored updates through the point it read the room before its own
// version (Ledger.flushThrough), the two typed before it among them, so the held append finds them
// stored. Every update is stored once and the live write's never a second time, and the stored
// history decodes with nothing left pending before and after room-close compaction, every time
// over many rounds (run it with -race).
func TestABatchStopsAtASuppressedUpdateAndAtAnotherRoomInstance(t *testing.T) {
	t.Parallel()
	const rounds = 150
	// Build each service after t.Parallel so the package's -parallel limit bounds live services.
	database := storetest.Open(t)
	testcleanup.Add(t, func() { t.Logf("%d rounds", rounds) })
	for round := range rounds {
		t.Run(fmt.Sprintf("round-%03d", round+1), func(t *testing.T) {
			t.Parallel()
			testSuppressedAndRetiredAppendRound(t, database, round)
		})
	}
}

func testSuppressedAndRetiredAppendRound(t *testing.T, database *store.Store, round int) {
	ctx := context.Background()
	artifactID := createIssueDocument(t, database, round+1, "# First")
	appends := &burstStore{VersionedStore: NewPgVersioned(database), room: artifactID}
	appends.armed.Store(true)
	service := newShutdownTestService(t, database, appends)
	// Compaction folds the stored rows this test counts; ygo's count-based one is off here.
	service.srv.CompactEvery = 0
	// The keystrokes go straight into the room's document while the store holds the first one's
	// append (typeInRoom, editAsPeer), so ygo's idle sweep must not retire the room under them
	// (holdRoomsResident).
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, fmt.Sprintf("Alice %d.\n\nBob %d.\n\nCarol %d.\n\nAgent %d.\n\nRetired %d.\n",
		2*round, round, round, round, round))
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	carol := model.Actor{Kind: "user", ID: "carol"}
	agent := model.Actor{Kind: "session", ID: "agent"}
	adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
	step := func(name string, round int) func(*pmdoc.Node) *pmdoc.Node {
		return replaceRun(fmt.Sprintf("%s %d.", name, round), fmt.Sprintf("%s %d.", name, round+1))
	}
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	live := service.srv.GetDoc(artifactID)
	before := storedHead(t, database, artifactID)
	gate := &burstGate{entered: make(chan struct{}), release: make(chan struct{})}
	testcleanup.Add(t, gate.let)
	appends.mu.Lock()
	appends.gates = append(appends.gates, gate)
	appends.mu.Unlock()

	// The gate and the queue set the order. The waiter only skips the batch's linger.
	doneWaiting := sync.OnceFunc(service.askRoomAppends(artifactID))
	defer doneWaiting()

	first := typeInRoom(t, service, artifactID, 1, alice, step("Alice", 2*round))
	testwait.Receive(t, "the first peer's append to reach the store", gate.entered)
	second := typeInRoom(t, service, artifactID, 2, bob, step("Bob", round))
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
		{Op: "replace", Find: fmt.Sprintf("Agent %d.", round), With: fmt.Sprintf("Agent %d.", round+1)},
	}, agent, nil); err != nil {
		t.Fatalf("the live write: %v", err)
	}
	liveRows := storedHead(t, database, artifactID) - before
	loadStored := func() *crdt.Doc {
		t.Helper()
		loaded, err := NewPgVersioned(database).Load(ctx, artifactID)
		if err != nil {
			t.Fatalf("load the stored document: %v", err)
		}
		stored := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(stored, loaded.Update, nil); err != nil {
			t.Fatalf("decode the stored document: %v", err)
		}
		return stored
	}
	afterLive := loadStored().StateVector()
	for index, peer := range []*crdt.Doc{first, second} {
		for client, clock := range peer.StateVector() {
			if afterLive[client] < clock {
				t.Fatalf("the live write did not store update %d, typed before it, ahead of its own version", index)
			}
		}
	}
	third := typeInRoom(t, service, artifactID, 3, carol, step("Carol", round))
	// A retired instance's update: made on the room's document, recorded for an instance
	// that is not the resident one, as one ygo's stranded persistence hands on.
	retiredPeer, retiredUpdate := peerEdit(t, live, step("Retired", round))
	retired := &roomCursor{}
	service.queueUpdateClass(artifactID, retiredUpdate, documentUpdateClass{seq: 1, contentChanged: true, durable: true, cursor: retired}, false)
	// Shutdown waits for this counted append even if the test fails before storing it.
	storeRetired := sync.OnceValue(func() error {
		return adapter.StoreUpdateContext(ctx, artifactID, retiredUpdate)
	})
	testcleanup.Add(t, func() {
		gate.let()
		testwait.Returns(t, "the store of the retired instance's update", func() { _ = storeRetired() })
	})
	fourth := typeInRoom(t, service, artifactID, 1, alice, step("Alice", 2*round+1))
	gate.let()

	state := service.room(artifactID)
	testwait.Until(t, "every update but the retired instance's to be stored (classes, durable appends)", func() ([2]int64, bool) {
		state.mu.Lock()
		defer state.mu.Unlock()
		counts := [2]int64{int64(len(state.updateClasses)), state.durableAppends.Load()}
		return counts, counts == [2]int64{1, 1}
	})
	head := storedHead(t, database, artifactID)
	retired.mu.Lock()
	retired.through = head
	retired.mu.Unlock()
	if err := storeRetired(); err != nil {
		t.Fatalf("store the retired instance's update: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)

	if failure := service.roomFailure(artifactID); failure != nil {
		t.Fatalf("the room failed: %v", failure)
	}
	// The live write's rows hold the first two updates; one row each follows for the other three.
	if got, want := storedHead(t, database, artifactID)-before, liveRows+3; got != want {
		t.Fatalf("%d rows were stored, want %d: the live write's %d, which hold the two updates typed before it, and one for each of the three other updates", got, want, liveRows)
	}
	var duplicated int
	if err := database.Pool.QueryRow(ctx, `
			select count(*) from (
				select 1 from doc_updates where artifact_id = $1 and version > $2 group by update having count(*) > 1
			) repeated
		`, artifactID, before).Scan(&duplicated); err != nil {
		t.Fatalf("read the stored updates: %v", err)
	}
	if duplicated != 0 {
		t.Fatalf("%d updates are stored more than once", duplicated)
	}
	assertStoredPeers := func(stage string) {
		t.Helper()
		stored := loadStored()
		if pending := stored.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
			t.Fatalf("%s: the stored history leaves %d items and %d delete ranges pending", stage, pending.Items, pending.DeleteRanges)
		}
		held := stored.StateVector()
		for index, peer := range []*crdt.Doc{first, second, third, retiredPeer, fourth} {
			for client, clock := range peer.StateVector() {
				if held[client] < clock {
					t.Fatalf("%s: the store does not hold update %d", stage, index)
				}
			}
		}
	}
	assertStoredPeers("before eviction")
	// Make every row eligible for the close's tail compaction without waiting for it to age.
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	doneWaiting()
	// The resident room never took the retired instance's update, so it stands behind the head.
	// Evict it before the service's cleanup can settle it.
	if err := service.Evict(ctx, artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	waitForNoLiveDocument(t, service, artifactID)
	if rows := storedUpdateCount(t, database, artifactID); rows != 1 {
		t.Fatalf("round-%03d: room-close compaction left %d stored updates, want 1", round+1, rows)
	}
	assertStoredPeers("after eviction")
}

// countingBurstStore holds the room's appends against gates as burstStore does, and keeps how many
// updates each append of the room stored, in the order the appends reached it.
type countingBurstStore struct {
	burstStore
	counted sync.Mutex
	order   []*int
}

// arrive records an append of the room reaching the store, before it is held, and returns where
// its count of stored updates goes.
func (s *countingBurstStore) arrive(room string) *int {
	if room != s.room {
		return new(int)
	}
	stored := new(int)
	s.counted.Lock()
	s.order = append(s.order, stored)
	s.counted.Unlock()
	return stored
}

func (s *countingBurstStore) stored() []int {
	s.counted.Lock()
	defer s.counted.Unlock()
	counts := make([]int, len(s.order))
	for index, stored := range s.order {
		counts[index] = *stored
	}
	return counts
}

func (s *countingBurstStore) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	stored := s.arrive(room)
	before := len(flush.versions)
	version, err := s.burstStore.AppendRoomFlush(ctx, room, flush, through, credit)
	s.counted.Lock()
	*stored = len(flush.versions) - before
	s.counted.Unlock()
	return version, err
}

func (s *countingBurstStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []BrowserUpdate) (persistence.Version, error) {
	stored := s.arrive(room)
	version, err := s.burstStore.AppendUpdatesWithCredit(ctx, room, updates)
	if err == nil {
		s.counted.Lock()
		*stored = len(updates)
		s.counted.Unlock()
	}
	return version, err
}

// Two calls of one room instance can run at the same time, one storing its update with the update
// recorded after it as a batch, the other storing that later update alone, as a call that finds a
// suppression slot of the room queued does. ygo serialises its calls for one room instance, but
// what the store holds must not rest on that: each update is stored once, and in the order the
// room committed them, whichever append takes the document's lock first. The two updates are
// recorded and handed to the room's persistence here as the room's own observer and ygo's worker
// do, and the store holds each append as it arrives, so the test decides the order. An append
// stores the room's unstored updates through its position in commit order (Service.flushRun):
// the batch's append, taken first, stores both when it commits first, and the lone update's append
// committing first stores both too, the batch's update ahead of its own, so the other append then
// finds nothing left to store. The lone update's call taken first, the batch's position stops
// before the update that call has taken, and each append stores one. Each way every update is
// stored once, in commit order, and the room's record ends every count it held.
func TestALoneUpdateAndABatchHoldingItStoreItOnce(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// loneFirst makes the lone update's call before the batch's, which is otherwise first.
		loneFirst bool
		// let is the order the held appends are let go in, each an index of the order the appends
		// reached the store; stores is how many updates each append stored, in that order of
		// arrival; stored is which update, as an index of updates, is at each version after the
		// head.
		let    []int
		stores []int
		stored []int
	}{
		{name: "the batch commits first while the lone update waits", let: []int{0, 1}, stores: []int{2, 0}, stored: []int{0, 1}},
		{name: "the lone update commits first while the batch waits", let: []int{1, 0}, stores: []int{0, 2}, stored: []int{0, 1}},
		{name: "the lone update's call is taken before the batch", loneFirst: true, let: []int{1, 0}, stores: []int{1, 1}, stored: []int{0, 1}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			gates := []*burstGate{
				{entered: make(chan struct{}), release: make(chan struct{})},
				{entered: make(chan struct{}), release: make(chan struct{})},
			}
			appends := &countingBurstStore{burstStore: burstStore{VersionedStore: NewPgVersioned(database), room: artifactID, gates: gates}}
			service := newShutdownTestService(t, database, appends)
			// Release both gates before the service's Shutdown waits for the appends.
			testcleanup.Add(t, func() {
				for _, gate := range gates {
					gate.let()
				}
			})
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			before := storedHead(t, database, artifactID)

			// Both updates are a retired instance's, standing at the head, as ygo's stranded
			// persistence hands them on; the resident room takes neither.
			retired := &roomCursor{through: before}
			updates := make([][]byte, 2)
			for index := range updates {
				_, updates[index] = peerEdit(t, live, appendBlocks(t, fmt.Sprintf("Concurrent %d.\n", index)))
				service.queueUpdateClass(artifactID, updates[index], documentUpdateClass{seq: uint64(index + 1), contentChanged: true, durable: true, cursor: retired}, false)
			}
			record := service.room(artifactID)
			adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
			appends.armed.Store(true)

			// A slot finished with an update that is neither of the two: a call that finds it
			// queued goes alone, and the slot check lets its update through to the store.
			queueSlot := func() *suppressSlot {
				slot := service.prepareSuppressedPersistence(artifactID)
				service.finishSuppressedPersistence(slot, paragraphUpdate())
				return slot
			}
			// arrived is the index of the update each held append was made for, in the order the
			// appends reached the store, and returned each call's answer by update.
			var arrived []int
			returned := []chan error{make(chan error, 1), make(chan error, 1)}
			call := func(index int, what string) {
				gate := gates[len(arrived)]
				arrived = append(arrived, index)
				go func() { returned[index] <- adapter.StoreUpdateContext(ctx, artifactID, updates[index]) }()
				testwait.Until(t, what+" to reach the store", func() (string, bool) {
					select {
					case <-gate.entered:
						return "entered", true
					case err := <-returned[index]:
						t.Fatalf("%s returned (%v) before it reached the store", what, err)
					default:
					}
					return "not entered", false
				})
			}
			if test.loneFirst {
				slot := queueSlot()
				call(1, "the lone update's call")
				service.cancelSuppressedPersistence(artifactID, slot)
				call(0, "the batch's call")
			} else {
				call(0, "the batch's call")
				slot := queueSlot()
				call(1, "the lone update's call")
				service.cancelSuppressedPersistence(artifactID, slot)
			}
			for _, held := range test.let {
				gates[held].let()
				if err := testwait.Receive(t, fmt.Sprintf("the call for update %d to return once its append was let go", arrived[held]), returned[arrived[held]]); err != nil {
					t.Fatalf("the call for update %d: %v", arrived[held], err)
				}
			}

			if stores := appends.stored(); !slices.Equal(stores, test.stores) {
				t.Errorf("the appends stored %v updates, want %v", stores, test.stores)
			}
			if failure := service.roomFailure(artifactID); failure != nil {
				t.Fatalf("the room failed: %v", failure)
			}
			for index, update := range updates {
				rows, err := database.Pool.Query(ctx, `
					select version from doc_updates where artifact_id = $1 and version > $2 and update = $3 order by version
				`, artifactID, before, update)
				if err != nil {
					t.Fatalf("read update %d's rows: %v", index, err)
				}
				versions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
				if err != nil {
					t.Fatalf("read update %d's rows: %v", index, err)
				}
				want := []int64{before + 1 + int64(slices.Index(test.stored, index))}
				if !slices.Equal(versions, want) {
					t.Errorf("update %d is stored at versions %v, want %v", index, versions, want)
				}
			}
			if head := storedHead(t, database, artifactID); head != before+2 {
				t.Errorf("the store's head is %d, want %d: one row for each update", head, before+2)
			}
			record.mu.Lock()
			queued, pending, durable := len(record.updateClasses), record.pendingUpdates, record.durableAppends.Load()
			record.mu.Unlock()
			if queued != 0 || pending != 0 || durable != 0 {
				t.Errorf("the room's record holds %d queued classes, %d pending updates and %d durable appends, want none", queued, pending, durable)
			}

			// The resident room never took the retired instance's updates, so it stands behind the
			// head; it goes before the service's cleanup settles it.
			if err := service.Evict(ctx, artifactID); err != nil {
				t.Fatalf("evict the room: %v", err)
			}
			waitForNoLiveDocument(t, service, artifactID)
		})
	}
}

// strandPruneCheckpoint leaves the document the checkpoint row a prune whose process died between
// its two transactions leaves behind (PruneAfter): the rows above ceiling are still stored, and
// every reader counts ceiling as the head (headVersion) until an append finishes the prune.
func strandPruneCheckpoint(t *testing.T, database *store.Store, artifactID string, ceiling int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, null)
	`, artifactID, ceiling); err != nil {
		t.Fatalf("strand a prune checkpoint at %d: %v", ceiling, err)
	}
}

// standingCheckpoints is how many prune checkpoints the document holds, none once an append has
// finished the prune one of them began.
func standingCheckpoints(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var standing int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from doc_checkpoints where artifact_id = $1
	`, artifactID).Scan(&standing); err != nil {
		t.Fatalf("count the document's prune checkpoints: %v", err)
	}
	return standing
}

// A standing prune checkpoint is the head every reader counts (headVersion), so a room that loads
// while one stands loads at its ceiling, with the rows above that ceiling still stored. The first
// keystroke typed into that room is the append that finishes the prune: its opening pipeline takes
// the checkpoint and reads the head with those rows still there, and the pipeline that deletes them
// reads the head again (appendRoomTx), so the gate decides on the head the prune leaves. Without
// that second read the keystroke is refused as behind the head and the room fails, with nothing
// wrong with the room or with what the browser typed.
func TestTheFirstKeystrokeOfARoomLoadedOnAStrandedPruneFinishesIt(t *testing.T) {
	t.Parallel()
	const ceiling = 3
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	// The rows are stored before any room of this process holds the document, as the rows a prune
	// crashed on were: they come from a store of its own, which no room here shares.
	writer := newProofHistory(t, 606)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, database)), artifactID,
		writer.write("one\n"), writer.write("one\n\ntwo\n"), writer.write("one\n\ntwo\n\nthree\n"),
		writer.write("one\n\ntwo\n\nthree\n\nfour\n"), writer.write("one\n\ntwo\n\nthree\n\nfour\n\nfive\n"))
	if head := storedHead(t, database, artifactID); head <= ceiling {
		t.Fatalf("the document stands at %d, want rows stored above the ceiling %d the prune stopped at", head, ceiling)
	}
	strandPruneCheckpoint(t, database, artifactID, ceiling)

	service, _ := newTestServiceInstance(t, database)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	cursor := service.cursorOf(service.srv.GetDoc(artifactID))
	if cursor == nil {
		t.Fatal("the resident room lists no cursor")
	}
	if through := cursor.heldThrough(); through != ceiling {
		t.Fatalf("the room loaded at %d, want the standing checkpoint's ceiling %d", through, ceiling)
	}
	typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "alice"}, appendBlocks(t, "Typed.\n"))
	waitForLandedAppends(t, service, artifactID)

	if failure := service.roomFailure(artifactID); failure != nil {
		t.Fatalf("the room failed on the keystroke that found the prune: %v", failure)
	}
	versions := storedVersionsAfter(t, database, artifactID, 0)
	want := []int64{1, 2, 3, ceiling + 1}
	if !slices.Equal(versions, want) {
		t.Errorf("the document holds versions %v, want %v: the prune's rows gone and the keystroke on the head it left", versions, want)
	}
	if markdown := storedMarkdown(t, database, artifactID); markdown != "one\n\ntwo\n\nthree\n\nTyped.\n" {
		t.Errorf("the stored document reads %q, want the keystroke typed onto the prune's head", markdown)
	}
	if standing := standingCheckpoints(t, database, artifactID); standing != 0 {
		t.Errorf("%d prune checkpoints stand after the keystroke, want the append to have taken the one it found", standing)
	}
}

// An append that finds a prune its crash left half done - a checkpoint at ceiling 3 over five
// stored rows - finishes that prune before it stores: rows 4 and 5 go, the checkpoint goes, and
// the append's own update is stored at version 4, on the head the prune leaves, with the rows
// under the ceiling exactly as they were stored. Both ways an update reaches the store do it: a
// room's batch, whose pipelines carry the recovery (appendRoomTx), and a caller's transaction,
// which runs it statement by statement (recoverPruneTx, appendUpdatesTx).
func TestAnAppendFinishesAStrandedPruneAndStoresOnTheHeadItLeaves(t *testing.T) {
	t.Parallel()
	const ceiling = 3
	for _, path := range []string{"batch", "transaction"} {
		t.Run(path, func(t *testing.T) {
			ctx := context.Background()
			database, versioned, artifactID := newHeldCompactionDocument(t)
			before := storedRows(t, database, artifactID)
			if len(before) != 5 {
				t.Fatalf("the document holds %d rows, want 5", len(before))
			}
			strandPruneCheckpoint(t, database, artifactID, ceiling)
			writer := newProofHistory(t, 202)
			update := writer.write("six\n")

			var version persistence.Version
			switch path {
			case "batch":
				stored, err := versioned.AppendUpdatesWithCredit(ctx, artifactID, []BrowserUpdate{{Update: update, ContentChanged: true}})
				if err != nil {
					t.Fatalf("append on a stranded prune: %v", err)
				}
				version = stored
			case "transaction":
				tx, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the appending transaction: %v", err)
				}
				defer tx.Rollback(ctx)
				stored, err := versioned.AppendUpdateTx(ctx, tx, artifactID, update, true)
				if err != nil {
					t.Fatalf("append on a stranded prune: %v", err)
				}
				if err := tx.Commit(ctx); err != nil {
					t.Fatalf("commit the append: %v", err)
				}
				version = stored
			}

			after := storedRows(t, database, artifactID)
			versions := make([]int64, len(after))
			for index, row := range after {
				versions[index] = row.version
			}
			standing := standingCheckpoints(t, database, artifactID)
			if version != ceiling+1 || !slices.Equal(versions, []int64{1, 2, 3, ceiling + 1}) || standing != 0 {
				t.Fatalf("the append stored version %d, leaving versions %v and %d checkpoints; want the prune finished (versions 1 to %d, no checkpoint) and the append at %d",
					version, versions, standing, ceiling, ceiling+1)
			}
			for index := range ceiling {
				if after[index].version != before[index].version || after[index].xmin != before[index].xmin ||
					!bytes.Equal(after[index].update, before[index].update) {
					t.Fatalf("row %d is %+v, want %+v as the prune left it stored", index+1, after[index], before[index])
				}
			}
			if !bytes.Equal(after[ceiling].update, update) {
				t.Fatalf("version %d holds another update than the append's", ceiling+1)
			}
		})
	}
}

// Every holder of a document's session-level advisory lock gives it back through
// duty.FreeSessionLock - the writers that take it on a connection of a shared pool (lockRoom)
// and a room's batch on one of the room-appends pool (appendRoomTx's finish): the unlock is
// bounded, its answer is read, and a connection whose lock did not free is closed rather than
// returned to its pool, where the next batch could take a lock the session already holds and
// unlock it twice over.
//
// Here the room's lock is given back on the append's own connection just before the append's own
// unlock (beforeAppendUnlock), so that unlock answers false on a connection that is otherwise
// healthy: nothing failed, nothing is closed, and the only sign that what the session holds is
// unknown is the answer the append used to throw away. The append still returns, and its
// connection must leave the room-appends pool destroyed, its backend ending with it.
func TestARoomAppendWhoseUnlockDoesNotFreeTheLockClosesItsConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	artifactID := createDocument(t, database, "one")
	appends, err := database.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("open the room-appends pool: %v", err)
	}
	var backend atomic.Int32
	var took atomic.Bool
	versioned.beforeAppendUnlock = func(room string, conn *pgxpool.Conn) {
		if room != artifactID || !took.CompareAndSwap(false, true) {
			return
		}
		var pid int32
		if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
			t.Errorf("read the backend of the append's connection: %v", err)
			return
		}
		backend.Store(pid)
		var freed bool
		if err := conn.QueryRow(ctx, `select pg_advisory_unlock(hashtext($1))`, room).Scan(&freed); err != nil || !freed {
			t.Errorf("take the room's lock off the append's connection: freed %v, %v", freed, err)
		}
	}
	appendUpdates(t, versioned, artifactID, newProofHistory(t, 404).write("one\n"))

	if !took.Load() {
		t.Fatal("the append never reached the unlock of the room's lock")
	}
	if held := appends.Stat().TotalConns(); held != 0 {
		t.Fatalf("the room-appends pool holds %d connections after an unlock that answered false, want none: a connection whose locks are unknown went back to the pool", held)
	}
	testwait.Until(t, "the backend of the append's connection to end with it", func() (bool, bool) {
		var running bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1)`, backend.Load()).Scan(&running); err != nil {
			t.Fatalf("read the state of the append backend: %v", err)
		}
		return running, !running
	})
}

// blockingProxy forwards one Postgres connection's bytes between the client and the server, and
// from the moment block is called it forwards nothing more on the connections it has already
// accepted: neither side's bytes reach the other and neither socket is closed, which is what a
// half-open link looks like to the client - a send draws no answer and no error. Connections
// accepted after that are forwarded as before, so the room's next writer still reaches the
// database. It is embedqueue's startPausingProxy (coverage_test.go) with the pause under the
// test's own control rather than on the size of a row the server sends, copied because that one
// lives in another package's test binary, which this one cannot import.
type blockingProxy struct {
	listener net.Listener
	server   string
	blocked  chan struct{}
	released chan struct{}
	blockOne sync.Once
	freeOne  sync.Once
}

// startBlockingProxy listens on 127.0.0.1 and forwards what it accepts to server, the address of
// the test database. Its cleanup lets the blocked connections go, so nothing is left parked on
// the proxy and the backends behind them end.
func startBlockingProxy(t *testing.T, server string) *blockingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the proxy: %v", err)
	}
	proxy := &blockingProxy{listener: listener, server: server, blocked: make(chan struct{}), released: make(chan struct{})}
	testcleanup.Add(t, func() {
		proxy.release()
		_ = listener.Close()
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			// A connection accepted once the proxy is blocked is forwarded all the same: a nil
			// channel is never ready, so its copies never park.
			blocked := proxy.blocked
			select {
			case <-proxy.blocked:
				blocked = nil
			default:
			}
			go proxy.serve(client, blocked)
		}
	}()
	return proxy
}

// block stops the forwarding of every connection the proxy has accepted so far.
func (p *blockingProxy) block() { p.blockOne.Do(func() { close(p.blocked) }) }

// release lets those connections go again, blocked or not. It is safe to call again in cleanup.
func (p *blockingProxy) release() { p.freeOne.Do(func() { close(p.released) }) }

func (p *blockingProxy) serve(client net.Conn, blocked <-chan struct{}) {
	defer client.Close()
	server, err := net.Dial("tcp", p.server)
	if err != nil {
		return
	}
	defer server.Close()
	go p.forward(server, client, blocked)
	p.forward(client, server, blocked)
}

// forward copies src to dst until either side ends, and parks on the first read it makes once the
// proxy is blocked: neither those bytes nor the end of src's side reach dst until the release.
func (p *blockingProxy) forward(dst, src net.Conn, blocked <-chan struct{}) {
	buffer := make([]byte, 32*1024)
	for {
		read, err := src.Read(buffer)
		select {
		case <-blocked:
			<-p.released
		default:
		}
		if read > 0 {
			if _, writeErr := dst.Write(buffer[:read]); writeErr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

// leaseCallSpan is how long duty.LeaseCallOn gives one statement: the deadline it arms on a fake of
// its own, less that fake's moment. It is read from a call of its own rather than written down
// twice, so a test that expects that span follows a change of it in duty.
func leaseCallSpan(t *testing.T) time.Duration {
	t.Helper()
	start := time.Unix(0, 0)
	probe := clocktest.New(start)
	_, cancel := duty.LeaseCallOn(probe)
	defer cancel()
	armed := probe.Armed()
	if len(armed) != 1 {
		t.Fatalf("duty.LeaseCallOn armed %d timers on its clock (%v), want its one deadline", len(armed), armed)
	}
	return armed[0].Sub(start)
}

// A room's append that returns before its commit rolls its transaction back on its own connection
// before it gives the document's session lock back, and that rollback runs under duty.LeaseCallOn
// with the store's clock. Unbounded, on a half-open connection it waits for the kernel's
// retransmission limit - about fifteen minutes - and it waits holding the room's in-process lock,
// a connection of the room-appends pool and the document's session lock, so the room's next writer
// waits all of that out at holdRoom. Every path that returns before its commit sends it: an empty
// run, a gate refusal, a gate read error, a failed writes batch.
//
// Here the gate refuses a browser's update on an issue closed longer ago than closeMargin
// (ErrIssueClosed), and the link under the append's connection stops forwarding just before the
// rollback (beforeAppendRollback), so the rollback meets a connection whose sends draw neither an
// answer nor an error. The test waits for the rollback's bound on the store's clock, a fake that
// nothing moves until the test does, and requires it due duty.LeaseCallOn's span (leaseCallSpan)
// after the fake's moment, so a rollback under a bound of another span fails here. It reads the
// held room lock, then moves the fake to that deadline. The append must return, its connection
// must leave the room-appends pool rather than go back into it, and the room's next writer must
// get past holdRoom - the room's in-process lock, then a connection of that pool.
func TestARefusedRoomAppendsRollbackIsBoundedOnAHalfOpenLink(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "one")
	closedAgo := closeMargin + 30*time.Second
	if _, err := database.Pool.Exec(ctx,
		`update issues set closed_at = now() - make_interval(secs => $2) where key = $1`, "DOC-1", closedAgo.Seconds()); err != nil {
		t.Fatalf("close issue DOC-1 %v ago: %v", closedAgo, err)
	}

	// The appends reach Postgres through the proxy; everything the test reads for itself goes
	// straight to the database, so the block below holds the append's connection alone.
	config := database.Pool.Config().Copy()
	proxy := startBlockingProxy(t, net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port))))
	host, port, _ := net.SplitHostPort(proxy.listener.Addr().String())
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("read the proxy's port: %v", err)
	}
	config.ConnConfig.Host, config.ConnConfig.Port = host, uint16(number)
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool through the proxy: %v", err)
	}
	proxied := &store.Store{Pool: store.NewPool(opened)}
	defer func() {
		// The link goes first: a pool whose connection is parked on the proxy cannot close.
		proxy.release()
		proxied.Pool.Close()
	}()
	appends, err := proxied.Pool.RoomAppends()
	if err != nil {
		t.Fatalf("open the room-appends pool: %v", err)
	}
	versioned := NewPgVersioned(proxied)
	fake := clocktest.New(databaseClock(t, database))
	versioned.clock = fake
	var stopped atomic.Bool
	rollingBack := make(chan struct{})
	versioned.beforeAppendRollback = func(room string, _ *pgxpool.Conn) {
		if room != artifactID || !stopped.CompareAndSwap(false, true) {
			return
		}
		proxy.block()
		close(rollingBack)
	}

	// The room observed this update now, and its document's issue closed longer ago than the
	// margin, so the gate admits none of the run and refuses it whole.
	update := newProofHistory(t, 405).write("one\n")
	gated := withRoomCursor(ctx, &roomCursor{through: storedHead(t, database, artifactID)})
	refused := make(chan error, 1)
	go func() {
		_, err := versioned.AppendUpdatesWithCredit(gated, artifactID,
			[]BrowserUpdate{{Update: update, ContentChanged: true, Observed: fake.Now()}})
		refused <- err
	}()
	testwait.Receive(t, "the refused append to start rolling back on the half-open link", rollingBack)
	// The room's next writer waits on the room's in-process lock the stuck call holds, and takes
	// its connection of the room-appends pool only once the test has read that pool. It starts
	// once that call is rolling back, so the lock it waits on is that call's.
	lockTaken, reading, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, _, release, err := versioned.holdRoom(context.Background(), artifactID, true, func(ctx context.Context) (*pgxpool.Conn, error) {
			close(lockTaken)
			<-reading
			return appends.Acquire(ctx)
		})
		if err != nil {
			held <- err
			return
		}
		release()
		held <- nil
	}()

	due := fake.AwaitArmed(t, "the refused append's rollback bound", 1)[0]
	// The fake has not moved since it was made, so its moment is the one the bound was armed at.
	if armedAt, span := fake.Now(), leaseCallSpan(t); !due.Equal(armedAt.Add(span)) {
		t.Fatalf("the refused append's rollback bound is due at %v, %v after the store's clock armed it, want duty.LeaseCallOn's %v",
			due, due.Sub(armedAt), span)
	}
	// The pending bound cannot fire until the fake moves, and the blocked proxy cannot answer
	// the rollback. Count both lock users before reading either absence, so the next writer has
	// reached holdRoom rather than merely waiting to be scheduled.
	testwait.Until(t, "the next writer to wait on the room's in-process lock", func() (int, bool) {
		versioned.locksMu.Lock()
		users := 0
		if lock := versioned.locks[artifactID]; lock != nil {
			users = lock.users
		}
		versioned.locksMu.Unlock()
		select {
		case err := <-refused:
			t.Fatalf("the append returned (%v) while its rollback was blocked before its bound", err)
		case <-lockTaken:
			t.Fatal("the next writer passed holdRoom while the rollback was blocked before its bound")
		default:
		}
		return users, users == 2
	})
	fake.Set(due)
	if err := testwait.Receive(t, "the refused append to return at its rollback bound", refused); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the append of an update the gate refuses = %v, want ErrIssueClosed", err)
	}
	if !stopped.Load() {
		t.Fatal("the append returned without rolling a transaction back, so nothing here met the half-open connection")
	}
	testwait.Receive(t, "the room's next writer to take its in-process lock after the rollback bound", lockTaken)
	// Only now let the proxy forward again. The timed-out connection's drain can then finish,
	// letting the pool destroy the connection. No new writer has acquired a connection yet.
	proxy.release()
	testwait.Until(t, "the stuck connection to leave the room-appends pool (total connections)", func() (int32, bool) {
		stat := appends.Stat()
		if idle := stat.IdleConns(); idle != 0 {
			t.Fatalf("the room-appends pool holds %d idle connections, want none: the timed-out connection went back to the pool", idle)
		}
		total := stat.TotalConns()
		return total, total == 0
	})
	close(reading)
	if err := testwait.Receive(t, "the room's next writer to take a connection of the room-appends pool", held); err != nil {
		t.Fatalf("the room's next writer takes a connection of the room-appends pool: %v", err)
	}
}
