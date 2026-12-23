package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

// movedWriteCheck is one case of TestMovedWritesKeepTheirChecks: its census row, and the case made
// on a database of its own.
type movedWriteCheck struct {
	row  string
	make func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// movedWriteChecks are the cases of the package's moved writes.
var movedWriteChecks = []movedWriteCheck{
	{"docs/1", refusalRecordCheck},
	{"docs/2", refusalBatchCheck},
	{"docs/3", guardMoveCheck},
	{"docs/5", reservedSlotCheck},
	{"docs/6", carryCheck},
	{"docs/7", documentWindowsCheck},
	{"docs/8", retiredWindowsCheck},
	{"docs/9", owedIndexCheck},
	{"docs/10", tickCommentCheck},
	{"docs/11", forgetCompactionCheck},
	{"docs/12", conditionalEditCheck},
	{"docs/13", decidedWordingCheck},
	{"docs/14", issueRestoreCheck},
	{"docs/15", editNoticeCheck},
	{"docs/16", lastActorCheck},
	{"docs/17", excerptRecordCheck},
	{"docs/18", historyReplacedCheck},
	{"docs/19", blockIDBackfillCheck},
	{"docs/20", settlementCheck},
	{"docs/22", anchorBackfillCheck},
}

// TestMovedWritesKeepTheirChecks changes the state each moved write checks while the write waits
// for its lock outside its transaction, and requires the answer the changed state calls for
// (storetest.RunCheckCase). docs/5-held is the held-lock half of docs/5, whose lock is the
// in-process writer slot, which no lock of Postgres shows (reservedSlotHoldsOffAReload).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range movedWriteChecks {
		t.Run(check.row, func(t *testing.T) {
			db, c := check.make(t)
			storetest.RunCheckCase(t, db, c)
		})
	}
	t.Run("docs/5-held", reservedSlotHoldsOffAReload)
}

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// counted answers the count statement reads as a case's answer names it, name=<count>, read on
// the pool once the write answered.
func counted(ctx context.Context, db *store.Store, name, statement string, args ...any) string {
	var count int
	if err := db.Pool.QueryRow(ctx, statement, args...).Scan(&count); err != nil {
		return name + "=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("%s=%d", name, count)
}

// forgetCompactionCheck: the compaction sweep's forget of a document with no stored row waits for
// its room, whose holder, an append, stores two rows meanwhile. The forget's delete keeps its
// condition that the document holds at most one stored row, so the document stays owed.
func forgetCompactionCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	ctx := context.Background()
	db := storetest.Open(t)
	id := createDocument(t, db, "First.\n")
	if _, err := db.Pool.Exec(ctx, `insert into doc_compaction_owed (artifact_id) values ($1)`, id); err != nil {
		t.Fatal(err)
	}
	pool, err := db.Pool.Compaction()
	if err != nil {
		t.Fatal(err)
	}
	return db, storetest.CheckCase{
		Row:  "docs/11",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(store.RoomKey(id)),
		Write: func(ctx context.Context) string {
			forgotten, err := forgetCompactionCandidate(ctx, pool, id)
			return fmt.Sprintf("err=%s forgotten=%t %s", storetest.CheckErr(err), forgotten,
				counted(ctx, db, "owed", `select count(*) from doc_compaction_owed where artifact_id = $1`, id))
		},
		Change: changing(`insert into doc_updates (artifact_id, version, update) values ($1, 1, '\x0000'), ($1, 2, '\x0000')`, id),
		Want:   "err=nil forgotten=false owed=1",
	}
}

// editNoticeCheck: the sweep's send of a project document's due edit notice waits for the
// document's owner, whose holder, another process's sweep, claims the notice meanwhile. The send
// reads the due notice under the owner, finds none, and appends no event.
func editNoticeCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	service, _ := newTestService(t)
	db := service.store
	document := createProjectDocument(t, db, "First.")
	addPersonsVersion(t, db, document, 2, "Second.\n", model.Actor{Kind: "user", ID: "alice@example.com"})
	return db, storetest.CheckCase{
		Row:  "docs/15",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.ArtifactOwner(document), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			sent, err := service.sendEditNotice(poolguard.WithTransactionTracking(ctx), document)
			return fmt.Sprintf("err=%s sent=%t %s %s", storetest.CheckErr(err), sent,
				counted(ctx, db, "notices", `select count(*) from document_edit_notices where artifact_id = $1`, document),
				counted(ctx, db, "events", `select count(*) from events where type = 'artifact.human_edited' and payload->>'artifact_id' = $1`, document))
		},
		Change: changing(`delete from document_edit_notices where artifact_id = $1`, document),
		Want:   "err=nil sent=false notices=0 events=0",
	}
}

