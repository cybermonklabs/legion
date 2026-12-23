package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A load of a log within foldBufferBytes reads its rows, ends its transaction and folds them
// holding no connection of the rooms pool, which every room load and cold read waits on; a load of
// a larger log folds it while it streams it inside the transaction, holding that one connection.
// Either way a room's load (Load) and a cold read (LoadDocument) read the state the log makes: a
// single row as stored, a folded log as its merge reads, a log with parked items keeping them, and
// a log the fold cannot apply served merged, which a cold read refuses as ErrDocumentUnloadable.
func TestALoadReadsOneStateWhetherItFoldsTheLogInMemoryOrStreamed(t *testing.T) {
	t.Parallel()
	fixtures := readHistoryFixtures(t)
	parked, lost, gone := parkedHistory(t)
	unfoldable, _ := unfoldableHistory()
	unfoldableMerged, err := crdt.MergeUpdatesV1(unfoldable...)
	if err != nil {
		t.Fatalf("merge the unfoldable log: %v", err)
	}
	database := storetest.Open(t)
	rooms, err := database.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	ctx := context.Background()
	for _, mode := range []struct {
		name  string
		limit int64
		held  int32
	}{
		{name: "in memory", held: 0},
		{name: "streamed", limit: 1, held: 1},
	} {
		t.Run(mode.name, func(t *testing.T) {
			versioned := NewPgVersioned(database)
			versioned.foldBufferLimit = mode.limit
			var held []int32
			versioned.beforeFold = func(string) { held = append(held, rooms.Stat().AcquiredConns()) }
			requireFoldHeld := func(t *testing.T, what string) {
				t.Helper()
				if len(held) != 1 || held[0] != mode.held {
					t.Fatalf("%s folded holding %v connections of the rooms pool, want one fold holding %d", what, held, mode.held)
				}
				held = held[:0]
			}
			stored := func(t *testing.T, rows [][]byte) string {
				t.Helper()
				artifactID := createDocument(t, database, "history")
				appendUpdates(t, versioned, artifactID, rows...)
				return artifactID
			}
			load := func(t *testing.T, artifactID string) []byte {
				t.Helper()
				loaded, err := versioned.Load(ctx, artifactID)
				if err != nil {
					t.Fatalf("load: %v", err)
				}
				requireFoldHeld(t, "the load")
				return loaded.Update
			}
			coldRead := func(t *testing.T, artifactID string) []byte {
				t.Helper()
				loaded, err := versioned.LoadDocument(ctx, artifactID)
				if err != nil {
					t.Fatalf("cold read: %v", err)
				}
				requireFoldHeld(t, "the cold read")
				return crdt.EncodeStateAsUpdateV1(loaded.Doc, nil)
			}

			t.Run("one row", func(t *testing.T) {
				row := fixtures[0].update
				artifactID := stored(t, [][]byte{row})
				if got := load(t, artifactID); !bytes.Equal(got, row) {
					t.Fatalf("the load returned %d bytes, want the %d-byte row as stored", len(got), len(row))
				}
				requireReadsAs(t, "the cold read", coldRead(t, artifactID), readMerged(t, [][]byte{row}))
			})
			t.Run("many rows", func(t *testing.T) {
				for index, fixture := range fixtures {
					history := documentHistory(t, fixture.update, fixtures[(index+1)%len(fixtures)].update)
					artifactID := stored(t, history)
					want := readMerged(t, history)
					requireReadsAs(t, fixture.Name+": the load", load(t, artifactID), want)
					requireReadsAs(t, fixture.Name+": the cold read", coldRead(t, artifactID), want)
				}
			})
			t.Run("parked items", func(t *testing.T) {
				artifactID := stored(t, parked)
				requireParkedArrive(t, "the load", load(t, artifactID), lost, gone)
				requireParkedArrive(t, "the cold read", coldRead(t, artifactID), lost, gone)
			})
			t.Run("a log the fold cannot apply", func(t *testing.T) {
				// The log is built for a small pending queue, which the other fixtures above
				// park more than: shrink the store only here, and only once they are read.
				shrinkPendingItems(t, nil, versioned)
				artifactID := stored(t, unfoldable)
				if got := load(t, artifactID); !bytes.Equal(got, unfoldableMerged) {
					t.Fatalf("the load returned %d bytes, want the %d-byte merge of its stored updates", len(got), len(unfoldableMerged))
				}
				if _, err := versioned.LoadDocument(ctx, artifactID); !errors.Is(err, ErrDocumentUnloadable) {
					t.Fatalf("cold read of a log the fold cannot apply: %v, want ErrDocumentUnloadable", err)
				}
				requireFoldHeld(t, "the cold read")
			})
		})
	}
}

