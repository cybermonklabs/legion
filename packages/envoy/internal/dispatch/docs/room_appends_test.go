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

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type statementTracer struct {
	mu    sync.Mutex
	trips []tracedTrip
}

type tracedTrip struct {
	conn       *pgx.Conn
	statements []tracedStatement
}

type tracedStatement struct {
	sql  string
	args []any
}

func (statement tracedStatement) names(room string) bool {
	return len(statement.args) > 0 && fmt.Sprint(statement.args[0]) == room
}

func (t *statementTracer) record(conn *pgx.Conn, statements []tracedStatement) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.trips = append(t.trips, tracedTrip{conn: conn, statements: statements})
}

func (t *statementTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	t.record(conn, []tracedStatement{{sql: data.SQL, args: data.Args}})
	return ctx
}

func (t *statementTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (t *statementTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]tracedStatement, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, tracedStatement{sql: queued.SQL, args: queued.Arguments})
	}
	t.record(conn, statements)
	return ctx
}

func (t *statementTracer) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (t *statementTracer) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (t *statementTracer) mark() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.trips)
}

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
	observer := storetest.SecondProcess(t, database)
	artifactID := createDocument(t, database, "# First")
	service, _ := newTestServiceInstance(t, traced)
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	before := storedHead(t, observer, artifactID)

	unlock := holdDocumentLock(t, observer, artifactID)
	since := tracer.mark()
	sharedBefore := traced.Pool.Stat().AcquireCount()
	for keystroke := range queued {
		typeInRoom(t, service, artifactID, 1, alice, appendBlocks(t, fmt.Sprintf("Keystroke %d.\n", keystroke)))
	}
	waitFor(t, roomWait(t), "the room's first append to wait for the document's lock", func() bool {
		return waitingAdvisoryLocks(t, observer) > 0
	})
	unlock()
	waitFor(t, roomWait(t), "every queued update to be stored", func() bool {
		return storedHead(t, observer, artifactID) >= before+queued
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

type creditedStep struct {
	author   *model.Actor
	beside   *model.Actor
	consumed bool
}

func storeCreditedUpdates(t *testing.T, service *Service, observer *store.Store, artifactID string, steps []creditedStep, together bool) int64 {
	t.Helper()
	if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
		t.Fatalf("load the document's room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	base := storedHead(t, observer, artifactID)
	var unlock func()
	if together {
		unlock = holdDocumentLock(t, observer, artifactID)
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
		waitFor(t, roomWait(t), "the room's first append to wait for the document's lock", func() bool {
			return waitingAdvisoryLocks(t, observer) > 0
		})
		unlock()
		waitForLandedAppends(t, service, artifactID)
	}
	return base
}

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
	service, _ := newTestServiceInstance(t, database)
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			queuedDoc := createDocument(t, database, "# First")
			oneByOneDoc := createDocument(t, database, "# First")
			for _, artifactID := range []string{queuedDoc, oneByOneDoc} {
				seedServiceText(t, service, artifactID, "First.\n")
				settleCurrentGeneration(t, service, artifactID)
			}
			queuedBase := storeCreditedUpdates(t, service, observer, queuedDoc, test.steps, true)
			oneByOneBase := storeCreditedUpdates(t, service, observer, oneByOneDoc, test.steps, false)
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
		fail func(t *testing.T, database *store.Store, artifactID string)
	}{
		{name: "the gate refuses the batch", fail: func(t *testing.T, database *store.Store, artifactID string) {
			replaceStoredHistory(t, database, artifactID, "Rebuilt.\n")
		}},
		{name: "the batch's commit fails", fail: failDocumentCommits},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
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
// history decodes with nothing left pending, on the room's first load and on the reload after it
// is evicted. The history starts past 2^32 (startHistoryPastInt32), so a version these paths hold
// in a narrower integer fails in round 0. Where a batch's run stops - at a stored, handed or
// retired instance's update, or at none while a suppression slot is queued - does not change what
// this scenario stores, so TestABatchRunStopsWhereItsRulesSay holds those stops.
func TestABatchStopsAtASuppressedUpdateAndAtAnotherRoomInstance(t *testing.T) {
	t.Parallel()
	const rounds = 2
	ctx := context.Background()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "# First")
	startHistoryPastInt32(t, database, artifactID)
	appends := &burstStore{VersionedStore: testVersioned(t, database), room: artifactID}
	appends.armed.Store(true)
	service := newShutdownTestService(t, database, appends)
	service.srv.CompactEvery = 0
	seedServiceText(t, service, artifactID, "Alice 0.\n\nBob 0.\n\nCarol 0.\n\nAgent 0.\n\nRetired 0.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	carol := model.Actor{Kind: "user", ID: "carol"}
	agent := model.Actor{Kind: "session", ID: "agent"}
	adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
	step := func(name string, round int) func(*pmdoc.Node) *pmdoc.Node {
		return replaceRun(fmt.Sprintf("%s %d.", name, round), fmt.Sprintf("%s %d.", name, round+1))
	}
	started := time.Now()
	for round := range rounds {
		if err := service.warmLiveDocument(ctx, artifactID); err != nil {
			t.Fatalf("round %d: load the document's room: %v", round, err)
		}
		waitForLandedAppends(t, service, artifactID)
		live := service.srv.GetDoc(artifactID)
		before := storedHead(t, database, artifactID)
		gate := &burstGate{entered: make(chan struct{}), release: make(chan struct{})}
		testcleanup.Add(t, gate.let)
		appends.mu.Lock()
		appends.gates = append(appends.gates, gate)
		appends.mu.Unlock()

		first := typeInRoom(t, service, artifactID, 1, alice, step("Alice", 2*round))
		testwait.Receive(t, fmt.Sprintf("round %d: the first peer's append to reach the store", round), gate.entered)
		second := typeInRoom(t, service, artifactID, 2, bob, step("Bob", round))
		if _, err := joinedApplyOps(service, artifactID, []model.EditOp{
			{Op: "replace", Find: fmt.Sprintf("Agent %d.", round), With: fmt.Sprintf("Agent %d.", round+1)},
		}, agent, nil); err != nil {
			t.Fatalf("round %d: the live write: %v", round, err)
		}
		liveRows := storedHead(t, database, artifactID) - before
		storedNow := func() crdt.StateVector {
			t.Helper()
			reader := NewPgVersioned(database)
			defer reader.Close()
			loaded, err := reader.Load(ctx, artifactID)
			if err != nil {
				t.Fatalf("round %d: load the stored document: %v", round, err)
			}
			stored := newDocumentCopy()
			if err := crdt.ApplyUpdateV1(stored, loaded.Update, nil); err != nil {
				t.Fatalf("round %d: decode the stored document: %v", round, err)
			}
			return stored.StateVector()
		}
		afterLive := storedNow()
		for index, peer := range []*crdt.Doc{first, second} {
			for client, clock := range peer.StateVector() {
				if afterLive[client] < clock {
					t.Fatalf("round %d: the live write did not store update %d, typed before it, ahead of its own version", round, index)
				}
			}
		}
		third := typeInRoom(t, service, artifactID, 3, carol, step("Carol", round))
		retiredPeer, retiredUpdate := peerEdit(t, live, step("Retired", round))
		retired := &roomCursor{}
		service.queueUpdateClass(artifactID, retiredUpdate, documentUpdateClass{seq: 1, contentChanged: true, durable: true, cursor: retired}, false)
		fourth := typeInRoom(t, service, artifactID, 1, alice, step("Alice", 2*round+1))
		gate.let()

		state := service.room(artifactID)
		waitFor(t, roomWait(t), "every update but the retired instance's to be stored", func() bool {
			state.mu.Lock()
			defer state.mu.Unlock()
			return len(state.updateClasses) == 1 && state.durableAppends.Load() == 1
		})
		retired.mu.Lock()
		retired.through = storedHead(t, database, artifactID)
		retired.mu.Unlock()
		if err := adapter.StoreUpdateContext(ctx, artifactID, retiredUpdate); err != nil {
			t.Fatalf("round %d: store the retired instance's update: %v", round, err)
		}
		waitForLandedAppends(t, service, artifactID)

		if failure := service.roomFailure(artifactID); failure != nil {
			t.Fatalf("round %d: the room failed: %v", round, failure)
		}
		if got, want := storedHead(t, database, artifactID)-before, liveRows+3; got != want {
			t.Fatalf("round %d: %d rows were stored, want %d: the live write's %d, which hold the two updates typed before it, and one for each of the three other updates", round, got, want, liveRows)
		}
		var duplicated int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from (
				select 1 from doc_updates where artifact_id = $1 and version > $2 group by update having count(*) > 1
			) repeated
		`, artifactID, before).Scan(&duplicated); err != nil {
			t.Fatalf("round %d: read the stored updates: %v", round, err)
		}
		if duplicated != 0 {
			t.Fatalf("round %d: %d updates are stored more than once", round, duplicated)
		}
		reader := NewPgVersioned(database)
		loaded, err := reader.Load(ctx, artifactID)
		reader.Close()
		if err != nil {
			t.Fatalf("round %d: load the stored document: %v", round, err)
		}
		stored := newDocumentCopy()
		if err := crdt.ApplyUpdateV1(stored, loaded.Update, nil); err != nil {
			t.Fatalf("round %d: decode the stored document: %v", round, err)
		}
		if pending := stored.PendingStats(); pending.Items != 0 || pending.DeleteRanges != 0 {
			t.Fatalf("round %d: the stored history leaves %d items and %d delete ranges pending", round, pending.Items, pending.DeleteRanges)
		}
		held := stored.StateVector()
		for index, peer := range []*crdt.Doc{first, second, third, retiredPeer, fourth} {
			for client, clock := range peer.StateVector() {
				if held[client] < clock {
					t.Fatalf("round %d: the store does not hold update %d", round, index)
				}
			}
		}
		if err := service.Evict(ctx, artifactID); err != nil {
			t.Fatalf("round %d: evict the room: %v", round, err)
		}
		waitForNoLiveDocument(t, service, artifactID)
	}
	t.Logf("%d rounds in %s", rounds, time.Since(started).Round(time.Millisecond))
}

// A batch's run takes its first class and each later one of the same room instance until one it
// may not take - stored, handed to another append, a repair (not durable) or another instance's -
// or a cap (batchRunLocked); with a suppression slot queued for the room it takes its first class
// alone (roomBatchThrough). The run to the queue's end, and the same queue's run once the slot is
// gone, show each stop is its rule's and not the queue's end.
func TestABatchRunStopsWhereItsRulesSay(t *testing.T) {
	t.Parallel()
	resident, retired := &roomCursor{}, &roomCursor{}
	class := func(seq uint64, cursor *roomCursor, edit func(*queuedClass)) *queuedClass {
		queued := &queuedClass{documentUpdateClass: documentUpdateClass{update: []byte{byte(seq)}, seq: seq, durable: true, cursor: cursor}}
		if edit != nil {
			edit(queued)
		}
		return queued
	}
	stored := func(c *queuedClass) { c.stored.Store(true) }
	handed := func(c *queuedClass) { c.handed = true }
	repair := func(c *queuedClass) { c.durable = false }
	run := func(n int, size int) []*queuedClass {
		queue := make([]*queuedClass, n)
		for index := range queue {
			queue[index] = &queuedClass{documentUpdateClass: documentUpdateClass{update: make([]byte, size), seq: uint64(index + 1), durable: true, cursor: resident}}
		}
		return queue
	}
	for _, row := range []struct {
		name  string
		queue []*queuedClass
		end   int
		full  bool
	}{
		{"to the queue's end", []*queuedClass{class(1, resident, handed), class(2, resident, nil), class(3, resident, nil)}, 3, false},
		{"at a stored update", []*queuedClass{class(1, resident, handed), class(2, resident, nil), class(3, resident, stored), class(4, resident, nil)}, 2, false},
		{"at an update handed to another append", []*queuedClass{class(1, resident, handed), class(2, resident, nil), class(3, resident, handed)}, 2, false},
		{"at a repair", []*queuedClass{class(1, resident, handed), class(2, resident, repair), class(3, resident, nil)}, 1, false},
		{"at a retired instance's update", []*queuedClass{class(1, resident, handed), class(2, retired, nil), class(3, resident, nil)}, 1, false},
		{"at the cap of updates", run(roomAppendBatchUpdates+1, 1), roomAppendBatchUpdates, true},
		{"at the cap of bytes", run(3, roomAppendBatchBytes/2), 2, true},
	} {
		if end, full := batchRunLocked(row.queue, 0); end != row.end || full != row.full {
			t.Errorf("%s: the run ends at %d (full %t), want %d (full %t)", row.name, end, full, row.end, row.full)
		}
	}

	service, artifactID := newTestService(t)
	first := service.queueUpdateClass(artifactID, []byte{1}, documentUpdateClass{seq: 1, durable: true, cursor: resident}, false)
	second := service.queueUpdateClass(artifactID, []byte{2}, documentUpdateClass{seq: 2, durable: true, cursor: resident}, false)
	slot := service.prepareSuppressedPersistence(artifactID)
	if through, _, _ := service.roomBatchThrough(artifactID, first, false); through != first.seq {
		t.Errorf("with a suppression slot queued, the batch runs through position %d, want the first update's %d alone", through, first.seq)
	}
	service.cancelSuppressedPersistence(artifactID, slot)
	if through, _, _ := service.roomBatchThrough(artifactID, first, false); through != second.seq {
		t.Errorf("control: with no suppression slot queued, the batch runs through position %d, want the second update's %d", through, second.seq)
	}
	for _, queued := range []*queuedClass{first, second} {
		class, state, ok := service.consumeUpdateClass(artifactID, queued.update)
		if !ok || class != queued {
			t.Fatalf("the update at position %d was not queued to be taken", queued.seq)
		}
		service.finishUpdateClass(artifactID, state, class)
	}
}

type countingBurstStore struct {
	burstStore
	counted sync.Mutex
	order   []*int
}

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
		name      string
		loneFirst bool
		let       []int
		stores    []int
		stored    []int
	}{
		{name: "the batch commits first while the lone update waits", let: []int{0, 1}, stores: []int{2, 0}, stored: []int{0, 1}},
		{name: "the lone update commits first while the batch waits", let: []int{1, 0}, stores: []int{0, 2}, stored: []int{0, 1}},
		{name: "the lone update's call is taken before the batch", loneFirst: true, let: []int{1, 0}, stores: []int{1, 1}, stored: []int{0, 1}},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			database := storetest.Open(t)
			artifactID := createDocument(t, database, "# First")
			gates := []*burstGate{
				{entered: make(chan struct{}), release: make(chan struct{})},
				{entered: make(chan struct{}), release: make(chan struct{})},
			}
			testcleanup.Add(t, func() {
				for _, gate := range gates {
					gate.let()
				}
			})
			appends := &countingBurstStore{burstStore: burstStore{VersionedStore: testVersioned(t, database), room: artifactID, gates: gates}}
			service := newShutdownTestService(t, database, appends)
			seedServiceText(t, service, artifactID, "First.\n")
			settleCurrentGeneration(t, service, artifactID)
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the document's room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			live := service.srv.GetDoc(artifactID)
			before := storedHead(t, database, artifactID)

			retired := &roomCursor{through: before}
			updates := make([][]byte, 2)
			for index := range updates {
				_, updates[index] = peerEdit(t, live, appendBlocks(t, fmt.Sprintf("Concurrent %d.\n", index)))
				service.queueUpdateClass(artifactID, updates[index], documentUpdateClass{seq: uint64(index + 1), contentChanged: true, durable: true, cursor: retired}, false)
			}
			record := service.room(artifactID)
			adapter := &servicePersistenceAdapter{store: service.persistence, service: service}
			appends.armed.Store(true)

			queueSlot := func() *suppressSlot {
				slot := service.prepareSuppressedPersistence(artifactID)
				service.finishSuppressedPersistence(slot, paragraphUpdate())
				return slot
			}
			var arrived []int
			returned := []chan error{make(chan error, 1), make(chan error, 1)}
			call := func(index int, what string) {
				gate := gates[len(arrived)]
				arrived = append(arrived, index)
				go func() { returned[index] <- adapter.StoreUpdateContext(ctx, artifactID, updates[index]) }()
				select {
				case <-gate.entered:
				case err := <-returned[index]:
					t.Fatalf("%s returned (%v) before it reached the store", what, err)
				case <-testwait.Context(t).Done():
					t.Fatalf("%s never reached the store by the test's give-up", what)
				}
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

			if err := service.Evict(ctx, artifactID); err != nil {
				t.Fatalf("evict the room: %v", err)
			}
			waitForNoLiveDocument(t, service, artifactID)
		})
	}
}

func strandPruneCheckpoint(t *testing.T, database *store.Store, artifactID string, ceiling int64) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into doc_checkpoints (artifact_id, ceiling, state) values ($1, $2, null)
	`, artifactID, ceiling); err != nil {
		t.Fatalf("strand a prune checkpoint at %d: %v", ceiling, err)
	}
}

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
	writer := newProofHistory(t, 606)
	appendUpdates(t, testVersioned(t, storetest.SecondProcess(t, database)), artifactID,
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
	versioned := testVersioned(t, database)
	artifactID := createDocument(t, database, "one")
	appends, err := versioned.pools.roomAppends.Open()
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
	waitFor(t, roomWait(t), "the backend of the append's connection to end with it", func() bool {
		var running bool
		if err := database.Pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1)`, backend.Load()).Scan(&running); err != nil {
			t.Fatalf("read the state of the append backend: %v", err)
		}
		return !running
	})
}

type blockingProxy struct {
	listener net.Listener
	server   string
	blocked  chan struct{}
	released chan struct{}
	blockOne sync.Once
	freeOne  sync.Once
}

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

func (p *blockingProxy) block() { p.blockOne.Do(func() { close(p.blocked) }) }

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

type rollbackWitness struct {
	ended chan rollbackEnd
}

type rollbackEnd struct {
	bounded bool
	budget  time.Duration
	cause   error
	err     error
}

type rollbackContextKey struct{}

func (*rollbackWitness) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*rollbackWitness) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *rollbackWitness) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if len(data.Batch.QueuedQueries) == 1 && data.Batch.QueuedQueries[0].SQL == "rollback" {
		deadline, bounded := ctx.Deadline()
		return context.WithValue(ctx, rollbackContextKey{}, rollbackEnd{bounded: bounded, budget: time.Until(deadline)})
	}
	return ctx
}

func (*rollbackWitness) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

// TraceBatchEnd runs inside pgx, on the connection that sent the batch: it hands the test the first
// rollback's end and never blocks a later one.
func (w *rollbackWitness) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchEndData) {
	if end, ok := ctx.Value(rollbackContextKey{}).(rollbackEnd); ok {
		end.cause, end.err = ctx.Err(), data.Err
		select {
		case w.ended <- end:
		default:
		}
	}
}

// A room's append that returns before its commit rolls its transaction back on its own connection
// before it gives the document's session lock back, and that rollback runs under the bound the
// unlock runs under (duty.LeaseCall). Unbounded, on a half-open connection it waits for the
// kernel's retransmission limit - about fifteen minutes - and it waits holding the room's
// in-process lock, a connection of the room-appends pool and the document's session lock, so the
// room's next writer waits all of that out at holdRoom. Every path that returns before its commit
// sends it: an empty run, a gate refusal, a gate read error, a failed writes batch.
//
// Here the gate refuses a browser's update on an issue closed longer ago than closeMargin
// (ErrIssueClosed), and the link under the append's connection stops forwarding just before the
// rollback (beforeAppendRollback), so the rollback meets a connection whose sends draw neither an
// answer nor an error. The tracer reads the context the rollback batch runs under and its end: a
// deadline no further off than duty.LeaseCall's bound, reached while the proxy still blocks. The
// append's answer and the next writer's way past holdRoom are then waited for as facts.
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

	config := database.Pool.Config().Copy()
	proxy := startBlockingProxy(t, net.JoinHostPort(config.ConnConfig.Host, strconv.Itoa(int(config.ConnConfig.Port))))
	host, port, _ := net.SplitHostPort(proxy.listener.Addr().String())
	number, err := strconv.Atoi(port)
	if err != nil {
		t.Fatalf("read the proxy's port: %v", err)
	}
	config.ConnConfig.Host, config.ConnConfig.Port = host, uint16(number)
	config.ConnConfig.TLSConfig, config.ConnConfig.Fallbacks = nil, nil
	rollback := &rollbackWitness{ended: make(chan rollbackEnd, 1)}
	config.ConnConfig.Tracer = rollback
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool through the proxy: %v", err)
	}
	proxied := &store.Store{Pool: store.NewPool(opened)}
	versioned := NewPgVersioned(proxied)
	defer func() {
		proxy.release()
		versioned.Close()
		proxied.Pool.Close()
	}()
	appends, err := versioned.pools.roomAppends.Open()
	if err != nil {
		t.Fatalf("open the room-appends pool: %v", err)
	}
	var stopped atomic.Bool
	rollingBack := make(chan struct{})
	versioned.beforeAppendRollback = func(room string, _ *pgxpool.Conn) {
		if room != artifactID || !stopped.CompareAndSwap(false, true) {
			return
		}
		proxy.block()
		close(rollingBack)
	}

	update := newProofHistory(t, 405).write("one\n")
	gated := withRoomCursor(ctx, &roomCursor{through: storedHead(t, database, artifactID)})
	refused := make(chan error, 1)
	go func() {
		_, err := versioned.AppendUpdatesWithCredit(gated, artifactID,
			[]BrowserUpdate{{Update: update, ContentChanged: true, Observed: time.Now()}})
		refused <- err
	}()
	lockTaken, reading, held := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	letReading := sync.OnceFunc(func() { close(reading) })
	defer letReading()
	go func() {
		<-rollingBack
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

	probeStart := time.Now()
	probe, cancelProbe := duty.LeaseCall()
	probeDeadline, bounded := probe.Deadline()
	cancelProbe()
	if !bounded {
		t.Fatal("duty.LeaseCall gives its statement no deadline")
	}
	bound := probeDeadline.Sub(probeStart)
	var end rollbackEnd
	select {
	case end = <-rollback.ended:
	case err := <-refused:
		select {
		case end = <-rollback.ended:
			refused <- err
		default:
			t.Fatalf("the append answered %v before any rollback on the half-open connection ended, want ErrIssueClosed after its rollback", err)
		}
	case <-testwait.Context(t).Done():
		t.Fatal("no rollback batch on the half-open connection ended by the test's give-up")
	}
	if !end.bounded || end.budget > bound || !errors.Is(end.cause, context.DeadlineExceeded) || end.err == nil {
		t.Fatalf("the rollback's bounded context = %t, budget %v (want at most %v), context end %v, batch error %v; want its deadline on the half-open connection",
			end.bounded, end.budget, bound, end.cause, end.err)
	}
	if err := testwait.Receive(t, "the append to return after its rollback, which holds the room's lock, its connection and the session lock", refused); !errors.Is(err, ErrIssueClosed) {
		t.Fatalf("the append of an update the gate refuses = %v, want ErrIssueClosed", err)
	}
	if !stopped.Load() {
		t.Fatal("the append returned without rolling a transaction back, so nothing here met the half-open connection")
	}
	testwait.Receive(t, "the room's next writer to get past the room's lock at holdRoom after the append", lockTaken)
	waitFor(t, roomWait(t), "the stuck connection to leave the room-appends pool", func() bool {
		return appends.Stat().TotalConns() == 0
	})
	letReading()
	if err := testwait.Receive(t, "the room's next writer to take a connection of the room-appends pool", held); err != nil {
		t.Fatalf("the room's next writer takes a connection of the room-appends pool: %v", err)
	}
}
