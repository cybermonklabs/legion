package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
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

// A load of a log within foldBufferBytes reads its rows into memory, and a load of a larger log
// writes them to a spool; either ends its transaction before it folds them, so the fold holds no
// connection of the rooms pool, which every room load and cold read waits on. Either way a room's
// load (Load) and a cold read (LoadDocument) read the state the log makes: a single row as stored,
// a folded log as its merge reads, a log with parked items keeping them, and a log the fold cannot
// apply served merged, which a cold read refuses as ErrDocumentUnloadable.
func TestALoadReadsOneStateWhetherItFoldsTheLogInMemoryOrFromASpool(t *testing.T) {
	t.Parallel()
	fixtures := readHistoryFixtures(t)
	parked, lost, gone := parkedHistory(t)
	unfoldable, _ := unfoldableHistory()
	unfoldableMerged, err := crdt.MergeUpdatesV1(unfoldable...)
	if err != nil {
		t.Fatalf("merge the unfoldable log: %v", err)
	}
	database := storetest.Open(t)
	ctx := context.Background()
	for _, mode := range []struct {
		name  string
		limit int64
	}{
		{name: "in memory"},
		{name: "spooled", limit: 1},
	} {
		t.Run(mode.name, func(t *testing.T) {
			versioned := NewPgVersioned(database)
			versioned.foldBufferLimit = mode.limit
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
				return loaded.Update
			}
			coldRead := func(t *testing.T, artifactID string) []byte {
				t.Helper()
				loaded, err := versioned.LoadDocument(ctx, artifactID)
				if err != nil {
					t.Fatalf("cold read: %v", err)
				}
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
			})
		})
	}
}

// Folds are bounded across the process (foldSlots): with one slot, a second load waits for the
// slot while the first is inside its fold, and folds once the first gives the slot back; a waiter
// whose context ends returns that context's error without folding. Neither the fold nor a waiter
// holds a transaction open: the holder committed its read before it folded, and each waiter ended
// its read's transaction before it waited.
//
// While the slot is held, each later load waits at foldRead's select for it and has not answered,
// and nothing it read under could end that wait before the slot comes back: no deadline on its
// context, and no lock_timeout or statement_timeout on its session (waitBounds). A wait with nothing
// to end it early cannot give up early, so that rules out a load that stops waiting and folds
// without the slot, where a span of the clock would only have watched for an early answer. A timer
// inside foldRead's own select, which no statement carries, is the give-up only a span would catch.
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
	requireNoSessionTimeouts(t, rooms, "a session of the rooms pool")
	writer := newProofHistory(t, 101)
	rows := [][]byte{writer.write("First.\n"), writer.write("First.\n\nSecond.\n")}
	holding, waiting := createDocument(t, database, "holding"), createDocument(t, database, "waiting")
	appendUpdates(t, versioned, holding, rows...)
	appendUpdates(t, versioned, waiting, rows...)
	held, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	var waitedFolds, slotWaits atomic.Int32
	versioned.beforeFold = func(room string) {
		switch room {
		case holding:
			close(held)
			<-released
		case waiting:
			waitedFolds.Add(1)
		}
	}
	versioned.waitingForFoldSlot = func(room string) {
		if room == waiting {
			slotWaits.Add(1)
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
		testwait.Until(t, "the "+waiter.name+" load to wait for the held fold slot", func() (string, bool) {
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
			return trace, slot
		})
	}
	if waits := slotWaits.Load(); waits != 2 {
		t.Fatalf("%d later loads found no free slot and waited for one, want both", waits)
	}
	if open := openTransactions(t, database); open != 0 {
		t.Fatalf("%d sessions hold a transaction open while one load folds and two wait for its slot, want none", open)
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
// waits on from then on, and a deadline on the call's context ends whatever waits within it.
type waitBounds struct {
	mu         sync.Mutex
	statements []boundedStatement
}

type boundedStatement struct {
	sql      string
	deadline time.Time
	left     time.Duration
}

func (w *waitBounds) record(ctx context.Context, statements ...string) {
	deadline, bounded := ctx.Deadline()
	var left time.Duration
	if bounded {
		left = time.Until(deadline)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, sql := range statements {
		w.statements = append(w.statements, boundedStatement{sql: sql, deadline: deadline, left: left})
	}
}

func (w *waitBounds) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.record(ctx, data.SQL)
	return ctx
}

func (*waitBounds) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *waitBounds) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	statements := make([]string, 0, len(data.Batch.QueuedQueries))
	for _, queued := range data.Batch.QueuedQueries {
		statements = append(statements, queued.SQL)
	}
	w.record(ctx, statements...)
	return ctx
}