// Buffered folds are bounded across the process (foldSlots): with one slot, a second load whose
// rows it reads into memory waits for the slot, holding its read transaction, while the first is
// inside its fold, and folds once the first gives the slot back; a waiter whose context ends
// returns that context's error without folding.
//
// While the slot is held, each later load waits at foldRead's select for it and has not answered,
// and nothing it read under could end that wait before the slot comes back: no deadline on its
// context, no lock_timeout on its session, and no statement_timeout but the role's default
// (store.RoleStatementTimeout), which ends a statement that runs past it and not a session idle in
// its transaction between two statements, as each waiter's is (waitBounds, idleInTransaction). A
// wait with nothing to end it early cannot give up early, so that rules out a load that stops
// waiting and folds without the slot, where a span of the clock would only have watched for an
// early answer. A timer inside foldRead's own select, which no statement carries, is the give-up
// only a span would catch.
func TestABufferedFoldWaitsForASlotWithinItsContext(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bounds := &waitBounds{}
	traced := storetest.TracedStore(t, database, bounds)
	versioned := NewPgVersioned(traced)
	versioned.foldSlots = make(chan struct{}, 1)
	rooms, err := traced.Pool.Rooms()
	if err != nil {
		t.Fatalf("open the rooms pool: %v", err)
	}
	requireSessionTimeouts(t, rooms, "a session of the rooms pool", store.RoleStatementTimeout)
	writer := newProofHistory(t, 101)
	rows := [][]byte{writer.write("First.\n"), writer.write("First.\n\nSecond.\n")}
	holding, waiting := createDocument(t, database, "holding"), createDocument(t, database, "waiting")
	appendUpdates(t, versioned, holding, rows...)
	appendUpdates(t, versioned, waiting, rows...)
	held, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	var waitedFolds atomic.Int32
	versioned.beforeFold = func(room string) {
		switch room {
		case holding:
			close(held)
			<-released
		case waiting:
			waitedFolds.Add(1)
		}
	}
	ctx := context.Background()

	first := make(chan error, 1)
	go func() {
		_, err := versioned.Load(ctx, holding)
		first <- err
	}()
	testwait.Receive(t, "the first load to reach its fold", held)
	// The first load committed its read before its fold, so every statement the store sends from
	// here until the slot is given back is a later load's.
	since := bounds.mark()
	type coldRead struct {
		loaded LoadedDocument
		err    error
	}
	second := make(chan coldRead, 1)
	waiters := make(chan uint64, 1)
	go func() {
		waiters <- goroutinetest.ID()
		loaded, err := versioned.LoadDocument(ctx, waiting)
		second <- coldRead{loaded, err}
	}()
	secondID := testwait.Receive(t, "the second load's goroutine to start", waiters)
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	third := make(chan error, 1)
	go func() {
		waiters <- goroutinetest.ID()
		_, err := versioned.Load(cancelled, waiting)
		third <- err
	}()
	thirdID := testwait.Receive(t, "the third load's goroutine to start", waiters)
	for _, waiter := range []struct {
		name string
		id   uint64
	}{{"second", secondID}, {"third", thirdID}} {
		testwait.Until(t, "the "+waiter.name+" load to wait for the held fold slot inside its read transaction", func() (string, bool) {
			// The holder committed its read before its fold, so the two transactions left open
			// are the waiters', each past its read of the stored log.
			open := idleInTransaction(t, database)
			trace, slot := waitingForAFoldSlot(waiter.id)
			// Read after the wait above, so it covers every statement a load sent before it
			// reached the slot's select.
			if bound := bounds.earlyEnd(since, time.Time{}); bound != "" {
				t.Fatalf("a later load %s while the only slot was held: that can end its wait for the slot early; want nothing to end it but the slot or its own context's cancel", bound)
			}
			select {
			case read := <-second:
				t.Fatalf("the second load returned (%v) while the only slot was held", read.err)
			case err := <-third:
				t.Fatalf("the third load returned (%v) while the only slot was held and its context was live", err)
			default:
			}
			if open != 2 {
				return fmt.Sprintf("%d sessions idle in a transaction, want the two later loads'", open), false
			}
			return trace, slot
		})
	}

	cancel()
	if err := testwait.Receive(t, "the waiter whose context ended to return", third); !errors.Is(err, context.Canceled) {
		t.Fatalf("the waiter whose context ended returned %v, want %v", err, context.Canceled)
	}
	select {
	case read := <-second:
		t.Fatalf("the second load returned (%v) while the only slot was held", read.err)
	default:
	}
	if folds := waitedFolds.Load(); folds != 0 {
		t.Fatalf("the waiting document folded %d times while the only slot was held, want none", folds)
	}

	release()
	if err := testwait.Receive(t, "the first load to return once released", first); err != nil {
		t.Fatalf("the first load: %v", err)
	}
	read := testwait.Receive(t, "the second load to fold once the slot was given back", second)
	if read.err != nil {
		t.Fatalf("the second load: %v", read.err)
	}
	if got := docMarkdown(read.loaded.Doc); got != "First.\n\nSecond.\n" {
		t.Fatalf("the second load reads %q, want the stored document", got)
	}
	if folds := waitedFolds.Load(); folds != 1 {
		t.Fatalf("the waiting document folded %d times, want the second load's one fold", folds)
	}
}

