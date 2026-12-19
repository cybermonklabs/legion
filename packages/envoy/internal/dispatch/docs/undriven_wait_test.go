package docs

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The document sites UNDRIVEN_SITES names have no browser in the load recipe. These rows
// call their production functions, keep the exact advisory key blocked for HeldWaitSpan,
// and require every sampled transaction of the waiter to stay below HeldWaitTransactionBound.
func TestUndrivenDocumentWaitsStayOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	for _, protocol := range heldOwnerProtocols {
		t.Run("block-index/"+protocol.name, func(t *testing.T) {
			requireHeldDocumentRunOutside(t, protocol, storetest.HeldWaitSpan, readyHeldOwedDocumentIndex)
		})
	}
	t.Run("settlement", testHeldSettlementRoomStep)
	t.Run("room-writers/persistLastActor", testHeldLastActor)
	t.Run("room-writers/forgetCompactionCandidate", testHeldForgetCompaction)
	t.Run("room-writers/historyReplacedUnderLock", testHeldHistoryCheck)
	t.Run("room-writers/backfillBlockIDs", testHeldBlockIDs)
	t.Run("room-writers/RefuseGuarded", testHeldGuardedRefusal)
	t.Run("room-writers/moveLandedGuards", testHeldGuardMove)
}

// readyHeldOwedDocumentIndex is a settled document of CORE-1 owed its block index, and the index of
// it (indexOwedDocument), which takes CORE-1's owner first.
func readyHeldOwedDocumentIndex(t *testing.T) heldDocumentRun {
	t.Helper()
	database, service := blockIndexService(t)
	id := createOwedDocument(t, database, service, "CORE-1", "", "waited-index", "# Notes\n\nA paragraph to index.\n", "")
	settle(t, database, id)
	return heldDocumentRun{
		database: database,
		owner:    store.IssueOwner("CORE-1"),
		run: func(ctx context.Context) error {
			indexed, liveAhead, err := service.indexOwedDocument(ctx, owedDocument{id: id, version: 1}, nil)
			if err == nil && (!indexed || liveAhead) {
				err = fmt.Errorf("index owed document = indexed %t, live ahead %t; want indexed", indexed, liveAhead)
			}
			return err
		},
		wrote: func(t *testing.T) bool {
			t.Helper()
			var blocks int
			if err := database.Pool.QueryRow(context.Background(), `select count(*) from document_blocks where artifact_id = $1`, id).Scan(&blocks); err != nil {
				t.Fatalf("count the stored blocks: %v", err)
			}
			version := blockIndexAt(t, database, id)
			return version != nil && *version == 1 && blocks > 0
		},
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
	// This site reads only: its witness is its SELECT of doc_updates under the room's key, in another
	// virtualtransaction than its waits, and no write of its own (storetest.HeldWaitLock.ReadingOnly).
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key).ReadingOnly("docs.historyReplacedUnderLock"), func() answer {
		replaced, err := service.historyReplacedUnderLock(context.Background(), id, room)
		return answer{replaced, err}
	})
	samples.RequireOutside(t, key.Session)
	if read := samples.Transactions; read == nil || !strings.Contains(read.ReadQuery, "from doc_updates where artifact_id") {
		t.Fatalf("the history check's read witness = %+v, want its SELECT of the document's stored bounds", read)
	}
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

