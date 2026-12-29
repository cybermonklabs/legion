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

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

type roomStateWriter interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func writeRoomStateRowTx(ctx context.Context, q roomStateWriter, artifactID string, generation, head int64) error {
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

func writeRoomStateRow(t *testing.T, q roomStateWriter, artifactID string, generation, head int64) {
	t.Helper()
	if err := writeRoomStateRowTx(testwait.Context(t), q, artifactID, generation, head); err != nil {
		t.Fatalf("%v", err)
	}
}

func replacementRows(t *testing.T, V int64, newMarkdown string, extra ...[]byte) [][]byte {
	t.Helper()
	h := newProofHistory(t, 901)
	rows := make([][]byte, 0, V)
	rows = append(rows, h.write(newMarkdown))
	rows = append(rows, extra...)
	for int64(len(rows)) < V {
		padDoc := crdt.New(crdt.WithClientID(crdt.ClientID(910 + len(rows))))
		padMap := padDoc.GetMap("pad")
		padDoc.Transact(func(txn *crdt.Transaction) {
			padMap.Set(txn, fmt.Sprintf("k%d", len(rows)), true)
		})
		rows = append(rows, crdt.EncodeStateAsUpdateV1(padDoc, nil))
	}
	return rows
}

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

func replaceHistoryAtSameHead(t *testing.T, database *store.Store, artifactID string, newGen, V int64, newMarkdown string, extra ...[]byte) {
	t.Helper()
	rows := replacementRows(t, V, newMarkdown, extra...)
	if err := writeReplacedHistory(testwait.Context(t), database, artifactID, newGen, rows); err != nil {
		t.Fatalf("replace the stored history of %s at generation %d: %v", artifactID, newGen, err)
	}
}

func requireSocketEndedAndReloadsNewHistory(t *testing.T, pair processPair, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	requireSocketEndedAndReloads(t, pair.taskA, pair.serverA.URL, pair.artifactID, alice, what, wantMarkdown, oldMarkdown)
}

func requireSocketEndedAndReloads(t *testing.T, service *Service, serverURL, artifactID string, alice *docstest.Peer, what, wantMarkdown, oldMarkdown string) {
	t.Helper()
	awaitCatchUpLane(t, service)
	requireEnds(t, alice, fmt.Sprintf(
		"%s: alice's browser socket stayed open after its history was replaced (old room still resident)", what))
	reconnected := connectPeer(t, serverURL, artifactID, "alice")
	if err := reconnected.WaitForText(peerMarkdown, wantMarkdown, roomWait(t)); err != nil {
		t.Fatalf("%s: reconnected browser did not load new history %q (got %q): %v",
			what, wantMarkdown, peerMarkdown(reconnected), err)
	}
	if got := peerMarkdown(reconnected); strings.Contains(got, oldMarkdown) {
		t.Fatalf("%s: reconnected browser still holds old branch text %q in %q", what, oldMarkdown, got)
	}
}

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

const (
	replacedText          = "Old branch text.\n"
	replacementText       = "New generation history.\n"
	replacedGeneration    = int64(1)
	replacementGeneration = int64(2)
)

func newRoomOfReplacedHistory(t *testing.T, extraOnReplace ...[]byte) (processPair, *docstest.Peer, catchUpNotes, int64) {
	t.Helper()
	pair := newSeededProcessPair(t, replacedText)
	pair.taskA.settle = time.Hour
	pair.taskB.settle = time.Hour

	if _, err := joinedApplyOps(pair.taskA, pair.artifactID, []model.EditOp{
		{Op: "insert", After: "end", Markdown: "Old second line.\n"},
	}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatalf("seed second update: %v", err)
	}
	V := storedHead(t, pair.database, pair.artifactID)
	writeRoomStateRow(t, pair.database.Pool, pair.artifactID, replacedGeneration, V)

	alice := pair.openReader(t, pair.serverA, "alice")
	setRoomFaults(t, pair.taskA, roombus.FaultSettings{RereadOff: true})
	notes := runCatchUps(t, pair.taskA)
	replaceHistoryAtSameHead(t, pair.database, pair.artifactID, replacementGeneration, V, replacementText, extraOnReplace...)
	return pair, alice, notes, V
}

func TestEveryLockedDecisionReadsTheRoomsGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	aliceActor := model.Actor{Kind: "user", ID: "alice"}

	t.Run("room batch", func(t *testing.T) {
		pair, alice, _, V := newRoomOfReplacedHistory(t)
		typeOver(t, alice, "Old branch text.", "Typed on stale room.")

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
				replacedGeneration, replacementGeneration, storedHead(t, pair.database, pair.artifactID))
		}
		if head := storedHead(t, pair.database, pair.artifactID); head != V {
			t.Fatalf("room batch on stale generation advanced head to %d, want %d", head, V)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "room batch", replacementText, "Old branch")
	})

	t.Run("joined flush", func(t *testing.T) {
		pair, alice, _, V := newRoomOfReplacedHistory(t)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		cursor := pair.taskA.cursorOf(live)
		if cursor == nil {
			t.Fatal("resident room has no cursor")
		}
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
			t.Fatalf("joined flush on stale generation (%d vs %d) = %v, want ErrRoomBehindHead", replacedGeneration, replacementGeneration, flushErr)
		}
		if head := storedHead(t, pair.database, pair.artifactID); head != V {
			t.Fatalf("joined flush moved head to %d, want %d", head, V)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "joined flush", replacementText, "Old branch")
	})

	t.Run("settlement repair", func(t *testing.T) {
		pair, alice, _, V := newRoomOfReplacedHistory(t)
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
			t.Fatalf("settlement repair on stale generation (%d vs %d) = %v, want ErrRoomBehindHead", replacedGeneration, replacementGeneration, repairErr)
		}
		if head := storedHead(t, pair.database, pair.artifactID); head != V {
			t.Fatalf("settlement repair moved head to %d, want %d", head, V)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "settlement repair", replacementText, "Old branch")
	})

	t.Run("live write", func(t *testing.T) {
		pair, alice, _, _ := newRoomOfReplacedHistory(t)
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
		pair, alice, _, _ := newRoomOfReplacedHistory(t)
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
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "version capture", replacementText, "Old branch")
	})
}

