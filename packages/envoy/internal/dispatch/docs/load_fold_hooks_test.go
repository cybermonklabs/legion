//go:build testhooks

package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	storeRows := func(t *testing.T, versioned *PgVersioned, artifactID string, rows [][]byte) {
		t.Helper()
		updates := make([]BrowserUpdate, len(rows))
		for index, row := range rows {
			updates[index] = BrowserUpdate{Update: row, ContentChanged: true}
		}
		if _, err := versioned.AppendUpdatesWithCredit(ctx, artifactID, updates); err != nil {
			t.Fatalf("store the history: %v", err)
		}
	}
	stored := func(t *testing.T, versioned *PgVersioned, rows [][]byte) string {
		t.Helper()
		artifactID := createDocument(t, database, "history")
		storeRows(t, versioned, artifactID, rows)
		return artifactID
	}
	// The modes differ only in how a load folds the stored rows, and a load reads them in a read-only
	// transaction. So each fixture's history is stored once, and both modes read the same rows.
	storing := NewPgVersioned(database)
	documents := createHistoryDocuments(t, database, len(fixtures))
	histories := make([]foldedFixture, len(fixtures))
	for index, fixture := range fixtures {
		history := documentHistory(t, fixture.update, fixtures[(index+1)%len(fixtures)].update)
		handed := cloneHistory(history)
		storeRows(t, storing, documents[index], handed)
		if changed := changedUpdate(handed, history); changed >= 0 {
			t.Fatalf("%s: storing the history changed update %d of the %d handed in", fixture.Name, changed, len(history))
		}
		histories[index] = foldedFixture{name: fixture.Name, artifactID: documents[index], rows: len(history), want: readMerged(t, history)}
	}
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
			load := func(t *testing.T, artifactID string, rows int) []byte {
				t.Helper()
				loaded, err := versioned.Load(ctx, artifactID)
				if err != nil {
					t.Fatalf("load: %v", err)
				}
				if loaded.Version != persistence.Version(rows) {
					t.Fatalf("the load read version %d, want one for each of the %d stored updates", loaded.Version, rows)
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
				artifactID := stored(t, versioned, [][]byte{row})
				if got := load(t, artifactID, 1); !bytes.Equal(got, row) {
					t.Fatalf("the load returned %d bytes, want the %d-byte row as stored", len(got), len(row))
				}
				requireReadsAs(t, "the cold read", coldRead(t, artifactID), readMerged(t, [][]byte{row}))
			})
			t.Run("many rows", func(t *testing.T) {
				for index := range histories {
					built := &histories[index]
					built.requireRead(t, "the load", load(t, built.artifactID, built.rows))
					built.requireRead(t, "the cold read", coldRead(t, built.artifactID))
				}
			})
			t.Run("parked items", func(t *testing.T) {
				artifactID := stored(t, versioned, parked)
				requireParkedArrive(t, "the load", load(t, artifactID, len(parked)), lost, gone)
				requireParkedArrive(t, "the cold read", coldRead(t, artifactID), lost, gone)
			})
			t.Run("a log the fold cannot apply", func(t *testing.T) {
				shrinkPendingItems(t, nil, versioned)
				artifactID := stored(t, versioned, unfoldable)
				if got := load(t, artifactID, len(unfoldable)); !bytes.Equal(got, unfoldableMerged) {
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

// foldedFixture is one fixture's stored history and the reading the merged history gives.
type foldedFixture struct {
	name       string
	artifactID string
	rows       int
	want       documentReading
	read       []byte
}

func createHistoryDocuments(t *testing.T, database *store.Store, count int) []string {
	t.Helper()
	createDocument(t, database, "history")
	rows, err := database.Pool.Query(context.Background(), `
		with created as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			select 'DOC-1', 'DOC', 'history-' || n, 'document.md', 'doc', false, '{"kind":"user","id":"alice"}'
			from generate_series(1, $1::int) n
			returning id
		), versions as (
			insert into artifact_versions (artifact_id, number, markdown, authors)
			select id, 1, E'history\n', '[{"kind":"user","id":"alice"}]' from created
		)
		select id::text from created
	`, count)
	if err != nil {
		t.Fatalf("create the documents: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("create the documents: %v", err)
	}
	if len(ids) != count {
		t.Fatalf("created %d documents, want %d", len(ids), count)
	}
	return ids
}

func (f *foldedFixture) requireRead(t *testing.T, what string, state []byte) {
	t.Helper()
	if f.read != nil && bytes.Equal(state, f.read) {
		return
	}
	requireReadsAs(t, f.name+": "+what, state, f.want)
	f.read = state
}

func cloneHistory(history [][]byte) [][]byte {
	cloned := make([][]byte, len(history))
	for index, update := range history {
		cloned[index] = bytes.Clone(update)
	}
	return cloned
}

// changedUpdate returns the index of the first update of got that differs from want, or -1.
func changedUpdate(got, want [][]byte) int {
	if len(got) != len(want) {
		return min(len(got), len(want))
	}
	for index := range got {
		if !bytes.Equal(got[index], want[index]) {
			return index
		}
	}
	return -1
}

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
	loadLimit := time.Now().Add(coldReadTimeout)

	first := make(chan error, 1)
	go func() {
		_, err := versioned.Load(ctx, holding)
		first <- err
	}()
	testwait.Receive(t, "the first load to reach its fold", held)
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
			open := idleInTransaction(t, database)
			trace, slot := waitingForAFoldSlot(waiter.id)
			if bound := bounds.earlyEnd(since, loadLimit); bound != "" {
				t.Fatalf("a later load %s while the only slot was held: that can end its wait for the slot early; want nothing to end it but the slot, the load's own limit or its own context's cancel", bound)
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
}

func roomLoadService(t *testing.T) (*Service, *PgVersioned, *roomDecodes) {
	t.Helper()
	database := storetest.Open(t)
	versioned := NewPgVersioned(database)
	service := New(Deps{Store: database, Persistence: versioned, Events: events.NewBroker(), Settle: time.Hour})
	decodes := &roomDecodes{states: make(map[string][][]byte)}
	service.bootstrapping = decodes.decoded
	testcleanup.Add(t, func() {
		drainToGiveUp(t, service)
		_ = service.Shutdown(testwait.Context(t))
	})
	return service, versioned, decodes
}

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
func TestARoomWhoseHistoryDoesNotDecodeFailsFromTheRoomsOwnDecode(t *testing.T) {
	t.Parallel()
	service, versioned, decodes := roomLoadService(t)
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

func TestAReadOfAStoredDocumentStopsAtTheFirstStepAfterItsEnd(t *testing.T) {
	t.Parallel()
	rows := rewrittenRows(t)
	guarded := makeGuardedHistory(t, false)
	cut := func(update []byte) []byte { return update[:len(update)/2] }
	cutRows := append(slices.Clone(rows[:len(rows)-1]), cut(rows[len(rows)-1]))
	lastDecoding := fmt.Sprintf("the decoding of row %d", len(rows))
	foldSteps := []string{"the read of row 1", "the read of row 2", "the decoding of row 1", "the decoding of row 2"}
	for row := 3; row <= len(rows); row++ {
		foldSteps = append(foldSteps, fmt.Sprintf("the read of row %d", row), fmt.Sprintf("the decoding of row %d", row))
	}
	foldSteps = append(foldSteps, "the end of the rows", "the reading back of what the rows make")
	folded := func(updates updateSource) func(context.Context) error {
		return func(ctx context.Context) error {
			_, _, misread, err := fold(ctx, updates, maxUpdateItems)
			return errors.Join(misread, err)
		}
	}
	streamed := func(rows [][]byte) updateSource {
		return storedUpdates(&storedOrderReplayTx{updates: rows}, "room", persistence.Version(len(rows)), nil)
	}
	onlyRow := func(row []byte) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := documentThrough(ctx, nil, "room", 1, memoryUpdates([][]byte{row}), maxUpdateItems)
			return err
		}
	}
	rowReads := make([]string, len(rows))
	for row := range rows {
		rowReads[row] = fmt.Sprintf("the read of row %d", row+1)
	}
	withGuarded := func(state, guarded []byte) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := stateWithGuarded(ctx, state, guarded, maxUpdateItems)
			return err
		}
	}
	restored := func(parts map[int64][]byte) func(context.Context) error {
		return func(ctx context.Context) error {
			return (&guardedCuts{parts: parts}).restore(ctx, copyPageDocument(t, guarded.base, 73))
		}
	}
	mergedInto := func(merged func(*crdt.Doc) *crdt.Doc) func(context.Context) error {
		return func(ctx context.Context) error {
			state, readBack, misread, err := fold(context.Background(), memoryUpdates(rows), maxUpdateItems)
			if err := errors.Join(misread, err); err != nil {
				return err
			}
			versioned := NewPgVersioned(nil)
			versioned.duringHistoryMerge = merged
			_, err = versioned.mergeDeleted(ctx, state, readBack)
			return err
		}
	}
	outsideSchema := func(*crdt.Doc) *crdt.Doc {
		doc := newDocumentCopy()
		fragment := doc.GetXmlFragment(fragmentName)
		doc.Transact(func(txn *crdt.Transaction) { fragment.InsertElement(txn, 0, crdt.NewYXmlElement("callout")) })
		return doc
	}
	type steps map[string]func(context.Context) error
	for _, read := range []struct {
		name     string
		steps    []string
		run      func(context.Context) error
		refusing steps
	}{
		{"the fold of its buffered rows", foldSteps, folded(memoryUpdates(rows)), steps{lastDecoding: folded(memoryUpdates(cutRows))}},
		{"the fold of its streamed rows", foldSteps, folded(streamed(rows)), steps{lastDecoding: folded(streamed(cutRows))}},
		{
			"the document of its only row", []string{"the read of the row", "the end of the rows", "the decoding of the row"},
			onlyRow(rows[0]), steps{"the decoding of the row": onlyRow(cut(rows[0]))},
		},
		{
			"the document of an edit", append(rowReads, "the end of the rows"), func(ctx context.Context) error {
				_, err := editDocument(ctx, memoryUpdates(rows), crdt.NewClientID(), maxUpdateItems)
				return err
			}, nil,
		},
		{
			"the source of a rebuild, with a guarded part and an update that cannot be read",
			[]string{
				"the read of row 1", "the read of row 2", "the end of the rows", "the merging of the guarded parts",
				"the restoring of what they make", "the count of what still waits", "the reading of the text",
			},
			func(ctx context.Context) error {
				cuts := &guardedCuts{parts: map[int64][]byte{2: guarded.update}}
				source, err := NewPgVersioned(nil).rebuildSourceFrom(ctx, "room", memoryUpdates([][]byte{guarded.base, {0xff}}), cuts)
				if err == nil && (source.Refused == nil || source.Doc != nil) {
					return fmt.Errorf("the update that cannot be read was taken: %+v", source)
				}
				return err
			}, nil,
		},
		{
			"the state with its guarded part", []string{"the decoding of the state", "the restoring of the guarded part"},
			withGuarded(guarded.base, guarded.update), steps{
				"the decoding of the state":         withGuarded(cut(guarded.base), guarded.update),
				"the restoring of the guarded part": withGuarded(guarded.base, cut(guarded.update)),
			},
		},
		{
			"the restoring of its guarded parts", []string{"the merging of the guarded parts", "the restoring of what they make"},
			restored(map[int64][]byte{2: guarded.update, 3: guarded.later}), steps{
				"the merging of the guarded parts": restored(map[int64][]byte{2: cut(guarded.update), 3: guarded.later}),
				"the restoring of what they make":  restored(map[int64][]byte{2: cut(guarded.update)}),
			},
		},
		{
			"the merge of its deleted items",
			[]string{"the reading of the state", "the merging of the deleted items", "the decoding of the merged state", "the reading of the merged state"},
			mergedInto(nil), steps{"the reading of the merged state": mergedInto(outsideSchema)},
		},
	} {
		whole := &askedContext{Context: context.Background()}
		if err := read.run(whole); err != nil || whole.asked != len(read.steps) {
			t.Errorf("%s asked %d times whether its read had ended, and answered %v, want once before each of %q, and no error", read.name, whole.asked, err, read.steps)
		}
		for index, step := range read.steps {
			ended := &askedContext{Context: context.Background(), ends: index + 1}
			if err := read.run(ended); !errors.Is(err, context.DeadlineExceeded) || ended.asked != index+1 {
				t.Errorf("%s, in a read that ended before %s, answered %v after %d questions, want the end of the read at question %d", read.name, step, err, ended.asked, index+1)
			}
		}
		for step, run := range read.refusing {
			refused := &askedContext{Context: context.Background()}
			if err, want := run(refused), slices.Index(read.steps, step)+1; err == nil || refused.asked != want {
				t.Errorf("%s, where %s is refused, answered %v after %d questions, want the refusal after question %d, the one before that step", read.name, step, err, refused.asked, want)
			}
		}
	}
}
