package docs

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// writeRoomStateRowTx writes artifactID's doc_room_state row at (generation, head), not removed,
// through q - the store's pool, or a transaction of it - and answers its error, so a hook that
// runs on a goroutine of the service's own can record one instead of failing the test from there.
func writeRoomStateRowTx(ctx context.Context, q execer, artifactID string, generation, head int64) error {
	if _, err := q.Exec(ctx, `
		insert into doc_room_state (artifact_id, generation, head, removed, removed_at)
		values ($1, $2, $3, false, null)
		on conflict (artifact_id) do update
		set generation = excluded.generation, head = excluded.head, removed = false, removed_at = null
	`, artifactID, generation, head); err != nil {
		return fmt.Errorf("write doc_room_state (%d, %d) of %s: %w", generation, head, artifactID, err)
	}
	return nil
}

// writeRoomStateRow writes that row on the test's own goroutine, failing the test on its error.
func writeRoomStateRow(t *testing.T, q execer, artifactID string, generation, head int64) {
	t.Helper()
	if err := writeRoomStateRowTx(testwait.Context(t), q, artifactID, generation, head); err != nil {
		t.Fatalf("%v", err)
	}
}

// replacementRows is the history a replacement stores: V rows (1..V), the first folding to
// newMarkdown, then extra, then no-op metadata updates to make the count up. A test builds them
// on its own goroutine, since writing one fails the test.
func replacementRows(t *testing.T, V int64, newMarkdown string, extra ...[]byte) [][]byte {
	t.Helper()
	h := newProofHistory(t, 901)
	rows := make([][]byte, 0, V)
	rows = append(rows, h.write(newMarkdown))
	rows = append(rows, extra...)
	for int64(len(rows)) < V {
		// Additional no-op metadata updates so the replaced history has exactly V rows (1..V).
		padDoc := crdt.New(crdt.WithClientID(crdt.ClientID(910 + len(rows))))
		padMap := padDoc.GetMap("pad")
		padDoc.Transact(func(txn *crdt.Transaction) {
			padMap.Set(txn, fmt.Sprintf("k%d", len(rows)), true)
		})
		rows = append(rows, crdt.EncodeStateAsUpdateV1(padDoc, nil))
	}
	return rows
}

// writeReplacedHistory replaces artifactID's stored history with rows, versions 1..len(rows), and
// sets doc_room_state to (newGen, len(rows)) in one transaction that sends no NOTIFY. It answers
// its error rather than failing the test, for a caller on another goroutine.
func writeReplacedHistory(ctx context.Context, database *store.Store, artifactID string, newGen int64, rows [][]byte) error {
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin history replacement tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	for _, stmt := range []string{
		`delete from doc_checkpoints where artifact_id = $1`,
		`delete from doc_snapshots where artifact_id = $1`,
		`delete from doc_updates where artifact_id = $1`,
	} {
		if _, err := tx.Exec(ctx, stmt, artifactID); err != nil {
			return fmt.Errorf("clear stored history (%s): %w", stmt, err)
		}
	}
	for i, u := range rows {
		if _, err := tx.Exec(ctx, `
			insert into doc_updates (artifact_id, version, update, content_changed)
			values ($1, $2, $3, true)
		`, artifactID, int64(i+1), u); err != nil {
			return fmt.Errorf("insert replacement doc_updates row %d: %w", i+1, err)
		}
	}
	if err := writeRoomStateRowTx(ctx, tx, artifactID, newGen, int64(len(rows))); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit history replacement: %w", err)
	}
	return nil
}

// replaceHistoryAtSameHead replaces artifactID's stored history in SQL with V rows (1..V) folding
// to newMarkdown and sets doc_room_state to (newGen, V) with no NOTIFY, so the stored bounds
// (min=1, max=V) stay identical to the room's old history and only the generation distinguishes
// them.
func replaceHistoryAtSameHead(t *testing.T, database *store.Store, artifactID string, newGen, V int64, newMarkdown string, extra ...[]byte) {
	t.Helper()
	rows := replacementRows(t, V, newMarkdown, extra...)
	if err := writeReplacedHistory(testwait.Context(t), database, artifactID, newGen, rows); err != nil {
		t.Fatalf("replace the stored history of %s at generation %d: %v", artifactID, newGen, err)
	}
}

// requireSocketEndedAndReloadsNewHistory asserts a replaced room's outcome after a decision ran on
// the pair's process A (requireSocketEndedAndReloads).
func requireSocketEndedAndReloadsNewHistory(t *testing.T, pair processPair, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	requireSocketEndedAndReloads(t, pair.taskA, pair.serverA.URL, pair.artifactID, alice, what, wantMarkdown, oldMarkdown)
}

