package docs

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The document sites UNDRIVEN_SITES names have no browser in the load recipe. These rows
// call their production functions, keep the exact advisory key blocked for HeldWaitSpan,
// and require every sampled transaction of the waiter to stay below HeldWaitTransactionBound.
func TestUndrivenDocumentWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	t.Run("block-index", testHeldOwedDocumentIndex)
	t.Run("settlement", testHeldSettlementRoomStep)
	t.Run("room-writers/persistLastActor", testHeldLastActor)
	t.Run("room-writers/forgetCompactionCandidate", testHeldForgetCompaction)
	t.Run("room-writers/historyReplacedUnderLock", testHeldHistoryCheck)
	t.Run("room-writers/backfillBlockIDs", testHeldBlockIDs)
}

func testHeldOwedDocumentIndex(t *testing.T) {
	database, service := blockIndexService(t)
	id := createOwedDocument(t, database, service, "CORE-1", "", "waited-index", "# Notes\n\nA paragraph to index.\n", "")
	settle(t, database, id)
	type answer struct {
		indexed, liveAhead bool
		err                error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldOwner(store.IssueOwner("CORE-1"), store.OwnerHoldStatement), func() answer {
		indexed, liveAhead, err := service.indexOwedDocument(context.Background(), owedDocument{id: id, version: 1}, nil)
		return answer{indexed, liveAhead, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || !got.indexed || got.liveAhead {
		t.Fatalf("index owed document = %+v", got)
	}
	if version := blockIndexAt(t, database, id); version == nil || *version != 1 {
		t.Fatalf("block index version = %v, want 1", version)
	}
	var blocks int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from document_blocks where artifact_id = $1`, id).Scan(&blocks); err != nil || blocks == 0 {
		t.Fatalf("stored blocks = %d, %v, want the document's blocks", blocks, err)
	}
}

func testHeldSettlementRoomStep(t *testing.T) {
	database := storetest.Open(t)
	id := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, id, "First.\n")
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlocks(t, "The edit the held settlement saves.\n"))
	waitForLandedAppends(t, service, id)
	before := latestVersionNumber(t, service, id)
	state := service.lockState(id)
	generation := state.roomGeneration
	service.unlockState(id, state)
	key := store.RoomKey(id)
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key), func() settleOutcome {
		return service.settleRoomWithin(context.Background(), id, generation, false)
	})
	samples.RequireOutside(t, key.Session)
	if got.err != nil {
		t.Fatalf("settlement after its room hold: %v", got.err)
	}
	if after := latestVersionNumber(t, service, id); after <= before {
		t.Fatalf("latest version = %d, want above %d after settlement", after, before)
	}
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, id).Scan(&markdown); err != nil || markdown == "" {
		t.Fatalf("settled markdown = %q, %v", markdown, err)
	}
}

func testHeldLastActor(t *testing.T) {
	database := storetest.Open(t)
	id := createDocument(t, database, "First.\n")
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	service.recordActor(t, id, storedOrderBob)
	actor := model.Actor{Kind: "user", ID: "alice"}
	row, err := readSettlementRowFacts(context.Background(), database.Pool, id)
	if err != nil || !row.present {
		t.Fatalf("pending row = %+v, %v", row, err)
	}
	state := service.lockState(id)
	state.closed = true
	state.lastActor = &actor
	snapshot := closeSnapshot{lastActor: &actor, creditSeq: state.creditSeq.Load(), row: row}
	service.unlockState(id, state)
	key := store.RoomKey(id)
	type answer struct {
		written bool
		err     error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key), func() answer {
		written, err := service.persistLastActor(context.Background(), id, snapshot)
		return answer{written, err}
	})
	samples.RequireOutside(t, key.Session)
	if got.err != nil || !got.written {
		t.Fatalf("persist last actor = %+v", got)
	}
	owed, stored, err := readOwedSettlement(context.Background(), database.Pool, id)
	if err != nil || !owed || stored == nil || stored.ID != actor.ID {
		t.Fatalf("stored last actor = %+v, owed %t, %v", stored, owed, err)
	}
}

func testHeldForgetCompaction(t *testing.T) {
	database := storetest.Open(t)
	id := createDocument(t, database, "First.\n")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `insert into doc_compaction_owed (artifact_id) values ($1)`, id); err != nil {
		t.Fatal(err)
	}
	pool, err := database.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	key := store.RoomKey(id)
	type answer struct {
		forgotten bool
		err       error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key), func() answer {
		forgotten, err := forgetCompactionCandidate(ctx, pool, id)
		return answer{forgotten, err}
	})
	samples.RequireOutside(t, key.Session)
	if got.err != nil || !got.forgotten {
		t.Fatalf("forget compaction candidate = %+v", got)
	}
	var remains bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from doc_compaction_owed where artifact_id = $1)`, id).Scan(&remains); err != nil || remains {
		t.Fatalf("compaction candidate remains %t, %v", remains, err)
	}
}

func testHeldHistoryCheck(t *testing.T) {
	database := storetest.Open(t)
	id := createDocument(t, database, "First.\n")
	service, _ := newTestServiceInstance(t, database)
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, service, id)
	room := service.srv.GetDoc(id)
	if room == nil || service.cursorOf(room) == nil {
		t.Fatal("the history check has no live cursor to check")
	}
	key := store.RoomKey(id)
	type answer struct {
		replaced bool
		err      error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key), func() answer {
		replaced, err := service.historyReplacedUnderLock(context.Background(), id, room)
		return answer{replaced, err}
	})
	samples.RequireOutside(t, key.Session)
	if got.err != nil || got.replaced {
		t.Fatalf("history check = %+v, want the current stored history", got)
	}
	// This site reads only. A browser edit after its verdict must still reach persistence.
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlocks(t, "The checked room still writes.\n"))
	waitForLandedAppends(t, service, id)
	if service.srv.GetDoc(id) != room {
		t.Fatal("the history check closed the current room")
	}
}

func testHeldBlockIDs(t *testing.T) {
	service, id := storedOrderService(t)
	first := liveTree(t, service, id).Children[0].ID()
	if first == "" {
		t.Fatal("the first block has no id to repeat")
	}
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlockWithCraftedID(t, "A paragraph repeating an id.\n", first))
	waitForLandedAppends(t, service, id)
	var before int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, id).Scan(&before); err != nil {
		t.Fatal(err)
	}
	key := store.RoomKey(id)
	got, samples := storetest.HoldPastTries(t, service.store, 0, storetest.HeldKey(key), func() BlockIDBackfill {
		return service.backfillBlockIDs(context.Background(), id)
	})
	samples.RequireOutside(t, key.Session)
	if got.Err != nil || got.Stamped == 0 {
		t.Fatalf("block-id backfill = %+v, want a stored stamp", got)
	}
	var after int
	if err := service.store.Pool.QueryRow(context.Background(), `select count(*) from doc_updates where artifact_id = $1`, id).Scan(&after); err != nil || after <= before {
		t.Fatalf("stored history has %d rows, %v, want above %d after the stamp", after, err, before)
	}
	if checked := assertStoredOrder(t, service, id); checked.UpdatesChecked == 0 {
		t.Fatal("the stored-order check compared no updates")
	}
}