// waitingForAFoldSlot reports whether the goroutine with this id waits at a select whose innermost
// frame outside the runtime is foldRead: the wait for one of the process's fold slots, the one
// select foldRead makes. It answers that goroutine's trace, for the wait's failure to print.
func waitingForAFoldSlot(id uint64) (string, bool) {
	trace, live := goroutinetest.Trace(id)
	if !live {
		return trace, false
	}
	state, frames, _ := strings.Cut(trace, "\n")
	if !strings.Contains(state, " [select") {
		return trace, false
	}
	for _, frame := range strings.Split(frames, "\n") {
		if strings.HasPrefix(frame, "\t") || strings.HasPrefix(frame, "runtime.") {
			continue
		}
		return trace, strings.Contains(frame, ".(*PgVersioned).foldRead(")
	}
	return trace, false
}

// waitBounds records each statement a traced store's connections send (storetest.TracedStore),
// pipelines included, with the deadline of the context it was sent under: a test reads from it
// whether a call it waits on could stop waiting before the test's own bound for anything but what
// it waits for. A statement that sets a lock_timeout or a statement_timeout bounds what the session
// waits on from then on, and a deadline on the call's context ends whatever waits within it. A
// bound set for its transaction alone (set_config(…, true), set local) ends with that transaction,
// so once its connection answers outside a transaction after it, as it does when a pipeline's
// implicit transaction ends, it bounds nothing the session waits on later. The lift of the role's
// default statement_timeout (store.LiftDefaultStatementTimeout) sets no bound: it takes that
// default off the rest of its transaction.
type waitBounds struct {
	mu         sync.Mutex
	statements []boundedStatement
}

type boundedStatement struct {
	sql      string
	deadline time.Time
	left     time.Duration
	conn     *pgx.Conn
	// settled is whether conn answered outside a transaction after the statement ran, which ends a
	// bound the statement set for its transaction alone.
	settled bool
}