// requireSocketEndedAndReloads asserts a replaced room's outcome after a decision ran: the peer's
// socket on service's first instance ends (after any catch-up queued on its lane finishes), and a
// new socket connecting to service at serverURL loads wantMarkdown (not oldMarkdown).
func requireSocketEndedAndReloads(t *testing.T, service *Service, serverURL, artifactID string, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	// Flush the catch-up lane so any request queued by the decision has executed. The eviction
	// that request leaves can still be on its way once the lane is empty - the close frame of a
	// room evicted asynchronously (a room batch, storeParked) among it - so this waits for the
	// socket to end rather than reading it once.
	awaitCatchUpLane(t, service)
	requireEnds(t, alice, fmt.Sprintf(
		"%s: alice's browser socket stayed open after history generation rose (old room still resident)", what))
	reconnected := connectPeer(t, serverURL, artifactID, "alice")
	if err := reconnected.WaitForText(peerMarkdown, wantMarkdown, roomWait(t)); err != nil {
		t.Fatalf("%s: reconnected browser did not load new history %q (got %q): %v",
			what, wantMarkdown, peerMarkdown(reconnected), err)
	}
	if got := peerMarkdown(reconnected); strings.Contains(got, oldMarkdown) {
		t.Fatalf("%s: reconnected browser still holds old branch text %q in %q", what, oldMarkdown, got)
	}
}

// rebuildRaceStore wraps a VersionedStore so that, once armed, the next LoadRoom call for room -
// RebuildDocument's, which it makes right after reading the document's head and generation and
// before RebuildTx takes the document's lock - runs between and returns ErrDocumentUnloadable.
// Every other read goes straight through, the room's own load among them. Wrapping the store
// through Deps.Persistence is what intercepts that read without a production test hook; Load
// answers through the same hook.
type rebuildRaceStore struct {
	VersionedStore
	room    string
	armed   atomic.Bool
	between func()
}

func (s *rebuildRaceStore) LoadRoom(ctx context.Context, room string) (StoredLoad, error) {
	if room == s.room && s.armed.CompareAndSwap(true, false) {
		s.between()
		return StoredLoad{}, fmt.Errorf("%w: injected unloadable history for rebuild race test", ErrDocumentUnloadable)
	}
	return s.VersionedStore.LoadRoom(ctx, room)
}

func (s *rebuildRaceStore) Load(ctx context.Context, room string) (persistence.LoadResult, error) {
	loaded, err := s.LoadRoom(ctx, room)
	if err != nil {
		return persistence.LoadResult{}, err
	}
	return loaded.loadResult(), nil
}