// testHeldGuardedRefusal holds the room's key while a refusal of a stored guarded part
// (RefuseGuarded) waits for it: the refusal waits on the key's session hold, in tries, before it
// opens its write transaction, and once the key is free it records the client and takes the
// refused suffix out of every stored row.
func testHeldGuardedRefusal(t *testing.T) {
	database, p, room, f := storeGuardedHistory(t, true, true)
	key := store.RoomKey(room)
	type answer struct {
		won []crdt.ID
		err error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key), func() answer {
		won, err := p.RefuseGuarded(context.Background(), room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership"))
		return answer{won, err}
	})
	samples.RequireOutside(t, key.Session)
	if got.err != nil || len(got.won) != 1 {
		t.Fatalf("refusal after its room hold = %+v, want the one client refused", got)
	}
	for _, row := range storedRows(t, database, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
}

// testHeldGuardMove holds the room's key while a landing's move (moveLandedGuards) waits for it:
// its batch waits on the key's session hold, in tries, before it opens its transaction, and once
// the key is free it takes the landed part out of the row that guarded it and drops its marker.
func testHeldGuardMove(t *testing.T) {
	database, p, room, f := storeGuardedHistory(t, false, true)
	landing := storeLanding(t, p, room, f.update)
	key := store.RoomKey(room)
	moved, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key), func() error {
		return p.moveLandedGuards(context.Background(), room, landing)
	})
	samples.RequireOutside(t, key.Session)
	if moved != nil {
		t.Fatalf("the move after its room hold: %v", moved)
	}
	if markers := guardedMarkerCount(t, database, room); markers != 0 {
		t.Fatalf("%d markers stand once the move has run", markers)
	}
	requireGuardedClient(t, storedRows(t, database, room)[1].update, f.client, f.clock, false)
}

// TestThePassesWaitForTheirDocumentOwnerOutsideTheirTransactions holds the owner a background
// pass of the serving process takes first - the edit notice sweep's (sendEditNotice), the
// reference excerpt reconciliation's record (recordReconciledExcerpts) and the decisions step's
// restore of an issue (restoreIssue) - in another session
// for HeldWaitSpan once the pass's backend queues behind it. Each pass waits on the hold's
// statement with no transaction older than HeldWaitTransactionBound, and once the lock is given
// back writes what it writes.
func TestThePassesWaitForTheirDocumentOwnerOutsideTheirTransactions(t *testing.T) {
	// Not parallel: every row checks the 2.25 s HeldWaitTransactionBound over a 5.5 s hold.
	t.Run("edit-notices/sendEditNotice", testHeldEditNotice)
	t.Run("reference-excerpts/recordReconciledExcerpts", testHeldExcerptRecord)
	for _, protocol := range heldOwnerProtocols {
		t.Run("decisions-step/restoreIssue/"+protocol.name, func(t *testing.T) {
			requireHeldDocumentRunOutside(t, protocol, storetest.HeldWaitSpan, readyHeldIssueRestore)
		})
	}
}