func (w *waitBounds) record(ctx context.Context, conn *pgx.Conn, statements ...string) {
	deadline, bounded := ctx.Deadline()
	var left time.Duration
	if bounded {
		left = time.Until(deadline)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, sql := range statements {
		w.statements = append(w.statements, boundedStatement{sql: sql, deadline: deadline, left: left, conn: conn})
	}
}

// settle marks each statement conn sent as settled where conn now answers outside a transaction.
func (w *waitBounds) settle(conn *pgx.Conn) {
	if conn.PgConn().TxStatus() != 'I' {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.statements {
		if w.statements[i].conn == conn {
			w.statements[i].settled = true
		}
	}
}

func (w *waitBounds) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.record(ctx, conn, data.SQL)
	return ctx
}

func (w *waitBounds) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	w.settle(conn)
}

func (w *waitBounds) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, queued.SQL)
	}
	w.record(ctx, conn, statements...)
	return ctx
}

func (*waitBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *waitBounds) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	w.settle(conn)
}

// mark is where the statements recorded from now on start, for a later earlyEnd since it.
func (w *waitBounds) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.statements)
}

// earlyEnd describes the first statement recorded since mark that sets a lock_timeout or a
// statement_timeout still in force - for the session, or for a transaction its connection has not
// ended since (settled) - other than the statements a registry take sends around its wait
// (liftAround), or that was sent under a deadline earlier than notBefore (under any deadline where
// notBefore is zero), as what the caller did, and answers "" when none was.
func (w *waitBounds) earlyEnd(since int, notBefore time.Time) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, statement := range w.statements[since:] {
		sql := strings.Join(strings.Fields(statement.sql), " ")
		lower := strings.ToLower(sql)
		bounds := strings.Contains(lower, "lock_timeout") || strings.Contains(lower, "statement_timeout")
		ended := statement.settled && (strings.HasPrefix(lower, "set local ") || (strings.Contains(lower, "set_config(") && strings.HasSuffix(lower, ", true)")))
		if bounds && !liftAround[sql] && !ended {
			return fmt.Sprintf("set a session timeout (%q)", sql)
		}
		if !statement.deadline.IsZero() && (notBefore.IsZero() || statement.deadline.Before(notBefore)) {
			return fmt.Sprintf("ran a statement under a deadline %s away (%q)", statement.left.Round(time.Millisecond), sql)
		}
	}
	return ""
}

// liftAround holds, with their whitespace collapsed, the statements a registry take that waits
// sends in its lock's own pipeline: the lift of the role's default (store.LiftDefaultStatementTimeout),
// which a timed take sends with the server's clock beside it, and the keeping of the bound in force
// before it in a placeholder setting (store.SaveStatementTimeout) and its return once the lock is
// granted (store.RestoreStatementTimeout). None of them bounds the wait: the placeholder is no
// timeout, and Postgres runs the return only after the lock statement ahead of it answers.
var liftAround = func() map[string]bool {
	around := map[string]bool{}
	for _, sql := range []string{
		store.LiftDefaultStatementTimeout,
		store.LiftDefaultStatementTimeout + ", clock_timestamp()",
		store.SaveStatementTimeout,
		store.RestoreStatementTimeout,
	} {
		around[strings.Join(strings.Fields(sql), " ")] = true
	}
	return around
}()

// requireSessionTimeouts fails the test unless a session of pool runs with lock_timeout off and
// statement_timeout at statement: what the server's, the database's and the role's settings and
// the pool's startup parameters give each of its sessions before a statement of its own sets one
// (waitBounds).
func requireSessionTimeouts(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, what string, statement time.Duration) {
	t.Helper()
	var lock string
	var milliseconds int64
	if err := pool.QueryRow(context.Background(), `select current_setting('lock_timeout'), (select setting::bigint from pg_settings where name = 'statement_timeout')`).Scan(&lock, &milliseconds); err != nil {
		t.Fatalf("read the lock_timeout and statement_timeout of %s: %v", what, err)
	}
	if started := time.Duration(milliseconds) * time.Millisecond; lock != "0" || started != statement {
		t.Fatalf("%s starts with lock_timeout %s and statement_timeout %s, want lock_timeout off and statement_timeout %s", what, lock, started, statement)
	}
}