// lastActorCheck: a closed room's write of its last editor (persistLastActor) waits for the room,
// whose holder, an edit landing meanwhile, marks the document's settlement again with carol as its
// last editor. The write reads the pending settlement under the room, finds it changed since the
// room closed, and leaves carol.
func lastActorCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	id := createDocument(t, db, "First.\n")
	service := newTestServiceOn(t, db)
	service.settle = time.Hour
	service.recordActor(t, id, storedOrderBob)
	row, err := readSettlementRowFacts(context.Background(), db.Pool, id)
	if err != nil || !row.present {
		t.Fatalf("pending row = %+v, %v", row, err)
	}
	alice := model.Actor{Kind: "user", ID: "alice"}
	state := service.lockState(id)
	state.closed = true
	state.lastActor = &alice
	snapshot := closeSnapshot{lastActor: &alice, creditSeq: state.creditSeq.Load(), row: row}
	service.unlockState(id, state)
	return db, storetest.CheckCase{
		Row:  "docs/16",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(store.RoomKey(id)),
		Write: func(ctx context.Context) string {
			written, err := service.persistLastActor(ctx, id, snapshot)
			owed, last, readErr := readOwedSettlement(ctx, db.Pool, id)
			stored := "none"
			switch {
			case readErr != nil:
				stored = storetest.CheckErr(readErr)
			case last != nil:
				stored = last.ID
			}
			return fmt.Sprintf("err=%s written=%t owed=%t last=%s", storetest.CheckErr(err), written, owed, stored)
		},
		Change: changing(`update doc_settlements_pending set last_actor = '{"kind":"user","id":"carol"}', marked_at = clock_timestamp()
			where artifact_id = $1`, id),
		Want: "err=nil written=false owed=true last=carol",
	}
}

// retiring is a CheckCase.Change that retires document artifactID.
func retiring(artifactID string) func(context.Context, pgx.Tx) error {
	return changing(`insert into artifact_retirements (artifact_id) values ($1)`, artifactID)
}