func testHeldEditNotice(t *testing.T) {
	service, _ := newTestService(t)
	document := createProjectDocument(t, service.store, "First.")
	addPersonsVersion(t, service.store, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	type answer struct {
		sent int
		err  error
	}
	got, samples := storetest.HoldPastTries(t, service.store, 0, storetest.HeldOwner(store.ArtifactOwner(document), store.OwnerHoldStatement), func() answer {
		sent, err := service.sendDueEditNotices(context.Background())
		return answer{sent, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || got.sent != 1 {
		t.Fatalf("edit notice sweep after the hold = %+v, want one notice sent", got)
	}
	if edits := humanEdits(t, service.store, document); len(edits) != 1 {
		t.Fatalf("edit notices = %d, want 1", len(edits))
	}
}

func testHeldExcerptRecord(t *testing.T) {
	database, service := blockIndexService(t)
	id := createOwedDocument(t, database, service, "CORE-1", "", "waited-excerpts", "Version one mentions dispatch://CORE-10.\n", "")
	settle(t, database, id)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-10')
	`, id); err != nil {
		t.Fatalf("owe the document's mention an excerpt: %v", err)
	}
	type answer struct {
		documents int
		err       error
	}
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldOwner(store.IssueOwner("CORE-1"), store.OwnerHoldStatement), func() answer {
		documents, _, err := service.ReconcileReferenceExcerpts(context.Background())
		return answer{documents, err}
	})
	samples.RequireOutside(t, store.OwnerHoldStatement)
	if got.err != nil || got.documents != 1 {
		t.Fatalf("excerpt reconciliation after the hold = %+v, want the document recorded", got)
	}
	if freshness := excerptFreshnessOf(t, database, id); freshness == nil || *freshness != 1 {
		t.Fatalf("the document's excerpt freshness = %v, want 1", freshness)
	}
}

// readyHeldIssueRestore is an issue whose decisions document the decisions step's second phase
// restores and retires (RestoreAndConvert, restoreIssue), which takes the issue's owner first. What
// it writes is read from the database: the decisions document's retirement row.
func readyHeldIssueRestore(t *testing.T) heldDocumentRun {
	t.Helper()
	issue, decisions, _, _ := newConversionIssue(t)
	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	return heldDocumentRun{
		database: issue.database,
		owner:    store.IssueOwner(issue.key),
		run: func(ctx context.Context) error {
			pass, err := step.RestoreAndConvert(ctx, "DOC", true, false)
			switch {
			case err != nil:
				return err
			case len(pass.Failed) > 0:
				return fmt.Errorf("the restore of %s failed: %w", pass.Failed[0].Issue, pass.Failed[0].Err)
			case len(pass.Done) != 1 || pass.Done[0].Issue != issue.key:
				return fmt.Errorf("the restore = %+v, want %s restored", pass, issue.key)
			case !pass.Done[0].Retired:
				return fmt.Errorf("the restore of %s retired no decisions document %s: %+v", issue.key, decisions, pass.Done[0])
			}
			return nil
		},
		wrote: func(t *testing.T) bool {
			t.Helper()
			var retired bool
			if err := issue.database.Pool.QueryRow(context.Background(),
				`select exists (select 1 from artifact_retirements where artifact_id = $1)`, decisions).Scan(&retired); err != nil {
				t.Fatalf("read whether the decisions document %s is retired: %v", decisions, err)
			}
			return retired
		},
	}
}

// A settlement whose read of its document's owner fails before its transaction begins stops short
// with that failure, for its retry, having written nothing (settlementHold): it never begins
// without the hold of the owner and the room its transaction then locks. The service runs on a
// store of its own whose first read of the owner outside a transaction, once armed, fails
// (storetest.StatementFailure), and whose every other read works. The browser edit the settlement
// was to save is still unversioned after it, and the retry its outcome asks for saves it. A
// settlement that began without the hold would read the owner only in its transaction, which the
// failure never touches, and version the edit at once.
func TestASettlementWhoseOwnerReadFailsStopsShortForItsRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	id := createDocument(t, database, "First.\n")
	failure := storetest.NewStatementFailure(artifactOwnerRead)
	service, _ := newTestServiceInstance(t, storetest.TracedStore(t, database, failure))
	seedServiceText(t, service, id, "First.\n")
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlocks(t, "The edit the failed settlement leaves owed.\n"))
	waitForLandedAppends(t, service, id)
	before := latestVersionNumber(t, service, id)
	state := service.lockState(id)
	generation := state.roomGeneration
	service.unlockState(id, state)
	failure.Arm()
	got := service.settleRoomWithin(ctx, id, generation, false)
	if !failure.Fired() {
		t.Fatalf("the settlement answered %+v with no read of its document's owner before its transaction", got)
	}
	if got.next != settleRetry || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("the settlement whose owner read failed answered %+v, want a retry with that read's failure", got)
	}
	if after := latestVersionNumber(t, service, id); after != before {
		t.Fatalf("latest version = %d after the failed settlement, want %d: it wrote a version", after, before)
	}
	if retried := service.settleRoomWithin(ctx, id, got.generation, false); retried.err != nil {
		t.Fatalf("the settlement's retry: %v", retried.err)
	}
	if after := latestVersionNumber(t, service, id); after <= before {
		t.Fatalf("latest version = %d after the retry, want above %d", after, before)
	}
}