// idleInTransaction counts the sessions of the test's database that hold a transaction open
// without running a statement in it.
func idleInTransaction(t *testing.T, database *store.Store) int {
	t.Helper()
	var sessions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database() and state = 'idle in transaction'
	`).Scan(&sessions); err != nil {
		t.Fatalf("count the sessions idle in a transaction: %v", err)
	}
	return sessions
}

// A fold of rows read into memory ends with its context, as a fold that streams them does: a load
// or a cold read whose context ends once its read transaction has committed, before its fold
// starts, returns the context's error and no state, and a fold whose context ends between two
// updates applies none after it and returns that error.
func TestABufferedFoldEndsWithItsContext(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	writer := newProofHistory(t, 101)
	rows := [][]byte{
		writer.write("First.\n"),
		writer.write("First.\n\nSecond.\n"),
		writer.write("First.\n\nSecond.\n\nThird.\n"),
	}
	artifactID := createDocument(t, database, "cancelled")
	appendUpdates(t, versioned, artifactID, rows...)

	t.Run("before the fold starts", func(t *testing.T) {
		loadCtx, cancelLoad := context.WithCancel(context.Background())
		defer cancelLoad()
		versioned.beforeFold = func(string) { cancelLoad() }
		loaded, err := versioned.Load(loadCtx, artifactID)
		if !errors.Is(err, context.Canceled) || loaded.Update != nil || loaded.Version != 0 {
			t.Fatalf("the load whose context ended before its fold returned %d bytes at version %d (%v), want none and %v",
				len(loaded.Update), loaded.Version, err, context.Canceled)
		}
		readCtx, cancelRead := context.WithCancel(context.Background())
		defer cancelRead()
		versioned.beforeFold = func(string) { cancelRead() }
		document, err := versioned.LoadDocument(readCtx, artifactID)
		if !errors.Is(err, context.Canceled) || document.Doc != nil || document.Stamp != (DocumentStamp{}) {
			t.Fatalf("the cold read whose context ended before its fold returned %+v (%v), want no document and %v",
				document.Stamp, err, context.Canceled)
		}
	})
	t.Run("between updates", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		replay := memoryUpdates(ctx, rows)
		applied := 0
		state, err := stateThrough(nil, artifactID, 3, func(use func([]byte) error) error {
			return replay(func(update []byte) error {
				applied++
				if applied == 2 {
					cancel()
				}
				return use(update)
			})
		}, maxUpdateItems)
		if !errors.Is(err, context.Canceled) || state != nil || applied != 2 {
			t.Fatalf("the fold whose context ended after its second update returned %d bytes (%v) after %d updates, want none, %v and two",
				len(state), err, applied, context.Canceled)
		}
	})
}

// roomLoadService is a service on a database of its own whose room loads record each stored state
// their load hook decodes (bootstrapLoadedState), by room.
func roomLoadService(t *testing.T) (*Service, *PgVersioned, *roomDecodes) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: versioned, Events: events.NewBroker(), Settle: time.Hour})
	decodes := &roomDecodes{states: make(map[string][][]byte)}
	service.bootstrapping = decodes.decoded
	testcleanup.Add(t, func() {
		stop, cancel := context.WithTimeout(context.Background(), recoveryBound)
		defer cancel()
		_ = service.Shutdown(stop)
	})
	return service, versioned, decodes
}

// roomDecodes is every stored state a room's load hook decoded, by room, in order.
type roomDecodes struct {
	mu     sync.Mutex
	states map[string][][]byte
}

func (d *roomDecodes) decoded(room string, state []byte) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.states[room] = append(d.states[room], state)
}

func (d *roomDecodes) of(room string) [][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([][]byte(nil), d.states[room]...)
}

// A room's load decodes the state its store read once, in the room's own load hook: ygo is handed
// no bytes to decode. A single stored row is that decode alone, of the row as stored; a folded log
// is decoded by the fold's read-back too, and then once in the room. Either room reads the text
// its history wrote.
func TestARoomLoadDecodesItsStoredStateOnceInTheRoom(t *testing.T) {
	t.Parallel()
	service, versioned, decodes := roomLoadService(t)
	ctx := context.Background()
	writer := crdt.New(crdt.WithClientID(7))
	written := writer.GetText("t")
	var folded [][]byte
	for _, edit := range []func(*crdt.Transaction){
		func(txn *crdt.Transaction) { written.Insert(txn, 0, "base", nil) },
		func(txn *crdt.Transaction) { written.Insert(txn, 4, " gone", nil) },
		func(txn *crdt.Transaction) { written.Delete(txn, 4, 5) },
		func(txn *crdt.Transaction) { written.Insert(txn, 4, " kept", nil) },
	} {
		before := writer.StateVector()
		writer.Transact(edit)
		folded = append(folded, crdt.EncodeStateAsUpdateV1(writer, before))
	}

	for _, test := range []struct {
		name string
		rows [][]byte
		text string
	}{
		{"one stored row", folded[:1], "base"},
		{"a folded log", folded, "base kept"},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := createDocument(t, service.store, "history")
			appendUpdates(t, versioned, artifactID, test.rows...)
			stored, err := versioned.Load(ctx, artifactID)
			if err != nil {
				t.Fatalf("load the stored state: %v", err)
			}
			if len(test.rows) == 1 && !bytes.Equal(stored.Update, test.rows[0]) {
				t.Fatalf("the store loaded %d bytes of one row, want the %d-byte row as stored", len(stored.Update), len(test.rows[0]))
			}
			// What ygo itself decodes: nothing.
			adapter := &servicePersistenceAdapter{store: versioned, service: service}
			if handed, err := adapter.LoadDoc(artifactID); err != nil || len(handed) != 0 {
				t.Fatalf("LoadDoc handed ygo %d bytes (%v), want none", len(handed), err)
			}
			if kept := service.takeLoadedState(artifactID); !bytes.Equal(kept, stored.Update) {
				t.Fatalf("LoadDoc kept %d bytes for the room's load hook, want the %d-byte stored state", len(kept), len(stored.Update))
			}

			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			live := service.srv.GetDoc(artifactID)
			if live == nil {
				t.Fatal("the room loaded no document")
			}
			if got := live.GetText("t").ToString(); got != test.text {
				t.Fatalf("the room reads %q, want %q", got, test.text)
			}
			if states := decodes.of(artifactID); len(states) != 1 || !bytes.Equal(states[0], stored.Update) {
				t.Fatalf("the room's load decoded %d states, want the stored state decoded once", len(states))
			}
		})
	}
}

// A history that does not decode in the room fails the room as the check before the room's
// decode (validateUpdate) failed it: the caller gets the error that check gives for the same bytes,
// the room's failure holds it, its failed-room eviction runs, no room is published, and the next
// access loads the history afresh and fails the same way. A single stored row that parks more
// than the server's pending cap does not load, nor does a log the fold cannot apply, served
// merged.
func TestARoomWhoseHistoryDoesNotDecodeFailsFromTheRoomsOwnDecode(t *testing.T) {
	t.Parallel()
	service, versioned, decodes := roomLoadService(t)
	// Before any room opens: ygo reads the server's cap as each room loads, and the log below is
	// built to park more than that cap holds.
	shrinkPendingItems(t, service, versioned)
	ctx := context.Background()
	evicting := make(chan string, 1)
	release := make(chan struct{}, 1)
	finished := make(chan struct{})
	service.beforeFailedEviction = func(room string) {
		evicting <- room
		select {
		case <-release:
		case <-finished:
		}
	}
	testcleanup.Add(t, func() { close(finished) })
	unfoldable, _ := unfoldableHistory()
	merged, err := crdt.MergeUpdatesV1(unfoldable...)
	if err != nil {
		t.Fatalf("merge the unfoldable log: %v", err)
	}

	for _, test := range []struct {
		name  string
		store func(t *testing.T, artifactID string)
	}{
		{"one stored row", func(t *testing.T, artifactID string) {
			// A row no append takes (AppendUpdatesWithCredit decodes it under the same cap),
			// stored as it is.
			if _, err := service.store.Pool.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
			`, artifactID, merged); err != nil {
				t.Fatalf("store the row: %v", err)
			}
		}},
		{"a log served merged", func(t *testing.T, artifactID string) {
			appendUpdates(t, versioned, artifactID, unfoldable...)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			artifactID := createDocument(t, service.store, "unloadable")
			test.store(t, artifactID)
			stored, err := versioned.Load(ctx, artifactID)
			if err != nil {
				t.Fatalf("load the stored state: %v", err)
			}
			if !bytes.Equal(stored.Update, merged) {
				t.Fatalf("the store loaded %d bytes, want the %d-byte merge", len(stored.Update), len(merged))
			}
			want := validateUpdate(stored.Update, service.maxPendingItems)
			if want == nil {
				t.Fatal("the stored state decodes, so nothing here is tested")
			}

			for access := 1; access <= 2; access++ {
				err := service.warmLiveDocument(ctx, artifactID)
				if !wrapsDecodeError(err, want) {
					t.Fatalf("access %d: the room's load = %v, want the decode's error %q", access, err, want)
				}
				if room := testwait.Receive(t, fmt.Sprintf("access %d: the room that cannot load to fail", access), evicting); room != artifactID {
					t.Fatalf("access %d: failed room %s, want %s", access, room, artifactID)
				}
				// The eviction waits here, so the failure is the one this access recorded.
				state := service.lockExistingState(artifactID)
				if state == nil {
					t.Fatalf("access %d: the failed room has no record", access)
				}
				cause := state.failed
				service.unlockState(artifactID, state)
				if cause == nil || cause.Error() != want.Error() || errors.Is(cause, crdt.ErrInvalidUpdate) != errors.Is(want, crdt.ErrInvalidUpdate) {
					t.Fatalf("access %d: the room failed for %v, want the decode's error %q", access, cause, want)
				}
				if !errors.Is(err, cause) {
					t.Fatalf("access %d: the caller got %v, not the failure the room recorded", access, err)
				}
				if failure := service.roomFailure(artifactID); !errors.Is(failure, ErrServiceUnavailable) || !errors.Is(failure, cause) {
					t.Fatalf("access %d: the room's failure = %v, want ErrServiceUnavailable for the decode's error", access, failure)
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatalf("access %d: a room that did not load is served", access)
				}
				release <- struct{}{}
				recovered, cancel := context.WithTimeout(ctx, recoveryBound)
				err = service.awaitRoomRecovery(recovered, artifactID)
				cancel()
				if err != nil {
					t.Fatalf("access %d: the failed room's eviction: %v", access, err)
				}
				if service.srv.GetDoc(artifactID) != nil {
					t.Fatalf("access %d: a room that did not load is served after its eviction", access)
				}
				if states := decodes.of(artifactID); len(states) != access || !bytes.Equal(states[access-1], stored.Update) {
					t.Fatalf("access %d: the room's loads decoded %d states, want the stored state once per access", access, len(states))
				}
			}
		})
	}
}

// wrapsDecodeError reports whether err carries want, a decode's error, as the same error: one in
// its chain that says what want says and is the sentinel want is.
func wrapsDecodeError(err, want error) bool {
	if err == nil {
		return false
	}
	if err.Error() == want.Error() {
		return errors.Is(err, crdt.ErrInvalidUpdate) == errors.Is(want, crdt.ErrInvalidUpdate)
	}
	switch wrapped := err.(type) {
	case interface{ Unwrap() error }:
		return wrapsDecodeError(wrapped.Unwrap(), want)
	case interface{ Unwrap() []error }:
		for _, each := range wrapped.Unwrap() {
			if wrapsDecodeError(each, want) {
				return true
			}
		}
	}
	return false
}