// deletingDocument is a CheckCase.Change that deletes document artifactID of issue as a delete
// does (deleteDocument): under the issue's owner and the document's room.
func deletingDocument(issue, artifactID string) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			return err
		}
		if err := LockDocumentRoom(ctx, tx, artifactID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1, now(), '{"kind":"user","id":"alice"}', 1)`, artifactID)
		return err
	}
}

// heldIssueOwner is the lock of issue's owner, waited for in the owner's hold statement.
func heldIssueOwner(issue string) storetest.HeldWaitLock {
	return storetest.HeldOwner(store.IssueOwner(issue), store.OwnerHoldStatement)
}

// documentWindowsCheck: the window arm's write of a document's windows waits for the document's
// owner, whose holder, a rename, changes the title the windows embed meanwhile. The write reads the
// document's window source again under the owner, finds it moved, and writes no window.
func documentWindowsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	service := blockIndexServiceOn(t, db)
	id := createOwedDocument(t, db, service, "CORE-1", "", "checked-windows", "# Notes\n\nA paragraph the arm windows.\n", "")
	settle(t, db, id)
	indexWithoutWindows(t, service)
	return db, storetest.CheckCase{
		Row:  "docs/7",
		Form: "BeginHolding",
		Lock: heldIssueOwner("CORE-1"),
		Write: func(ctx context.Context) string {
			budget := windowPrewriteBudget{left: windowPrewriteChunksPerTick}
			written, err := service.windowDocument(poolguard.WithTransactionTracking(ctx), id, &budget)
			return fmt.Sprintf("err=%s written=%t %s %s", storetest.CheckErr(err), written,
				counted(ctx, db, "windows", `select count(*) from embeddings where kind = $1 and split_part(id, '#', 1) = $2`, refs.DocumentWindowKind, id),
				counted(ctx, db, "owed", `select count(*) from document_block_versions where artifact_id = $1 and windows_owed_at is not null`, id))
		},
		Change: changing(`update artifacts set name = 'renamed.md' where id = $1`, id),
		Want:   "err=nil written=false windows=0 owed=1",
	}
}

// retiredWindowsCheck: the window arm's settle of a retired document's window marker waits for the
// document's owner, whose holder, a restore of the document, ends its retirement meanwhile. The
// settle reads the owner under its lock, finds the document no longer retired, and leaves the
// marker owed.
func retiredWindowsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	ctx := context.Background()
	db, service := blockIndexService(t)
	id := createOwedDocument(t, db, service, "CORE-1", "", "retired-windows", "# Notes\n\nA retired paragraph.\n", "")
	settle(t, db, id)
	for _, statement := range []string{
		`insert into artifact_retirements (artifact_id) values ($1)`,
		`insert into document_block_versions (artifact_id, version, windows_owed_at) values ($1, null, now())
			on conflict (artifact_id) do update set version = null, windows_owed_at = now()`,
	} {
		if _, err := db.Pool.Exec(ctx, statement, id); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	return db, storetest.CheckCase{
		Row:  "docs/8",
		Form: "BeginHolding",
		Lock: heldIssueOwner("CORE-1"),
		Write: func(ctx context.Context) string {
			settled, err := service.settleRetiredUnindexedWindows(poolguard.WithTransactionTracking(ctx), id)
			return fmt.Sprintf("err=%s settled=%t %s", storetest.CheckErr(err), settled,
				counted(ctx, db, "owed", `select count(*) from document_block_versions where artifact_id = $1 and windows_owed_at is not null`, id))
		},
		Change: changing(`delete from artifact_retirements where artifact_id = $1`, id),
		Want:   "err=nil settled=false owed=1",
	}
}

// owedIndexCheck: the block index's write of a document's owed index waits for the document's
// owner, whose holder retires the document meanwhile. The write reads the owner under its lock,
// finds the document retired, and indexes nothing.
func owedIndexCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, service := blockIndexService(t)
	id := createOwedDocument(t, db, service, "CORE-1", "", "checked-index", "# Notes\n\nA paragraph to index.\n", "")
	settle(t, db, id)
	return db, storetest.CheckCase{
		Row:  "docs/9",
		Form: "BeginHolding",
		Lock: heldIssueOwner("CORE-1"),
		Write: func(ctx context.Context) string {
			indexed, liveAhead, err := service.indexOwedDocument(poolguard.WithTransactionTracking(ctx), owedDocument{id: id, version: 1}, nil)
			return fmt.Sprintf("err=%s indexed=%t liveAhead=%t %s", storetest.CheckErr(err), indexed, liveAhead,
				counted(ctx, db, "blocks", `select count(*) from document_blocks where artifact_id = $1`, id))
		},
		Change: retiring(id),
		Want:   "err=nil indexed=false liveAhead=false blocks=0",
	}
}

// tickCommentCheck: the block-index tick's read of the events after its cursor names a comment
// whose row names no node; its second attempt waits for the comment's owner, whose holder gives
// the comment its node meanwhile. The tick reads the comment's row again under the owner, finds it
// naming its node, and writes no node of its own.
func tickCommentCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, service := blockIndexService(t)
	appendIssueEvent(t, db)
	awaitedBlockIndexTick(t, service)
	cursor := blockIndexEventCursor(t, db, "")
	comment, created := commentAsThePreviousRelease(t, db, model.Actor{Kind: "user", ID: "Bob"}, "",
		"A remark another writer gives its node while the tick waits.")
	if created <= cursor {
		t.Fatalf("the comment's event %d is not after this build's cursor %d, so this case proves nothing", created, cursor)
	}
	if _, err := service.blockIndexHorizon().Await(testwait.Context(t)); err != nil {
		t.Fatalf("await the event log's safe horizon: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "docs/10",
		Form: "BeginHolding",
		Lock: heldIssueOwner("CORE-1"),
		Write: func(ctx context.Context) string {
			var tick BlockIndexTick
			_, _, err := service.readEventsAfterCursor(poolguard.WithTransactionTracking(ctx), &tick)
			return fmt.Sprintf("err=%s comments=%d %s", storetest.CheckErr(err), tick.Comments,
				counted(ctx, db, "named", `select count(*) from comments where id = $1::uuid and node_kind is not null`, comment))
		},
		Change: func(ctx context.Context, tx pgx.Tx) error {
			ids := []string{comment}
			if err := refs.LockCommentOwners(ctx, tx, ids); err != nil {
				return err
			}
			write, err := refs.CommentsNamingNoNode(ctx, tx, ids, []int64{created})
			if err != nil {
				return err
			}
			return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				write.Queue(b)
				return nil
			})
		},
		Want: "err=nil comments=0 named=1",
	}
}

// conditionalEditCheck: task A's admission of a conditional edit waits for the document's queue
// lock, whose holder, task B's admissions, fills the queue meanwhile. The admission counts the
// other member's queued edits under the lock and refuses the edit.
func conditionalEditCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pair := newProcessPair(t)
	pair.runRoomSync(t)
	db, id := pair.database, pair.artifactID
	return db, storetest.CheckCase{
		Row:  "docs/12",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(conditionalEditQueueKey(id)),
		Write: func(ctx context.Context) string {
			release, err := pair.taskA.AcquireConditionalEdit(ctx, id)
			queued := counted(ctx, db, "queued", `select coalesce(sum(queued), 0) from doc_conditional_edit_queue where artifact_id = $1`, id)
			if release != nil {
				release()
			}
			if errors.Is(err, ErrPreconditionBusy) {
				return "err=busy " + queued
			}
			return "err=" + storetest.CheckErr(err) + " " + queued
		},
		Change: changing(conditionalEditQueueWrite, id, pair.taskB.ProcessID(), maxQueuedConditionalEdits),
		Want:   fmt.Sprintf("err=busy queued=%d", maxQueuedConditionalEdits),
	}
}

// decidedWordingCheck: the restoration of a decided ask's wording, which an earlier release
// reworded, waits for the ask's owner, whose holder, another process's restoration, restores the
// wording meanwhile. The restoration reads the ask under the owner, finds its wording the decided
// one, and restores nothing.
func decidedWordingCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	ctx := context.Background()
	db := storetest.Open(t)
	original := createProjectDocument(t, db, "# First")
	service := newTestServiceOn(t, db)
	service.settle = time.Hour
	seedServiceText(t, service, original, "Context\n\n"+shipBlock)
	settleCurrentGeneration(t, service, original)
	answer, _ := decidedShip("answered")
	if err := closeSource(ctx, service, original, "ship", blockAskOn(t, service, original, "ship"), answer, nil); err != nil {
		t.Fatal(err)
	}
	source := blockAskOn(t, service, original, "ship")
	editLiveTree(t, service, original, func(tree *pmdoc.Node) *pmdoc.Node {
		return replaceRun("Yes: Monday.", "Tuesday: Ship it.")(replaceRun("Ship on Monday?", "Ship on Tuesday?")(tree))
	})
	rewordAsAnEarlierRelease(t, service, original, source)
	waitForLandedAppends(t, service, original)
	if _, err := db.Pool.Exec(ctx, `delete from doc_settlements_pending where artifact_id = $1`, original); err != nil {
		t.Fatalf("settle the document as the earlier release did: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "docs/13",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.ArtifactOwner(original), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			restored, copies, err := service.RestoreDecidedWordings(ctx)
			var question string
			if readErr := db.Pool.QueryRow(ctx, `select question from asks where block_artifact_id = $1 and block_id = 'ship'`, original).Scan(&question); readErr != nil {
				question = storetest.CheckErr(readErr)
			}
			return fmt.Sprintf("err=%s restored=%d copies=%d question=%q %s", storetest.CheckErr(err), restored, copies, question,
				counted(ctx, db, "owed", `select count(*) from doc_settlements_pending where artifact_id = $1`, original))
		},
		Change: changing(decidedWordingEdits+`
			update asks a set (question, options, multiple, urgency) = (`+decidedWordingColumns+`)
			from first_edit f where a.id = f.id`, nil),
		Want: `err=nil restored=0 copies=0 question="Ship on Monday?" owed=0`,
	}
}

// issueRestoreCheck: the decisions step's restore of an issue waits for the issue's owner, whose
// holder registers a server process of another build meanwhile. The restore reads the live
// processes in its transaction, finds another build live, and the pass stops, restoring nothing.
func issueRestoreCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	issue, decisions, _, _ := newConversionIssue(t)
	step := NewDecisionStep(issue.database, "", nil)
	step.UseDocuments(issue.service)
	db := issue.database
	return db, storetest.CheckCase{
		Row:  "docs/14",
		Form: "BeginHolding",
		Lock: heldIssueOwner(issue.key),
		Write: func(ctx context.Context) string {
			pass, err := step.RestoreAndConvert(poolguard.WithTransactionTracking(ctx), "DOC", true, false)
			stopped := storetest.CheckErr(err)
			if errors.Is(err, ErrAnotherBuildLive) {
				stopped = "another-build-live"
			}
			return fmt.Sprintf("err=%s done=%d failed=%d %s", stopped, len(pass.Done), len(pass.Failed),
				counted(ctx, db, "retired", `select count(*) from artifact_retirements where artifact_id = $1`, decisions))
		},
		Change: changing(`insert into server_processes (instance, commit, signing_keys, owner_lock_protocol)
			values (gen_random_uuid(), 'another-build', '{another-key}', $1)`, store.OwnerLockProtocol),
		Want: "err=another-build-live done=0 failed=0 retired=0",
	}
}

// excerptRecordCheck: the reference excerpt reconciliation's record of a document's excerpts
// waits for the document's owner, whose holder retires the document meanwhile. The record reads
// the owner under its lock, finds the document retired, and records nothing.
func excerptRecordCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, service := blockIndexService(t)
	id := createOwedDocument(t, db, service, "CORE-1", "", "checked-excerpts", "Version one mentions dispatch://CORE-10.\n", "")
	settle(t, db, id)
	if _, err := db.Pool.Exec(context.Background(), `
		insert into refs (from_kind, from_id, to_kind, to_id) values ('artifact', $1, 'issue', 'CORE-10')
	`, id); err != nil {
		t.Fatalf("owe the document's mention an excerpt: %v", err)
	}
	return db, storetest.CheckCase{
		Row:  "docs/17",
		Form: "BeginHolding",
		Lock: heldIssueOwner("CORE-1"),
		Write: func(ctx context.Context) string {
			documents, _, err := service.ReconcileReferenceExcerpts(ctx)
			return fmt.Sprintf("err=%s documents=%d %s", storetest.CheckErr(err), documents,
				counted(ctx, db, "fresh", `select count(*) from reference_excerpt_freshness where artifact_id = $1::uuid`, id))
		},
		Change: retiring(id),
		Want:   "err=nil documents=0 fresh=0",
	}
}

// historyReplacedCheck: the catch-up's check that a live room's stored history was replaced waits
// for the room, whose holder, a rebuild, sets the document's history floor past every stored row
// meanwhile. The check reads the stored bounds under the room and finds the history replaced.
func historyReplacedCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	ctx := context.Background()
	db := storetest.Open(t)
	id := createDocument(t, db, "First.\n")
	service, _ := newTestServiceInstance(t, db)
	service.settle = time.Hour
	seedServiceText(t, service, id, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(ctx, id); err != nil {
		t.Fatal(err)
	}
	waitForLandedAppends(t, service, id)
	room := service.srv.GetDoc(id)
	if room == nil || service.cursorOf(room) == nil {
		t.Fatal("the history check has no live cursor to check")
	}
	// The floor is the case's stimulus alone; the service's shutdown settles the room's own history.
	testcleanup.Add(t, func() {
		_, _ = db.Pool.Exec(context.Background(), `delete from doc_history_floors where artifact_id = $1`, id)
	})
	return db, storetest.CheckCase{
		Row:  "docs/18",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(store.RoomKey(id)),
		Write: func(ctx context.Context) string {
			replaced, err := service.historyReplacedUnderLock(ctx, id, room)
			return fmt.Sprintf("err=%s replaced=%t", storetest.CheckErr(err), replaced)
		},
		Change: changing(`insert into doc_history_floors (artifact_id, floor)
			values ($1, (select coalesce(max(version), 0) + 1 from doc_updates where artifact_id = $1))`, id),
		Want: "err=nil replaced=true",
	}
}

// blockIDBackfillCheck: the backfill of a repeated block id waits for the document's room, whose
// holder deletes the document meanwhile. The backfill's append reads the document's gate under the
// room, finds the document deleted, and stamps nothing.
func blockIDBackfillCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	service, id := storedOrderService(t)
	first := liveTree(t, service, id).Children[0].ID()
	if first == "" {
		t.Fatal("the first block has no id to repeat")
	}
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlockWithCraftedID(t, "A paragraph repeating an id.\n", first))
	waitForLandedAppends(t, service, id)
	return service.store, storetest.CheckCase{
		Row:  "docs/19",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(store.RoomKey(id)),
		Write: func(ctx context.Context) string {
			report := service.backfillBlockIDs(ctx, id)
			return fmt.Sprintf("err=%s stamped=%d skipped=%q", storetest.CheckErr(report.Err), report.Stamped, report.Skipped)
		},
		Change: deletingDocument("DOC-1", id),
		Want:   `err=nil stamped=0 skipped="document deleted"`,
	}
}

// settlementCheck: the settlement of a browser's edit waits for the document's owner, whose
// holder deletes the document meanwhile. The settlement reads the owner under its lock, finds the
// document removed, and writes no version.
func settlementCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	id := createDocument(t, db, "First.\n")
	service, _ := newTestServiceInstance(t, db)
	service.settle = time.Hour
	seedServiceText(t, service, id, "First.\n")
	editAsConnectedPeer(t, service, id, 1, storedOrderBob, appendBlocks(t, "The edit the settlement was to save.\n"))
	waitForLandedAppends(t, service, id)
	before := latestVersionNumber(t, service, id)
	state := service.lockState(id)
	generation := state.roomGeneration
	service.unlockState(id, state)
	return db, storetest.CheckCase{
		Row:  "docs/20",
		Form: "BeginHolding",
		Lock: heldIssueOwner("DOC-1"),
		Write: func(ctx context.Context) string {
			outcome := service.settleRoomWithin(ctx, id, generation, false)
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(outcome.err),
				counted(ctx, db, "latest", `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, id))
		},
		Change: deletingDocument("DOC-1", id),
		Want:   fmt.Sprintf("err=nil latest=%d", before),
	}
}