func (*waitBounds) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*waitBounds) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// mark is where the statements recorded from now on start, for a later earlyEnd since it.
func (w *waitBounds) mark() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.statements)
}

// earlyEnd describes the first statement recorded since mark that sets a lock_timeout or a
// statement_timeout, other than tryBound, or that was sent under a deadline earlier than notBefore
// (under any deadline where notBefore is zero), as what the caller did, and answers "" when none
// was. tryBound, where one is given, is the bound of one try of a wait that tries again while its
// context lasts, so it ends that try and not the wait.
func (w *waitBounds) earlyEnd(since int, notBefore time.Time, tryBound ...string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, statement := range w.statements[since:] {
		sql := strings.Join(strings.Fields(statement.sql), " ")
		if lower := strings.ToLower(sql); (strings.Contains(lower, "lock_timeout") || strings.Contains(lower, "statement_timeout")) && !slices.Contains(tryBound, sql) {
			return fmt.Sprintf("set a session timeout (%q)", sql)
		}
		if !statement.deadline.IsZero() && (notBefore.IsZero() || statement.deadline.Before(notBefore)) {
			return fmt.Sprintf("ran a statement under a deadline %s away (%q)", statement.left.Round(time.Millisecond), sql)
		}
	}
	return ""
}

// sent counts the statements recorded since mark that are sql.
func (w *waitBounds) sent(since int, sql string) int {
	w.mu.Lock()
	defer w.mu.Unlock()
	var count int
	for _, statement := range w.statements[since:] {
		if strings.Join(strings.Fields(statement.sql), " ") == sql {
			count++
		}
	}
	return count
}

// requireNoSessionTimeouts fails the test unless a session of pool runs with lock_timeout and
// statement_timeout off: what the server's, the database's and the role's settings and the pool's
// startup parameters give each of its sessions before a statement of its own sets one (waitBounds).
func requireNoSessionTimeouts(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, what string) {
	t.Helper()
	var lock, statement string
	if err := pool.QueryRow(context.Background(), `select current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&lock, &statement); err != nil {
		t.Fatalf("read the lock_timeout and statement_timeout of %s: %v", what, err)
	}
	if lock != "0" || statement != "0" {
		t.Fatalf("%s starts with lock_timeout %s and statement_timeout %s, want both off", what, lock, statement)
	}
}

// openTransactions counts the client sessions of the test's database, other than the one that
// asks, that hold a transaction open, running a statement in it or idle.
func openTransactions(t *testing.T, database *store.Store) int {
	t.Helper()
	var sessions int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend'
			and xact_start is not null and pid <> pg_backend_pid()
	`).Scan(&sessions); err != nil {
		t.Fatalf("count the sessions that hold a transaction open: %v", err)
	}
	return sessions
}

// A fold of rows read into memory ends with its context, as a fold from a spool does: a load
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