func TestEveryReadUnderTheRoomsLockReadsItsGeneration(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)

	t.Run("settlement read", func(t *testing.T) {
		pair, alice, _, _ := newRoomOfReplacedHistory(t)
		state := pair.taskA.lockState(pair.artifactID)
		gen := state.roomGeneration
		pair.taskA.unlockState(pair.artifactID, state)

		outcome := pair.taskA.settleRoomWithin(ctx, pair.artifactID, gen, false)
		if outcome.next != settleReloaded {
			t.Fatalf("settlement read on stale generation (%d vs %d) outcome = %+v, want settleReloaded", replacedGeneration, replacementGeneration, outcome)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "settlement read", replacementText, "Old branch")
	})

	t.Run("historyReplacedUnderLock", func(t *testing.T) {
		pair, alice, notes, _ := newRoomOfReplacedHistory(t)
		live := pair.taskA.srv.GetDoc(pair.artifactID)
		replaced, err := pair.taskA.historyReplacedUnderLock(ctx, pair.artifactID, live)
		if err != nil {
			t.Fatalf("historyReplacedUnderLock: %v", err)
		}
		if !replaced {
			t.Fatalf("historyReplacedUnderLock = false for room at generation %d vs row at %d (same head), want true", replacedGeneration, replacementGeneration)
		}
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
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "historyReplacedUnderLock", replacementText, "Old branch")
	})

	t.Run("lostAtStoredHead", func(t *testing.T) {
		pair, alice, _, _ := newRoomOfReplacedHistory(t)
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
		lost, err := pair.taskA.lostAtStoredHead(ctx, rooms, &liveWrite{artifactID: pair.artifactID, generation: replacedGeneration, loss: check})
		if err != nil {
			t.Fatalf("lostAtStoredHead: %v", err)
		}
		if len(lost) == 0 {
			t.Fatalf("lostAtStoredHead returned no lost ops (trusted stale room at generation %d instead of reading replaced store at generation %d)", replacedGeneration, replacementGeneration)
		}
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "lostAtStoredHead", replacementText, "Old branch")
	})

	t.Run("headNotified with v at cursor and g+1", func(t *testing.T) {
		pair, alice, notes, V := newRoomOfReplacedHistory(t)
		drain(notes.decided)
		if _, err := pair.database.Pool.Exec(ctx,
			`select pg_notify('`+documentHeadChannel+
				`', json_build_object('r', $1::text, 'v', $2::bigint, 'p', 'other-process', 'g', $3::bigint)::text)`,
			pair.artifactID, V, replacementGeneration); err != nil {
			t.Fatalf("send the head notification: %v", err)
		}
		waitNote(t, notes.decided, pair.artifactID, "headNotified to decide {v:V, g:g+1}")
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "headNotified", replacementText, "Old branch")
	})

	t.Run("preload of an older generation at reused version V", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, replacedText)
		service, server := newTestServiceInstance(t, database)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, replacedText)
		V := storedHead(t, database, artifactID)
		writeRoomStateRow(t, database.Pool, artifactID, replacedGeneration, V)

		rows := replacementRows(t, V, replacementText)
		var once sync.Once
		var replaceFailed atomic.Pointer[error]
		service.afterSocketPreload = func(room string, _ *persistence.LoadResult) {
			if room != artifactID {
				return
			}
			once.Do(func() {
				if err := writeReplacedHistory(ctx, database, artifactID, replacementGeneration, rows); err != nil {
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
		if got != replacementText {
			t.Fatalf("cold socket took stale preload of generation %d at reused version %d: peer holds %q, want %q",
				replacedGeneration, V, got, replacementText)
		}
	})

	t.Run("parked append admitted on replaced history", func(t *testing.T) {
		other := crdt.New(crdt.WithClientID(941))
		otherText := other.GetText("t")
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 0, "base", nil) })
		otherBase := crdt.EncodeStateAsUpdateV1(other, nil)
		atBase := other.StateVector()
		other.Transact(func(txn *crdt.Transaction) { otherText.Insert(txn, 4, " tail", nil) })
		parkedOnly := crdt.EncodeStateAsUpdateV1(other, atBase)

		pair := newSeededProcessPair(t, replacedText)
		pair.taskA.settle = time.Hour
		pair.taskB.settle = time.Hour
		V := storedHead(t, pair.database, pair.artifactID)
		writeRoomStateRow(t, pair.database.Pool, pair.artifactID, replacedGeneration, V)
		alice := pair.openReader(t, pair.serverA, "alice")
		handler := newRoomSync(pair.taskA).handlers()[0]
		lane := newRoomSyncLane(handler)
		handler.attach(lane)
		laneCtx, cancelLane := context.WithCancel(context.Background())
		laneDone := make(chan struct{})
		go func() {
			defer close(laneDone)
			lane.run(poolguard.ForConcurrentWorker(laneCtx))
		}()
		testcleanup.Add(t, func() {
			cancelLane()
			testwait.Receive(t, "the isolated catch-up lane to stop", laneDone)
		})
		awaitCatchUpLane(t, pair.taskA)

		replaceHistoryAtSameHead(t, pair.database, pair.artifactID, replacementGeneration, V+1, replacementText, otherBase)
		headBefore := storedHead(t, pair.database, pair.artifactID)

		if err := alice.Write(ygsync.EncodeUpdate(parkedOnly)); err != nil {
			t.Fatalf("send parked-only update: %v", err)
		}
		testwait.Until(t, "parked append to be admitted and stored", func() (int64, bool) {
			h := storedHead(t, pair.database, pair.artifactID)
			return h, h > headBefore
		})
		awaitCatchUpLane(t, pair.taskA)
		requireSocketEndedAndReloadsNewHistory(t, pair, alice, "parked append admitted on replaced history", replacementText, "Old branch")
	})

	t.Run("RebuildTx after RebuildDocument first read", func(t *testing.T) {
		database := storetest.Open(t)
		artifactID := createDocument(t, database, replacedText)
		seedService := New(Deps{Store: database, Settle: time.Hour})
		seedServiceText(t, seedService, artifactID, replacedText)
		if err := seedService.Shutdown(ctx); err != nil {
			t.Fatalf("shutdown seed service: %v", err)
		}
		V := storedHead(t, database, artifactID)
		writeRoomStateRow(t, database.Pool, artifactID, replacedGeneration, V)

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
		setRoomFaults(t, service, roombus.FaultSettings{RereadOff: true})
		notes := runCatchUps(t, service)

		reached, resume := make(chan struct{}), make(chan struct{})
		releaseLoad := sync.OnceFunc(func() { close(resume) })
		testcleanup.Add(t, releaseLoad)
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

		var alice *docstest.Peer
		raceStore.between = func() {
			releaseLoad()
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
			replaceHistoryAtSameHead(t, database, artifactID, replacementGeneration, V, replacementText)
		}
		raceStore.armed.Store(true)

		_, _, rebuildErr := rebuildDocument(t, service, artifactID, nil)
		if raceStore.armed.Load() {
			t.Fatal("RebuildDocument never read the history between its read of the head and its rebuild, so nothing here is tested")
		}
		if !errors.Is(rebuildErr, ErrDocumentLive) {
			t.Fatalf("RebuildDocument across generation change (%d -> %d) at reused head %d = %v, want ErrDocumentLive",
				replacedGeneration, replacementGeneration, V, rebuildErr)
		}
		if got := storedMarkdown(t, database, artifactID); !strings.Contains(got, "New generation history.") {
			t.Fatalf("stored history after refused rebuild = %q, want replacement %q preserved", got, replacementText)
		}
		awaitCatchUpLane(t, service)
		if countNotes(notes.reads, artifactID) == 0 {
			t.Fatalf("RebuildDocument's refusal asked no catch-up of the room it left at generation %d beside the row's %d: %v",
				replacedGeneration, replacementGeneration, rebuildErr)
		}
		requireSocketEndedAndReloads(t, service, server.URL, artifactID, alice, "RebuildTx after RebuildDocument first read", replacementText, "Old branch")
	})
}