// anchorBackfillCheck: the backfill of a legacy comment anchor's block waits for the comment's
// owner, whose holder, another writer, pins the anchor to a block meanwhile. The backfill reads the
// anchor under the owner, finds it pinned, and leaves it.
func anchorBackfillCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "Introduction.\n\nTarget passage.\n")
	comment := insertAnchoredComment(t, service, artifactID, "Target passage")
	db := service.store
	var issueKey, documentID *string
	if err := db.Pool.QueryRow(context.Background(), `select issue_key, artifact_id::text from comments where id = $1`, comment).Scan(&issueKey, &documentID); err != nil {
		t.Fatalf("read the comment's owner: %v", err)
	}
	owner := store.OwnerOf(issueKey, documentID)
	if owner == nil {
		t.Fatal("the comment stands under no owner, so this case proves nothing")
	}
	return db, storetest.CheckCase{
		Row:  "docs/22",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(*owner, store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			updated, skipped, err := service.backfillAnchorBlock(ctx, "comments", refs.ItemComment, comment)
			var block string
			if readErr := db.Pool.QueryRow(ctx, `select coalesce(anchor->>'block_id', '') from comments where id = $1`, comment).Scan(&block); readErr != nil {
				block = storetest.CheckErr(readErr)
			}
			return fmt.Sprintf("err=%s updated=%t skipped=%t block=%s", storetest.CheckErr(err), updated, skipped, block)
		},
		Change: changing(`update comments set anchor = jsonb_set(anchor, '{block_id}', '"pinned-meanwhile"') where id = $1`, comment),
		Want:   "err=nil updated=false skipped=false block=pinned-meanwhile",
	}
}