// A load, a cold read and a compaction of a log past foldBufferBytes fold it once their read
// transaction has ended: while each folds, no session of the database holds a transaction open,
// and once each returns no spool file is left. Each reads the state a fold of the same rows read
// into memory reads, byte for byte, and a compaction stores the row that one stores, for a log the
// fold reads once as for one whose parked items it reads a second time.
func TestALogPastTheBufferFoldsFromASpoolOnceItsTransactionHasEnded(t *testing.T) {
	t.Parallel()
	fixtures := readHistoryFixtures(t)
	parked, _, _ := parkedHistory(t)
	database := storetest.Open(t)
	inMemory := NewPgVersioned(database)
	spooled := NewPgVersioned(database)
	spooled.foldBufferLimit = 1
	spooled.foldSpoolDir = t.TempDir()
	var open []int
	spooled.beforeFold = func(string) { open = append(open, openTransactions(t, database)) }
	requireFoldedOutsideItsTransaction := func(what string) {
		t.Helper()
		if len(open) != 1 || open[0] != 0 {
			t.Fatalf("%s folded seeing %v sessions holding a transaction open, want one fold seeing none", what, open)
		}
		open = open[:0]
		if left := spoolFiles(t, spooled.foldSpoolDir); left != 0 {
			t.Fatalf("%s left %d spool files behind, want none", what, left)
		}
	}
	ctx := context.Background()
	for _, history := range []struct {
		name     string
		rows     [][]byte
		compacts bool
	}{
		{name: "many rows", rows: documentHistory(t, fixtures[0].update, fixtures[1%len(fixtures)].update), compacts: true},
		{name: "parked items", rows: parked},
	} {
		kept, folded := createDocument(t, database, "in memory"), createDocument(t, database, "spooled")
		appendUpdates(t, inMemory, kept, history.rows...)
		appendUpdates(t, spooled, folded, history.rows...)

		want, err := inMemory.Load(ctx, kept)
		if err != nil {
			t.Fatalf("%s: load the rows in memory: %v", history.name, err)
		}
		got, err := spooled.Load(ctx, folded)
		if err != nil {
			t.Fatalf("%s: load the rows from a spool: %v", history.name, err)
		}
		requireFoldedOutsideItsTransaction(history.name + ": the load")
		if !bytes.Equal(got.Update, want.Update) || got.Version != want.Version {
			t.Fatalf("%s: the load from a spool returned %d bytes at version %d, want the %d bytes at version %d of the load in memory",
				history.name, len(got.Update), got.Version, len(want.Update), want.Version)
		}

		wantRead, gotRead := loadDocument(t, inMemory, kept), loadDocument(t, spooled, folded)
		requireFoldedOutsideItsTransaction(history.name + ": the cold read")
		if got, want := crdt.EncodeStateAsUpdateV1(gotRead.Doc, nil), crdt.EncodeStateAsUpdateV1(wantRead.Doc, nil); !bytes.Equal(got, want) {
			t.Fatalf("%s: the cold read from a spool encodes as %d bytes, want the %d bytes of the cold read in memory", history.name, len(got), len(want))
		}

		wantCompaction := compactAged(t, inMemory, database, kept)
		gotCompaction := compactAged(t, spooled, database, folded)
		requireFoldedOutsideItsTransaction(history.name + ": the compaction")
		if gotCompaction != wantCompaction || (history.compacts && wantCompaction.outcome != compactCompacted) {
			t.Fatalf("%s: the compaction from a spool = %+v, the compaction in memory = %+v, want them the same and compacted where the log compacts",
				history.name, gotCompaction, wantCompaction)
		}
		wantRows, gotRows := storedRows(t, database, kept), storedRows(t, database, folded)
		if len(gotRows) != len(wantRows) {
			t.Fatalf("%s: the compaction from a spool left %d rows, want the %d the compaction in memory left", history.name, len(gotRows), len(wantRows))
		}
		for index := range wantRows {
			if !bytes.Equal(gotRows[index].update, wantRows[index].update) || gotRows[index].contentChanged != wantRows[index].contentChanged {
				t.Fatalf("%s: row %d after the compaction from a spool differs from the row the compaction in memory left", history.name, index)
			}
		}
	}
}

// The spool keeps the snapshot's row bytes even after a prune removes them. Hold a cold read
// before its fold, prune away its parked updates, then let the fold replay its spool twice.
// Its document must still hold those updates, and its stamp must still name the snapshot it read.
func TestASpooledColdReadKeepsItsSnapshotWhileTheStoredHistoryIsPruned(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	versioned.foldBufferLimit = 1
	versioned.foldSpoolDir = t.TempDir()
	history, lost, gone := parkedHistory(t)
	artifactID := createDocument(t, database, "parked")
	appendUpdates(t, versioned, artifactID, history...)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stamp, err := versioned.DocumentStamp(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the stamp before the prune: %v", err)
	}
	held, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	versioned.beforeFold = func(string) {
		close(held)
		<-released
	}
	var loaded LoadedDocument
	done := make(chan struct{})
	go func() {
		loaded, err = versioned.LoadDocument(ctx, artifactID)
		close(done)
	}()
	select {
	case <-held:
	case <-time.After(roomWait(t)):
		t.Fatal("the cold read never reached its fold")
	}
	if open := openTransactions(t, database); open != 0 {
		t.Fatalf("%d sessions hold a transaction open while the spooled fold is blocked, want none", open)
	}
	if err := NewPgVersioned(database).PruneAfter(ctx, artifactID, 1, nil); err != nil {
		t.Fatalf("prune the stored history while the cold read is blocked: %v", err)
	}
	release()
	select {
	case <-done:
	case <-time.After(roomWait(t)):
		t.Fatal("the cold read did not return once its fold was released")
	}
	if err != nil || loaded.Doc == nil || loaded.Stamp != stamp {
		t.Fatalf("the cold read returned a document at %+v (%v), want the snapshot at %+v", loaded.Stamp, err, stamp)
	}
	requireParkedArrive(t, "the spooled snapshot", crdt.EncodeStateAsUpdateV1(loaded.Doc, nil), lost, gone)
	if files := spoolFiles(t, versioned.foldSpoolDir); files != 0 {
		t.Fatalf("the completed cold read left %d spools behind, want none", files)
	}
}