// TestEveryLockedDecisionReadsTheRoomsGeneration:
// process A holds a resident room at (g, V) with a browser peer and room sync running after its
// first sweep. Each subtest replaces the stored history in SQL leaving doc_room_state at (g+1, V)
// and doc_updates at 1..V with no notification, then drives one locked decision and asserts its
// verdict and its outcome (A's peer socket ends and a new socket loads the new history).
func TestEveryLockedDecisionReadsTheRoomsGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	aliceActor := model.Actor{Kind: "user", ID: "alice"}

	const (
		oldText = "Old branch text.\n"
		newText = "New generation history.\n"
		genOld  = int64(1)
		genNew  = int64(2)
	)

	// setupResident builds a processPair with A's room resident at (genOld, V) holding oldText,
	// alice connected as a browser peer, and A's room sync running after its first sweep, then
	// replaces the stored history in SQL to (genNew, V) holding newText with no notification.
	setupResident := func(t *testing.T, extraOnReplace ...[]byte) (processPair, *docstest.Peer, catchUpNotes, int64) {
		t.Helper()
		pair := newSeededProcessPair(t, oldText)
		pair.taskA.settle = time.Hour
		pair.taskB.settle = time.Hour

		// Append a second update so V=2 (and set doc_room_state to (genOld, V) before A loads).
		if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
			{Op: "insert", After: "end", Markdown: "Old second line.\n"},
		}, aliceActor, nil); err != nil {
			t.Fatalf("seed second update: %v", err)
		}
		V := storedHead(t, pair.database, pair.artifactID)
		writeRoomStateRow(t, pair.database.Pool, pair.artifactID, genOld, V)

		alice := pair.openReader(t, pair.serverA, "alice")
		notes := runCatchUps(t, pair.taskA)
		replaceHistoryAtSameHead(t, pair.database, pair.artifactID, genNew, V, newText, extraOnReplace...)
		return pair, alice, notes, V
	}

	t.Run("room batch", func(t *testing.T) {
		pair, alice, _, V := setupResident(t)
		typeOver(t, alice, "Old branch text.", "Typed on stale room.")

		// Wait until either the room batch is refused and ends alice's socket (expected) or the
		// stale room batch commits past V (base commit, where generation is ignored).
		ended := false
		testwait.Until(t, "room batch to be refused or commit", func() (string, bool) {
			select {
			case <-alice.Ended:
				ended = true
				return "ended", true
			default:
			}
			if storedHead(t, pair.database, pair.artifactID) > V {
				return "committed past V", true
			}
			return "waiting", false
		})
		if !ended {
			t.Fatalf("room batch on stale generation (%d vs %d): batch committed at head %d instead of being refused",
				genOld, genNew, storedHead(t, pair.database, pair.artifactID))
		}
		if head := storedHead(t, pair.database, pair.artifactID); head != V {
			t.Fatalf("room batch on stale generation advanced head to %d, want %d", head, V)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "room batch", newText, "Old branch")
	})

	t.Run("joined flush", func(t *testing.T) {
		pair, alice, _, V := setupResident(t)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		cursor := pair.taskA.cursorOf(live)
		if cursor == nil {
			t.Fatal("resident room has no cursor")
		}
		// Queue an unstored browser class on A's room instance without waking appendRoomTx so
		// only the joined flush path runs against the gate.
		_, delta := peerEdit(t, live, appendBlocks(t, "Queued for joined flush.\n"))
		state := pair.taskA.lockState(pair.artifactID)
		nextSeq := uint64(1)
		for _, c := range state.updateClasses {
			if c.seq >= nextSeq {
				nextSeq = c.seq + 1
			}
		}
		state.updateClasses = append(state.updateClasses, &queuedClass{
			cursor:         cursor,
			seq:            nextSeq,
			durable:        true,
			contentChanged: true,
			update:         delta,
			observed:       time.Now(),
		})
		pair.taskA.unlockState(pair.artifactID, state)

		tx, err := pair.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin joined flush tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := lockDocumentRoom(ctx, tx, pair.artifactID); err != nil {
			t.Fatalf("lock document room: %v", err)
		}
		joined, ledger := pair.taskA.Join(ctx, tx)
		defer ledger.Discard()
		flushErr := ledger.flushThrough(joined, tx, pair.artifactID, roomPoint{cursor: cursor, seq: math.MaxUint64})
		_ = tx.Rollback(ctx)

		if !errors.Is(flushErr, ErrRoomBehindHead) {
			t.Fatalf("joined flush on stale generation (%d vs %d) = %v, want ErrRoomBehindHead", genOld, genNew, flushErr)
		}
		if head := storedHead(t, pair.database, pair.artifactID); head != V {
			t.Fatalf("joined flush moved head to %d, want %d", head, V)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "joined flush", newText, "Old branch")
	})

	t.Run("settlement repair", func(t *testing.T) {
		pair, alice, _, V := setupResident(t)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		cursor := pair.taskA.cursorOf(live)
		if cursor == nil {
			t.Fatal("resident room has no cursor")
		}
		slot, repairUpdate, err := pair.taskA.applySuppressed(ctx, pair.artifactID, live, func(doc *crdt.Doc, origin any) error {
			marks := doc.GetMap("marks")
			doc.Transact(func(txn *crdt.Transaction) {
				marks.Set(txn, "repair-mark", map[string]any{"kind": "comment"})
			}, origin)
			return nil
		})
		if err != nil {
			t.Fatalf("applySuppressed repair: %v", err)
		}
		defer pair.taskA.finishSuppressedPersistence(slot, repairUpdate)

		tx, err := pair.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin settlement repair tx: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		if err := lockDocumentRoom(ctx, tx, pair.artifactID); err != nil {
			t.Fatalf("lock document room: %v", err)
		}
		joined, ledger := pair.taskA.Join(ctx, tx)
		defer ledger.Discard()
		repairCtx := withRoomCursor(joined, cursor)
		repairErr := ledger.storeRepair(repairCtx, tx, pair.artifactID, cursor, repairUpdate)
		_ = tx.Rollback(ctx)

		if !errors.Is(repairErr, ErrRoomBehindHead) {
			t.Fatalf("settlement repair on stale generation (%d vs %d) = %v, want ErrRoomBehindHead", genOld, genNew, repairErr)
		}
		if head := storedHead(t, pair.database, pair.artifactID); head != V {
			t.Fatalf("settlement repair moved head to %d, want %d", head, V)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "settlement repair", newText, "Old branch")
	})

	t.Run("live write", func(t *testing.T) {
		pair, alice, _, _ := setupResident(t)
		const added = "Appended onto new generation.\n"
		if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
			{Op: "insert", After: "end", Markdown: added},
		}, aliceActor, nil); err != nil {
			t.Fatalf("live write on stale room: %v", err)
		}
		stored := storedMarkdown(t, pair.database, pair.artifactID)
		if !strings.Contains(stored, "New generation history.") || !strings.Contains(stored, "Appended onto new generation.") || strings.Contains(stored, "Old branch") {
			t.Fatalf("live write stored %q, want write landed on new history without old branch", stored)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "live write", stored, "Old branch")
	})

	t.Run("version capture", func(t *testing.T) {
		pair, alice, _, _ := setupResident(t)
		var res VersionResult
		if err := joinedWrite(pair.taskA, func(ctx context.Context) (err error) {
			res, err = pair.taskA.NamedVersion(ctx, pair.artifactID, "capture on replaced generation", aliceActor)
			return err
		}); err != nil {
			t.Fatalf("NamedVersion: %v", err)
		}
		if !res.Wrote {
			t.Fatal("NamedVersion did not write a version")
		}
		captured, _ := latestVersionOf(t, pair.database, pair.artifactID)
		if !strings.Contains(captured, "New generation history.") || strings.Contains(captured, "Old branch") {
			t.Fatalf("version capture saved %q, want stored new history instead of stale room", captured)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "version capture", newText, "Old branch")
	})

	t.Run("settlement read", func(t *testing.T) {
		pair, alice, _, _ := setupResident(t)
		state := pair.taskA.lockState(pair.artifactID)
		gen := state.roomGeneration
		pair.taskA.unlockState(pair.artifactID, state)

		outcome := pair.taskA.settleRoomWithin(ctx, pair.artifactID, gen, false)
		if outcome.next != settleReloaded {
			t.Fatalf("settlement read on stale generation (%d vs %d) outcome = %+v, want settleReloaded", genOld, genNew, outcome)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "settlement read", newText, "Old branch")
	})

	t.Run("historyReplacedUnderLock", func(t *testing.T) {
		pair, alice, notes, _ := setupResident(t)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		replaced, err := pair.taskA.historyReplacedUnderLock(ctx, pair.artifactID, live)
		if err != nil {
			t.Fatalf("historyReplacedUnderLock: %v", err)
		}
		if !replaced {
			t.Fatalf("historyReplacedUnderLock = false for room at generation %d vs row at %d (same head), want true", genOld, genNew)
		}
		// The follower's own path reaches the confirmation: a bare change notification, which the
		// build before sends for each write and which carries no generation, asks A's catch-up
		// (changed); the catch-up reads the higher generation and closes the room only once
		// historyReplacedUnderLock confirms it under the document's lock (closeReplaced).
		drain(notes.decided)
		drain(notes.reads)
		if _, err := pair.database.Pool.Exec(ctx, `select pg_notify('`+documentChangedChannel+`', $1)`, pair.artifactID); err != nil {
			t.Fatalf("send the bare change notification: %v", err)
		}
		waitNote(t, notes.decided, pair.artifactID, "the bare change notification to be decided")
		awaitCatchUpLane(t, pair.taskA)
		if countNotes(notes.reads, pair.artifactID) == 0 {
			t.Fatal("historyReplacedUnderLock: the bare change notification asked no catch-up of the room")
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "historyReplacedUnderLock", newText, "Old branch")
	})

	t.Run("lostAtStoredHead", func(t *testing.T) {
		pair, alice, _, _ := setupResident(t)
		runCatchUps(t, pair.taskB)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		var check *lossCheck
		for clientID := range live.StateVector() {
			authored, err := pmdoc.AuthoredTextRuns(live.GetXmlFragment(fragmentName), clientID, 0, nil)
			if err != nil {
				t.Fatalf("read authored runs on A's live room: %v", err)
			}
			for blockID, runs := range authored {
				if len(runs) > 0 {
					check = newLossCheck(clientID, 0, []map[string]struct{}{{blockID: {}}}, pmdoc.AuthoredText{blockID: runs})
					break
				}
			}
			if check != nil {
				break
			}
		}
		if check == nil {
			t.Fatal("A's live room had no authored text runs to construct lossCheck")
		}
		if staleLost, err := check.lost(live); err != nil || len(staleLost) != 0 {
			t.Fatalf("lossCheck on A's stale room itself = (%v, %v), want empty", staleLost, err)
		}
		rooms, err := pair.database.Pool.Rooms()
		if err != nil {
			t.Fatalf("open rooms pool: %v", err)
		}
		lost, err := pair.taskA.lostAtStoredHead(ctx, rooms, &liveWrite{artifactID: pair.artifactID, loss: check}, true)
		if err != nil {
			t.Fatalf("lostAtStoredHead: %v", err)
		}
		if len(lost) == 0 {
			t.Fatalf("lostAtStoredHead returned no lost ops (trusted stale room at generation %d instead of reading replaced store at generation %d)", genOld, genNew)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "lostAtStoredHead", newText, "Old branch")
	})

	t.Run("headNotified with v at cursor and g+1", func(t *testing.T) {
		pair, alice, notes, V := setupResident(t)
		drain(notes.decided)
		if _, err := pair.database.Pool.Exec(ctx,
			`select pg_notify('`+documentHeadChannel+
				`', json_build_object('r', $1::text, 'v', $2::bigint, 'p', 'other-process', 'g', $3::bigint)::text)`,
			pair.artifactID, V, genNew); err != nil {
			t.Fatalf("send the head notification: %v", err)
		}
		waitNote(t, notes.decided, pair.artifactID, "headNotified to decide {v:V, g:g+1}")
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "headNotified", newText, "Old branch")
	})

	t.Run("preload of an older generation at reused version V", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, oldText)
		service, server := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, oldText)
		V := storedHead(t, database, artifactID)
		writeRoomStateRow(t, database.Pool, artifactID, genOld, V)

		// After the cold socket's admission offers its preload of (genOld, V) holding oldText,
		// replace the stored history in SQL to (genNew, V) holding newText before LoadDoc calls
		// takePreload. takePreload must refuse the older-generation preload and load newText.
		// The admission goroutine runs this hook, where t.Fatalf would end that goroutine rather
		// than fail the test: the rows are built here, and the hook records what the replacement
		// answered for the test to fail on below.
		rows := replacementRows(t, V, newText)
		var once sync.Once
		var replaceFailed atomic.Pointer[error]
		service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
			if room != artifactID {
				return
			}
			once.Do(func() {
				if err := writeReplacedHistory(ctx, database, artifactID, genNew, rows); err != nil {
					replaceFailed.Store(&err)
				}
			})
		}

		peer := connectPeer(t, server.URL, artifactID, "alice")
		got := testwait.Until(t, "cold socket to sync initial document text", func() (string, bool) {
			text := peerMarkdown(peer)
			return text, text != ""
		})
		if failed := replaceFailed.Load(); failed != nil {
			t.Fatalf("replace the history behind the cold socket's preload: %v", *failed)
		}
		if got != newText {
			t.Fatalf("cold socket took stale preload of generation %d at reused version %d: peer holds %q, want %q",
				genOld, V, got, newText)
		}
	})

	t.Run("parked append admitted on replaced history", func(t *testing.T) {
		// Build an independent client whose base update will sit in the replaced history while
		// A's room lacks it, so A's peer sends a parked-only update (no regular room flush) that
		// storedHistoryHolds admits against the replaced history (latest > through).
		other := crdt.New(crdt.WithClientID(941))
		otherText := other.GetText("t")
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
		otherBase := crdt.EncodeStateAsUpdateV1(other, nil)
		atBase := other.StateVector()
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " tail", nil) })
		parkedOnly := crdt.EncodeStateAsUpdateV1(other, atBase)

		pair := newSeededProcessPair(t, oldText)
		pair.taskA.settle = time.Hour
		pair.taskB.settle = time.Hour
		V := storedHead(t, pair.database, pair.artifactID)
		writeRoomStateRow(t, pair.database.Pool, pair.artifactID, genOld, V)
		alice := pair.openReader(t, pair.serverA, "alice")
		_ = runCatchUps(t, pair.taskA)

		// Replace history to (genNew, V+1) holding newText AND otherBase (latest > through so
		// gateAppend runs storedHistoryHolds, which returns true and admits the parked bytes with
		// replaced=true; no notification is sent and no regular flush runs).
		replaceHistoryAtSameHead(t, pair.database, pair.artifactID, genNew, V+1, newText, otherBase)
		headBefore := storedHead(t, pair.database, pair.artifactID)

		if err := alice.Write(ygsync.EncodeUpdate(parkedOnly)); err != nil {
			t.Fatalf("send parked-only update: %v", err)
		}
		// Wait for AppendParkedUpdate to land the parked bytes at headBefore+1.
		testwait.Until(t, "parked append to be admitted and stored", func() (int64, bool) {
			h := storedHead(t, pair.database, pair.artifactID)
			return h, h > headBefore
		})
		// Give storeParked a chance to finish closing the room if it ran closeRoomOnReplacedHistory.
		awaitCatchUpLane(t, pair.taskA)
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "parked append admitted on replaced history", newText, "Old branch")
	})

	t.Run("RebuildTx after RebuildDocument first read", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, oldText)
		seedService := New(Deps{Store: database, Settle: time.Hour})
		seedServiceText(t, seedService, artifactID, oldText)
		if err := seedService.Shutdown(ctx); err != nil {
			t.Fatalf("shutdown seed service: %v", err)
		}
		V := storedHead(t, database, artifactID)
		writeRoomStateRow(t, database.Pool, artifactID, genOld, V)

		raceStore := &rebuildRaceStore{VersionedStore: NewPgVersioned(database), room: artifactID}
		deps := testServiceDeps(database)
		deps.Persistence, deps.Settle = raceStore, time.Hour
		service := New(deps)
		testcleanup.Add(t, func() {
			if err := docstest.Shutdown(t, context.Background(), service); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		})
		server := newTestServer(t, service)
		notes := runCatchUps(t, service)

		// RebuildDocument refuses a room resident in its process before it reads anything, so the
		// room here is one whose load passed the rebuild's refusal of loads (refuseIfRebuilding)
		// and is held before ygo publishes it: the rebuild finds no room resident, and the room
		// is resident by the time RebuildTx refuses.
		reached, resume := make(chan struct{}), make(chan struct{})
		var held atomic.Bool
		service.afterLoadDeletesVerified = func(room string) {
			if room == artifactID && held.CompareAndSwap(false, true) {
				close(reached)
				<-resume
			}
		}
		loaded := make(chan error, 1)
		go func() { loaded <- service.warmLiveDocument(context.Background(), artifactID) }()
		testwait.Receive(t, "the room's load to pass the rebuild's refusal of loads and be held", reached)

		// Inside RebuildDocument's load, once it has read the head and the generation it judges:
		// the held load publishes the room at (genOld, V) holding oldText, alice's browser joins
		// it, the catch-up the room's start scheduled reads the history the room loaded, and
		// only then is the history replaced at that same head at genNew, with no notification.
		var alice *docstest.Peer
		raceStore.between = func() {
			close(resume)
			if err := testwait.Receive(t, "the held load to publish its room", loaded); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			alice = connectPeer(t, server.URL, artifactID, "alice")
			if err := alice.WaitForText(peerMarkdown, storedMarkdown(t, database, artifactID), roomWait(t)); err != nil {
				t.Fatalf("alice's browser never received the room's document: %v", err)
			}
			waitNote(t, notes.reads, artifactID, "the catch-up the room's start scheduled")
			awaitCatchUpLane(t, service)
			drain(notes.reads)
			replaceHistoryAtSameHead(t, database, artifactID, genNew, V, newText)
		}
		raceStore.armed.Store(true)

		_, _, rebuildErr := rebuildDocument(t, service, artifactID, nil)
		if raceStore.armed.Load() {
			t.Fatal("RebuildDocument never read the history between its read of the head and its rebuild, so nothing here is tested")
		}
		if !errors.Is(rebuildErr, ErrDocumentLive) {
			t.Fatalf("RebuildDocument across generation change (%d -> %d) at reused head %d = %v, want ErrDocumentLive",
				genOld, genNew, V, rebuildErr)
		}
		if got := storedMarkdown(t, database, artifactID); !strings.Contains(got, "New generation history.") {
			t.Fatalf("stored history after refused rebuild = %q, want replacement %q preserved", got, newText)
		}
		awaitCatchUpLane(t, service)
		if countNotes(notes.reads, artifactID) == 0 {
			t.Fatalf("RebuildDocument's refusal asked no catch-up of the room it left at generation %d beside the row's %d: %v",
				genOld, genNew, rebuildErr)
		}
		requireSocketEndedAndReloads(t, service, server.URL, artifactID, alice, "RebuildTx after RebuildDocument first read", newText, "Old branch")
	})
}