// storedRowAnswer answers room's stored row version as a case's answer names it: empty where it
// holds the empty update a contender wrote, else its length.
func storedRowAnswer(ctx context.Context, db *store.Store, room string, version int64) string {
	var update []byte
	if err := db.Pool.QueryRow(ctx, `select update from doc_updates where artifact_id = $1 and version = $2`, room, version).Scan(&update); err != nil {
		return "row=" + storetest.CheckErr(err)
	}
	if bytes.Equal(update, emptyUpdateV1) {
		return "row=empty"
	}
	return fmt.Sprintf("row=%d-bytes", len(update))
}

// emptyingRow is a CheckCase.Contend that rewrites room's stored row version as the empty update
// under the room's lock, which every writer of a room's rows takes (lockDocumentRoom).
func emptyingRow(db *store.Store, room string, version int64) func(context.Context) error {
	return func(ctx context.Context) error {
		tx, err := db.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		if err := LockDocumentRoom(ctx, tx, room); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `update doc_updates set update = $3 where artifact_id = $1 and version = $2`, room, version, emptyUpdateV1); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
}

// refusalRecordCheck: the record of a guarded part's refused client waits for the room, whose
// holder, another refusal, records the client first meanwhile. The record's insert keeps its `on
// conflict do nothing`, so this refusal wins nothing and the other's cause stands; the client's
// marker still names its part, so the rewrite is still owed.
func refusalRecordCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, p, room, f := storeGuardedHistory(t, true, true)
	return db, storetest.CheckCase{
		Row:  "docs/1",
		Form: "RoomKeyWait",
		Lock: storetest.HeldKey(store.RoomKey(room)),
		Write: func(ctx context.Context) string {
			won, refused, err := p.refuseClients(ctx, room, []crdt.ID{{Client: f.client, Clock: f.clock}}, errors.New("membership"))
			var causes string
			if readErr := db.Pool.QueryRow(ctx, `select coalesce(string_agg(cause, ',' order by cause), '') from doc_refused_clients where artifact_id = $1`, room).Scan(&causes); readErr != nil {
				causes = storetest.CheckErr(readErr)
			}
			return fmt.Sprintf("err=%s won=%d refused=%d causes=%s", storetest.CheckErr(err), len(won), len(refused), causes)
		},
		Change: changing(`insert into doc_refused_clients (artifact_id, client, from_clock, cause) values ($1, $2, $3, 'another-refusal')`,
			room, int64(uint64(f.client)), int64(f.clock)),
		Want: "err=nil won=0 refused=1 causes=another-refusal",
	}
}