// A fold from a spool whose context ends leaves nothing behind: a load, a cold read and a
// compaction of a log past foldBufferBytes whose context ends once their transaction has committed,
// before the fold starts, each return the context's error and no state, and then no spool file is
// left, no session of the database holds a transaction open, and the rows stand as stored.
func TestAFoldFromASpoolWhoseContextEndsLeavesNothingBehind(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	versioned.foldBufferLimit = 1
	versioned.foldSpoolDir = t.TempDir()
	writer := newProofHistory(t, 101)
	artifactID := createDocument(t, database, "cancelled")
	appendUpdates(t, versioned, artifactID,
		writer.write("First.\n"), writer.write("First.\n\nSecond.\n"), writer.write("First.\n\nSecond.\n\nThird.\n"))
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	stored := storedRows(t, database, artifactID)
	cancelAtFold := func(cancel context.CancelFunc) {
		versioned.beforeFold = func(string) { cancel() }
	}
	requireNothingLeft := func(what string, err error) {
		t.Helper()
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("%s whose context ended before its fold returned %v, want %v", what, err, context.Canceled)
		}
		if left := spoolFiles(t, versioned.foldSpoolDir); left != 0 {
			t.Fatalf("%s left %d spools behind, want none", what, left)
		}
		if open := openTransactions(t, database); open != 0 {
			t.Fatalf("%s left %d sessions holding a transaction open, want none", what, open)
		}
	}

	loadCtx, cancelLoad := context.WithCancel(context.Background())
	defer cancelLoad()
	cancelAtFold(cancelLoad)
	loaded, err := versioned.Load(loadCtx, artifactID)
	if loaded.Update != nil || loaded.Version != 0 {
		t.Fatalf("the load whose context ended before its fold returned %d bytes at version %d, want none", len(loaded.Update), loaded.Version)
	}
	requireNothingLeft("the load", err)

	readCtx, cancelRead := context.WithCancel(context.Background())
	defer cancelRead()
	cancelAtFold(cancelRead)
	document, err := versioned.LoadDocument(readCtx, artifactID)
	if document.Doc != nil || document.Stamp != (DocumentStamp{}) {
		t.Fatalf("the cold read whose context ended before its fold returned %+v, want no document", document.Stamp)
	}
	requireNothingLeft("the cold read", err)

	compactCtx, cancelCompact := context.WithCancel(context.Background())
	defer cancelCompact()
	cancelAtFold(cancelCompact)
	result, err := versioned.compactRoom(compactCtx, artifactID, tailRule, false)
	if result != (compactResult{}) {
		t.Fatalf("the compaction whose context ended before its fold returned %+v, want no outcome", result)
	}
	requireNothingLeft("the compaction", err)
	requireRowsAsStored(t, database, artifactID, stored)
}