// refusalBatchCheck: a refusal's rewrite of the rows holding a refused part (RefuseGuarded's batch
// loop) waits for the room; a writer of the guarded row queues for the room behind it. The batch
// reads and cuts the row and writes the cut holding the room, so the writer's row, written once
// the batch let the room go, stands.
func refusalBatchCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, p, room, f := storeGuardedHistory(t, true, true)
	guarded := storedRows(t, db, room)[1].version
	return db, storetest.CheckCase{
		Row:  "docs/2",
		Form: "RoomKeyHeld",
		Lock: storetest.HeldKey(store.RoomKey(room)),
		Write: func(ctx context.Context) string {
			walk := &refusalWalk{refused: map[crdt.ClientID]uint64{f.client: f.clock}}
			var err error
			for more := true; more && err == nil; {
				err = p.refusalRoomLock(ctx, room, func(conn *pgxpool.Conn) error {
					var batchErr error
					more, batchErr = refusalBatch(ctx, conn, room, walk)
					return batchErr
				})
			}
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(err), storedRowAnswer(ctx, db, room, guarded))
		},
		Contend: emptyingRow(db, room, guarded),
		Want:    "err=nil row=empty",
	}
}

// guardMoveCheck: a landing's move of its guarded part out of the row that guarded it
// (moveLandedGuards) waits for the room; a writer of that row queues for the room behind it. The
// move reads and cuts the row and writes the cut holding the room, so the writer's row, written
// once the move let the room go, stands.
func guardMoveCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db, p, room, f := storeGuardedHistory(t, false, true)
	landing := storeLanding(t, p, room, f.update)
	guarded := storedRows(t, db, room)[1].version
	return db, storetest.CheckCase{
		Row:  "docs/3",
		Form: "RoomKeyHeld",
		Lock: storetest.HeldKey(store.RoomKey(room)),
		Write: func(ctx context.Context) string {
			err := p.moveLandedGuards(ctx, room, landing)
			return fmt.Sprintf("err=%s %s", storetest.CheckErr(err), storedRowAnswer(ctx, db, room, guarded))
		},
		Contend: emptyingRow(db, room, guarded),
		Want:    "err=nil row=empty",
	}
}

// reloadEdit is the live edit the writer slot cases make.
var reloadEdit = []model.EditOp{{Op: "replace", Find: "Alpha", With: "Beta"}}

// reservedSlotCheck: a reserved live edit waits for its document's owner, and its room starts to
// reload meanwhile, as a close on a replaced stored history reserves it (reserveRoomCloseLocked),
// which a writer holding the slot holds off. The reservation checks the room once the owner is
// held and refuses the edit.
func reservedSlotCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	db := storetest.Open(t)
	id := createDocument(t, db, "Alpha paragraph.\n")
	service := newTestServiceOn(t, db)
	service.settle = time.Hour
	seedServiceText(t, service, id, "Alpha paragraph.\n")
	testcleanup.Add(t, func() {
		state := service.lockState(id)
		state.reloading = false
		service.unlockState(id, state)
	})
	return db, storetest.CheckCase{
		Row:  "docs/5",
		Form: "WriterSlot",
		Lock: heldIssueOwner("DOC-1"),
		Write: func(ctx context.Context) string {
			_, err := reservedEdit(poolguard.WithTransactionTracking(ctx), service, id, reloadEdit)
			if errors.Is(err, errRoomReloading) {
				return "err=reloading"
			}
			return "err=" + storetest.CheckErr(err)
		},
		Change: func(context.Context, pgx.Tx) error {
			state := service.lockState(id)
			if !state.openLiveWriteLocked() {
				state.reloading = true
			}
			service.unlockState(id, state)
			return nil
		},
		Want: "err=reloading",
	}
}