// A read with nothing to fold takes no fold slot, so it waits for no fold: while the one slot is
// held by a fold that does not end, a load and a cold read of a document with no stored update
// return what such a document reads as, and a compaction of a document of one row returns having
// nothing to fold, none of them waiting for the slot.
func TestAReadWithNothingToFoldWaitsForNoFoldSlot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	versioned.foldSlots = make(chan struct{}, 1)
	writer := newProofHistory(t, 101)
	holding := createDocument(t, database, "holding")
	appendUpdates(t, versioned, holding, writer.write("First.\n"), writer.write("First.\n\nSecond.\n"))
	empty, single := createDocument(t, database, "empty"), createDocument(t, database, "single")
	appendUpdates(t, versioned, single, newProofHistory(t, 102).write("Only.\n"))
	ageUpdatesThrough(t, database, single, everyVersion, time.Hour)
	held, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	var slotWaits atomic.Int32
	versioned.beforeFold = func(room string) {
		if room == holding {
			close(held)
			<-released
		}
	}
	versioned.waitingForFoldSlot = func(string) { slotWaits.Add(1) }
	ctx := context.Background()

	first := make(chan error, 1)
	go func() {
		_, err := versioned.Load(ctx, holding)
		first <- err
	}()
	select {
	case <-held:
	case <-time.After(roomWait(t)):
		t.Fatal("the first load never reached its fold")
	}
	answers := func(what string, call func() error) {
		t.Helper()
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("%s while the only slot was held: %v", what, err)
			}
		case <-time.After(roomWait(t)):
			t.Fatalf("%s waited behind the fold that holds the only slot", what)
		}
	}
	answers("the load of a document with no stored update", func() error {
		loaded, err := versioned.Load(ctx, empty)
		if err == nil && (loaded.Update != nil || loaded.Version != 0) {
			return fmt.Errorf("returned %d bytes at version %d, want none", len(loaded.Update), loaded.Version)
		}
		return err
	})
	answers("the cold read of a document with no stored update", func() error {
		document, err := versioned.LoadDocument(ctx, empty)
		if err == nil && (document.Doc != nil || document.Stamp != (DocumentStamp{})) {
			return fmt.Errorf("returned a document at %+v, want none", document.Stamp)
		}
		return err
	})
	answers("the compaction of a document of one row", func() error {
		result, err := versioned.compactRoom(ctx, single, tailRule, false)
		if err == nil && result != (compactResult{outcome: compactNothing}) {
			return fmt.Errorf("returned %+v, want nothing to fold", result)
		}
		return err
	})
	if waits := slotWaits.Load(); waits != 0 {
		t.Fatalf("%d reads waited for a fold slot, want none", waits)
	}

	release()
	select {
	case err := <-first:
		if err != nil {
			t.Fatalf("the first load: %v", err)
		}
	case <-time.After(roomWait(t)):
		t.Fatal("the first load did not return once released")
	}
}

// A compaction that waited for a fold slot writes back the rows of the snapshot it folded, not of
// the read that found no slot free: while it waits, every row it would fold is rewritten under a
// new xmin and the head row comes past the tail, and once the slot is free it reads the rows again,
// folds every row its new fold point covers and writes them back compacted, the document reading
// as it did.
func TestACompactionThatWaitedForAFoldSlotWritesTheSnapshotItFolded(t *testing.T) {
	t.Parallel()
	database, versioned, artifactID := newHeldCompactionDocument(t)
	want := storedReading(t, versioned, artifactID)
	versioned.foldSlots = make(chan struct{}, 1)
	holding := createDocument(t, database, "holding")
	writer := newProofHistory(t, 202)
	appendUpdates(t, versioned, holding, writer.write("First.\n"), writer.write("First.\n\nSecond.\n"))
	held, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	testcleanup.Add(t, release)
	var slotWaits atomic.Int32
	versioned.beforeFold = func(room string) {
		if room == holding {
			close(held)
			<-released
		}
	}
	versioned.waitingForFoldSlot = func(room string) {
		if room == artifactID {
			slotWaits.Add(1)
		}
	}

	first := make(chan error, 1)
	go func() {
		_, err := versioned.Load(context.Background(), holding)
		first <- err
	}()
	select {
	case <-held:
	case <-time.After(roomWait(t)):
		t.Fatal("the load that holds the only slot never reached its fold")
	}
	run := compactAside(versioned, artifactID, false)
	waitFor(t, roomWait(t), "the compaction to wait for the only slot", func() bool {
		return slotWaits.Load() == 1
	})
	// Ageing every row rewrites each under a new xmin and takes the head row past the tail, so the
	// snapshot the compaction folds once it has the slot is not the one that found none free.
	ageUpdatesThrough(t, database, artifactID, everyVersion, time.Hour)
	before := storedRows(t, database, artifactID)
	cursor := settlementCursor(t, database, artifactID)

	release()
	select {
	case err := <-first:
		if err != nil {
			t.Fatalf("the load that held the only slot: %v", err)
		}
	case <-time.After(roomWait(t)):
		t.Fatal("the load that held the only slot did not return once released")
	}
	run.await(t, "the compaction never returned once the slot was given back")
	if run.err != nil || run.result.outcome != compactCompacted {
		t.Fatalf("the compaction that waited for the slot = (%+v, %v), want the rows it read again compacted", run.result, run.err)
	}
	requireCompactedFrom(t, database, artifactID, before, before[len(before)-1].version, cursor)
	if got := storedReading(t, versioned, artifactID); got != want {
		t.Fatalf("the compacted document reads\n%s\nwant\n%s", got, want)
	}
}

// spoolFiles counts the files in dir, a test's foldSpoolDir.
func spoolFiles(t *testing.T, dir string) int {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("list the fold spools in %s: %v", dir, err)
	}
	return len(entries)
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