// reservedSlotHoldsOffAReload is docs/5's held-lock half: once a reserved live edit's hold has
// checked its room and taken its writer slot, a reload of the room (closeRoomBehindHead) that
// starts before the edit commits is held off, and the edit commits as checked. It logs the result
// line storetest.RunCheckCase logs, which the control that lets the slot go after the check fails.
func reservedSlotHoldsOffAReload(t *testing.T) {
	ctx := poolguard.WithTransactionTracking(context.Background())
	db := storetest.Open(t)
	id := createDocument(t, db, "Alpha paragraph.\n")
	service := newTestServiceOn(t, db)
	service.settle = time.Hour
	seedServiceText(t, service, id, "Alpha paragraph.\n")
	if err := service.warmLiveDocument(ctx, id); err != nil {
		t.Fatal(err)
	}
	live := service.srv.GetDoc(id)
	if live == nil {
		t.Fatal("the document's room is not live, so no reload of it can start")
	}
	answer := func() string {
		// A close the slot does not hold off can wait on the edit's own room lock; the bound ends
		// that wait, which the result line then names.
		ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		reservation := service.ReserveLiveWrite(id)
		defer reservation.Release()
		steps, err := reservation.Steps(ctx)
		if err != nil {
			return "steps=" + storetest.CheckErr(err)
		}
		tx, err := db.Pool.BeginHolding(ctx, pgx.TxOptions{}, append([]store.HoldStep{store.HoldOwners(store.IssueOwner("DOC-1"))}, steps...)...)
		if err != nil {
			return "begin=" + storetest.CheckErr(err)
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		closed, closeErr := service.closeRoomBehindHead(ctx, id, live)
		reload := fmt.Sprintf("closed=%t close=%s", closed, storetest.CheckErr(closeErr))
		if errors.Is(closeErr, errRoomCloseHeldOff) {
			reload = "close=held-off"
		}
		joined, ledger := service.Join(reservation.Context(ctx), tx)
		defer ledger.Discard()
		if _, err := service.ApplyOps(joined, id, reloadEdit, model.Actor{Kind: "session", ID: "session-0123456789abcdef"}, nil); err != nil {
			return reload + " edit=" + storetest.CheckErr(err)
		}
		return reload + " edit=" + storetest.CheckErr(ledger.Commit(ctx))
	}()
	const want = "close=held-off edit=nil"
	verdict := "pass"
	if answer != want {
		verdict = "fail"
		t.Errorf("docs/5-held: a reload started while the reserved edit held its checked slot answered %q, want %q: it was not held off until the edit committed", answer, want)
	}
	t.Logf("CHECKCASE docs/5-held WriterSlotHeld %s %s", verdict, answer)
}

// carryCheck: a settlement whose version carries alice's approval waits for the lock of the list
// of terms the carry is judged against (its hold's carry step), whose holder changes the terms so
// that the approval breaks them meanwhile. The carry's gate judges the approval in the settlement's
// transaction and carries nothing.
func carryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	key := heldTermsKey(heldTermsRoot)
	gate := FormGate{
		Hold: func(context.Context, *store.Pool, string) (store.HoldStep, error) {
			return store.HoldKeys(key), nil
		},
		TryHold: func(ctx context.Context, tx pgx.Tx, _ string) error {
			return tryHeldTerms(ctx, tx, heldTermsRoot)
		},
		// The terms the approval breaks are the issue's title here: the gate's own body is api's.
		Breaks: func(ctx context.Context, tx pgx.Tx, _ *model.AskApproval, _ model.AskApprovalDocument) (bool, error) {
			if CarryTries(ctx) {
				if err := tryHeldTerms(ctx, tx, heldTermsRoot); err != nil {
					return false, err
				}
			} else if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
				return false, err
			}
			var breaks bool
			err := tx.QueryRow(ctx, `select exists (select 1 from issues where key = 'DOC-1' and title = 'Terms the approval breaks')`).Scan(&breaks)
			return breaks, err
		},
	}
	db, service, id := seededRegionDocumentGated(t, gate)
	approveStoredVersion(t, db, id, 1, "alice")
	answerBlockAs(t, service, id, "region", "alice", []string{"East"})
	state := service.lockState(id)
	generation := state.roomGeneration
	service.unlockState(id, state)
	return db, storetest.CheckCase{
		Row:  "docs/6",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(key),
		Write: func(ctx context.Context) string {
			outcome := service.settleRoomWithin(ctx, id, generation, false)
			return fmt.Sprintf("err=%s %s %s", storetest.CheckErr(outcome.err),
				counted(ctx, db, "reviews", `select count(*) from artifact_reviews where artifact_id = $1`, id),
				counted(ctx, db, "approved", `select count(*) from events where type = 'artifact.approved' and payload->>'artifact_id' = $1`, id))
		},
		Change: changing(`update issues set title = 'Terms the approval breaks' where key = 'DOC-1'`),
		Want:   "err=nil reviews=1 approved=0",
	}
}
