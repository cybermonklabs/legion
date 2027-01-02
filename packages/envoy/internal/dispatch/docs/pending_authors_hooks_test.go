//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func beginRefusedAtItsStep(t *testing.T, service *Service, atStep ...func()) pgx.Tx {
	t.Helper()
	refuse := func(context.Context, pgx.Tx) error {
		for _, look := range atStep {
			look()
		}
		return errors.New("a step refused the transaction")
	}
	tx, err := service.store.Pool.Begin(store.WithFenceStep(context.Background(), refuse))
	if err != nil {
		t.Fatalf("begin the write: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return tx
}

// A commit that a step refused before its COMMIT (a *store.BeforeCommitError, as the Legion
// fence's step refuses one) is known to have rolled back, which a commit that failed otherwise is
// not: the room the write was made on does not fail, holds its text, and stands where it stood with
// none of the write's versions in flight, the write's slot is released, and the room still stores
// what a browser types. A commit that failed otherwise still fails the room, which reloads the
// durable document (TestFailedLiveWritesReloadTheDurableDocument).
func TestACommitRefusedBeforeItsCOMMITLeavesItsRoomAsItWas(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		fails bool
	}{
		{name: "refused before its COMMIT"},
		{name: "failed at its COMMIT", fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "before")
			ctx := context.Background()
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			live := service.srv.GetDoc(artifactID)
			cursor := service.cursorOf(live)
			if cursor == nil {
				t.Fatal("the room keeps no cursor")
			}
			through, above := cursor.held()
			var tx pgx.Tx
			if row.fails {
				plain, err := service.store.Pool.Begin(ctx)
				if err != nil {
					t.Fatalf("begin the write: %v", err)
				}
				defer func() { _ = plain.Rollback(ctx) }()
				tx = refusedCommitTx{Tx: plain}
			} else {
				tx = beginRefusedAtItsStep(t, service)
			}
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{{Op: "replace", Find: "before", With: "after"}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatalf("apply the write: %v", err)
			}
			write := ledger.live[artifactID]
			if write == nil || write.point.cursor != cursor || len(write.versions) == 0 {
				t.Fatal("the write appended no update on the room's own fork, so its commit advances no cursor of the room")
			}
			err := ledger.Commit(ctx)
			counters, countErr := service.RoomCounters(artifactID)
			if countErr != nil {
				t.Fatalf("read the room's counters: %v", countErr)
			}
			if row.fails {
				if err == nil || errors.As(err, new(*store.BeforeCommitError)) || counters.RoomFailures != 1 {
					t.Fatalf("the commit answered %v and failed %d rooms, want its failure and the room failed", err, counters.RoomFailures)
				}
				return
			}
			if !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the commit answered %v, want the step's refusal", err)
			}
			if counters.RoomFailures != 0 {
				t.Fatalf("the refused commit failed %d rooms, want none", counters.RoomFailures)
			}
			if gotThrough, gotAbove := cursor.held(); gotThrough != through || !slices.Equal(gotAbove, above) {
				t.Fatalf("the room's cursor holds every update through %d and %v after the refused commit, want %d and %v as before it",
					gotThrough, gotAbove, through, above)
			}
			if waiting := inFlightVersions(cursor); len(waiting) != 0 {
				t.Fatalf("the room's cursor holds %v in flight after the refused commit, want none", waiting)
			}
			if !write.finished {
				t.Fatal("the refused write still holds its room's slot")
			}
			if service.srv.GetDoc(artifactID) != live {
				t.Fatal("the room was replaced after the refused commit")
			}
			if text, err := service.Text(ctx, artifactID); err != nil || text != "before\n" {
				t.Fatalf("the live document reads %q (%v) after the refused commit, want %q as before it", text, err, "before\n")
			}
			requireRoomStillWrites(t, service, artifactID, 1)
		})
	}
}

// A rebuild replaces a document's whole stored history and holds off every other rebuild of the
// document until its transaction ends. Where a step refuses the commit, the stored history, its
// generation and its clients stand as before, a room loads and writes on that history, and the next
// rebuild of the document goes through.
func TestARebuildWhoseCommitIsRefusedLeavesTheHistory(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "Kept.\n")
	closeDocumentRoom(t, service, artifactID)
	ctx := t.Context()
	stored := func() historyHead {
		t.Helper()
		tx, err := service.store.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		head, err := transactionHistoryHead(ctx, tx, artifactID)
		if err != nil {
			t.Fatalf("read the stored history's head: %v", err)
		}
		return head
	}
	before, rows := stored(), historyCountOf(t, service, artifactID)

	joined, ledger := service.Join(ctx, beginRefusedAtItsStep(t, service))
	defer ledger.Discard()
	if _, err := rebuildJoined(joined, service, artifactID, capRebuildEdit, func() {}); err != nil {
		t.Fatalf("rebuild the document: %v", err)
	}
	if inside, err := transactionHistoryHead(joined, ledger.tx, artifactID); err != nil || inside.generation != before.generation+1 {
		t.Fatalf("inside the write the history stands at generation %d (%v), want %d", inside.generation, err, before.generation+1)
	}
	if _, held := service.rebuilding.Load(artifactID); !held {
		t.Fatal("the write does not hold the document's rebuild")
	}
	if err := ledger.Commit(ctx); !errors.As(err, new(*store.BeforeCommitError)) {
		t.Fatalf("the commit answered %v, want the step's refusal", err)
	}

	if _, held := service.rebuilding.Load(artifactID); held {
		t.Error("the refused write still holds the document's rebuild")
	}
	if after := stored(); after != before {
		t.Errorf("the refused rebuild left head %d of generation %d, want %d of %d", after.head, after.generation, before.head, before.generation)
	}
	if after := historyCountOf(t, service, artifactID); after != rows {
		t.Errorf("the refused rebuild left the stored history %+v, want %+v", after, rows)
	}
	if retired, err := readRetiredClients(ctx, service.store.Pool, artifactID); err != nil || len(retired) != 0 {
		t.Errorf("the refused rebuild retired %d clients (%v), want none", len(retired), err)
	}
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room after the refused rebuild: %v", err)
	}
	cursor := residentCursor(t, service, artifactID)
	if waiting := inFlightVersions(cursor); cursor.heldThrough() != before.head || cursor.historyGeneration() != before.generation || len(waiting) != 0 {
		t.Fatalf("the room stands at %d of generation %d with %v in flight, want %d of %d and none",
			cursor.heldThrough(), cursor.historyGeneration(), waiting, before.head, before.generation)
	}
	requireRoomStillWrites(t, service, artifactID, 1)
	closeDocumentRoom(t, service, artifactID)

	if _, err := attemptRebuild(service, artifactID, capRebuildEdit, func() {}); err != nil {
		t.Fatalf("rebuild the document after the refused rebuild: %v", err)
	}
	if after := stored(); after.generation != before.generation+1 {
		t.Errorf("the next rebuild left generation %d, want %d", after.generation, before.generation+1)
	}
	if text := storedMarkdown(t, service.store, artifactID); !strings.Contains(text, "Kept.") || !strings.Contains(text, "Writing again as peer 1.") {
		t.Errorf("the rebuilt document reads %q, want its text and the room's edit", text)
	}
}

// A write on a document whose room is loading holds its versions in the load's record, or in the
// room's cursor once the load has read the store, so that the room knows which updates it may miss.
// Where a step refuses the write's commit, neither holds one of them, and the room stands at the
// stored head, whether its load reads the store after the refusal or had read it before the write.
func TestAWriteRefusedWhileItsRoomLoadsLeavesTheLoad(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		afterRead bool
	}{
		{name: "before the load reads the store"},
		{name: "after the load read the store", afterRead: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			closeDocumentRoom(t, service, artifactID)
			ctx := t.Context()
			letLoad, loaded := holdRoomLoadAt(t, service, artifactID, row.afterRead)
			head := storedHead(t, service.store, artifactID)

			var held []int64
			tx := beginRefusedAtItsStep(t, service, func() {
				load := service.currentLoad(artifactID)
				load.mu.Lock()
				instance := load.instance
				load.mu.Unlock()
				if row.afterRead {
					held = inFlightVersions(&instance.cursor)
					return
				}
				_, held = loadReservations(t, service, artifactID)
			})
			if _, _, err := lockArtifactOwner(ctx, tx, artifactID); err != nil {
				t.Fatal(err)
			}
			joined, ledger := service.Join(ctx, tx)
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
				{Op: "insert", Markdown: "Refused.", After: "Second."},
			}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
				t.Fatalf("write while the room loads: %v", err)
			}
			if err := ledger.Commit(ctx); !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the commit answered %v, want the step's refusal", err)
			}
			if len(held) == 0 {
				t.Fatal("at the refusing step the loading room held none of the write's versions")
			}
			if appended, reserved := loadReservations(t, service, artifactID); len(appended)+len(reserved) != 0 {
				t.Errorf("after the refusal the load's record holds %v as stored and %v as reserved, want none", appended, reserved)
			}

			letLoad()
			if err := testwait.Receive(t, "the room to load", loaded); err != nil {
				t.Fatalf("load the room after the refusal: %v", err)
			}
			cursor := residentCursor(t, service, artifactID)
			if waiting := inFlightVersions(cursor); cursor.heldThrough() != head || len(waiting) != 0 {
				t.Fatalf("the loaded room stands at %d with %v in flight, want %d and none", cursor.heldThrough(), waiting, head)
			}
			if counters, err := service.RoomCounters(artifactID); err != nil || counters.RoomFailures != 0 {
				t.Errorf("the refusal failed %d rooms (%v), want none", counters.RoomFailures, err)
			}
			requireRoomStillWrites(t, service, artifactID, 1)
			if text := storedMarkdown(t, service.store, artifactID); strings.Contains(text, "Refused.") {
				t.Errorf("the store holds the refused write: %q", text)
			}
		})
	}
}

// A settlement that writes nothing of its own into its room still stores, with its version, the
// browser edits that the room holds unstored (Ledger.flushThrough). Where a step refuses its commit,
// the room holds no more than those edits, so it does not fail: each edit is stored once by its own
// append, and the room goes on writing.
func TestARefusedSettlementThatOnlyFlushedAnEditLeavesItsRoom(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	service.hooks = newTestHooks()
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	if err := service.warmLiveDocument(ctx, artifactID); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if err := service.HoldRoomPersistence(artifactID, time.Hour); err != nil {
		t.Fatalf("hold the room's appends: %v", err)
	}
	testcleanup.Add(t, func() { service.hooks.releasePersistenceHold(artifactID) })
	typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
	testwait.Until(t, "Bob's edit to be handed to the room's persistence and held there", func() (int, bool) {
		return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
	})
	saved, head := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID)

	var inTransaction int64
	step := func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select max(version) from doc_updates where artifact_id = $1`, artifactID).Scan(&inTransaction); err != nil {
			return err
		}
		return errors.New("a step refused the transaction")
	}
	state := service.lockState(artifactID)
	generation := state.roomGeneration
	service.unlockState(artifactID, state)
	outcome := service.settleRoomWithin(store.WithFenceStep(ctx, step), artifactID, generation, false)
	if !errors.As(outcome.err, new(*store.BeforeCommitError)) {
		t.Fatalf("the settlement ended with %v, want the step's refusal", outcome.err)
	}
	if inTransaction != head+1 {
		t.Fatalf("the refused settlement reached its commit at update %d, want %d: Bob's edit and no repair", inTransaction, head+1)
	}
	if number, stored := savedVersion(t, service.store, artifactID), storedHead(t, service.store, artifactID); number != saved || stored != head {
		t.Fatalf("after the refusal the document is at version %d and update %d, want %d and %d as before it", number, stored, saved, head)
	}

	service.hooks.releasePersistenceHold(artifactID)
	waitForLandedAppends(t, service, artifactID)
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room's counters: %v", err)
	}
	if counters.RoomFailures != 0 {
		t.Fatalf("%d rooms failed around the refused settlement, want none", counters.RoomFailures)
	}
	requireRoomStillWrites(t, service, artifactID, 2)
	if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
		t.Fatalf("the stored document = %q, want Bob's paragraph once", stored)
	}
}

// A live write stores the browser edits its room holds unstored in its own transaction
// (Ledger.flushThrough). Where a step refuses that transaction, those edits are not stored, the room
// still holds them and does not fail, so each edit's own append must store it: one that starts after
// the refusal, and one that already waits on the document's advisory lock, which the refusal's
// rollback gives it before the refused write has dropped the version numbers it had in flight, the
// numbers that append then takes.
func TestABrowserEditThatARefusedWriteFlushedIsStoredByItsOwnAppend(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		queued bool
	}{
		{name: "an append that starts after the refusal"},
		{name: "an append queued behind the refused write", queued: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			service.hooks = newTestHooks()
			seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
			ctx := context.Background()
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			waitForLandedAppends(t, service, artifactID)
			if err := service.HoldRoomPersistence(artifactID, time.Hour); err != nil {
				t.Fatalf("hold the room's appends: %v", err)
			}
			testcleanup.Add(t, func() { service.hooks.releasePersistenceHold(artifactID) })
			typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, appendBlocks(t, "Bob's paragraph.\n"))
			testwait.Until(t, "Bob's edit to be handed to the room's persistence and held there", func() (int, bool) {
				return 0, !service.hasPendingUpdates(artifactID) && service.hasDurableAppend(artifactID)
			})

			joined, ledger := service.Join(ctx, beginRefusedAtItsStep(t, service))
			defer ledger.Discard()
			if _, err := service.ApplyOps(joined, artifactID, []model.EditOp{
				{Op: "insert", Markdown: "Agent's paragraph.", After: "Second."},
			}, model.Actor{Kind: "session", ID: "agent-session"}, nil); err != nil {
				t.Fatalf("an agent's edit into the resident room: %v", err)
			}
			if flush := ledger.flushFor(artifactID); flush == nil || len(flush.versions) == 0 {
				t.Fatal("the agent's write stored no edit of the room with its own, so nothing here is tested")
			}
			if row.queued {
				service.hooks.releasePersistenceHold(artifactID)
				waitForLockWait(t, ctx, service.store, "%pg_advisory_xact_lock%", nil)
			}
			if err := ledger.Commit(ctx); !errors.As(err, new(*store.BeforeCommitError)) {
				t.Fatalf("the agent's commit answered %v, want the step's refusal", err)
			}
			if !row.queued {
				if stored := storedMarkdown(t, service.store, artifactID); strings.Contains(stored, "paragraph.") {
					t.Fatalf("the refused write stored %q, want neither its own text nor the edit it flushed", stored)
				}
				service.hooks.releasePersistenceHold(artifactID)
			}

			waitForLandedAppends(t, service, artifactID)
			counters, err := service.RoomCounters(artifactID)
			if err != nil {
				t.Fatalf("read the room's counters: %v", err)
			}
			if counters.RoomFailures != 0 {
				t.Fatalf("%d rooms failed around the refused write, want none", counters.RoomFailures)
			}
			stored := storedMarkdown(t, service.store, artifactID)
			if strings.Count(stored, "Bob's paragraph.") != 1 || strings.Contains(stored, "Agent's paragraph.") {
				t.Fatalf("the stored document = %q, want Bob's paragraph once and not the refused write's", stored)
			}
			if waiting := inFlightVersions(residentCursor(t, service, artifactID)); len(waiting) != 0 {
				t.Fatalf("the room's cursor holds %v in flight once its append landed, want none", waiting)
			}
			requireRoomStillWrites(t, service, artifactID, 2)
			if stored := storedMarkdown(t, service.store, artifactID); strings.Count(stored, "Bob's paragraph.") != 1 {
				t.Fatalf("the stored document = %q after the room's next edit, want Bob's paragraph once", stored)
			}
		})
	}
}

func TestASettlementsListedEditIsNotOwedAgainWhenItsHeldAppendLands(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	agent := model.Actor{Kind: "session", ID: "agent-session"}
	bob := model.Actor{Kind: "session", ID: "bob-session"}
	writeThroughLedger(t, service, artifactID, agent, "Agent's paragraph.\n", withoutVersion)
	waitForLandedAppends(t, service, artifactID)
	service.addConnection(artifactID, 1, alice)
	release := holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, appendBlocks(t, "Alice's paragraph.\n"))

	before := latestVersionNumber(t, service, artifactID)
	settleNow(service, artifactID)
	settled := latestVersionNumber(t, service, artifactID)
	if settled != before+1 {
		t.Fatalf("latest version = %d, want %d, the settlement's", settled, before+1)
	}
	if authors := versionAuthors(t, service.store, artifactID, settled); !slices.Equal(authors, []model.Actor{agent, alice}) {
		t.Fatalf("the settlement's version lists %+v, want %+v and %+v", authors, agent, alice)
	}
	stored := storedUpdateCount(t, service.store, artifactID)
	release()
	waitForLandedAppends(t, service, artifactID)
	if after := storedUpdateCount(t, service.store, artifactID); after != stored {
		t.Fatalf("alice's held append left %d stored updates, want %d: the settlement stored her edit", after, stored)
	}
	service.removeConnection(artifactID, 1)

	if err := service.Evict(context.Background(), artifactID); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	restarted, _ := newTestServiceInstance(t, service.store)
	writeThroughLedger(t, restarted, artifactID, bob, "Bob's paragraph.\n", withNamedVersion)
	if authors := latestVersionAuthors(t, restarted, artifactID); !slices.Equal(authors, []model.Actor{bob}) {
		t.Fatalf("the restarted process's version lists %+v, want %+v alone: version %d listed alice", authors, bob, settled)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors = %+v, want none", owed)
	}
}

func TestASettlementWithoutItsRepairsRecordsTheAuthorOfAQuestionThatIsNotStoredYet(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	alice, bob := model.Actor{Kind: "user", ID: "alice"}, model.Actor{Kind: "user", ID: "bob"}
	const question = "Which region goes last?"
	ask := func(question string) string {
		return ":::ask{#reused urgency=\"med\" multiple=\"false\"}\n" + question + "\n:::\n"
	}
	seedServiceText(t, service, artifactID, "First.\n")
	settleCurrentGeneration(t, service, artifactID)
	editAsBrowserPeer(t, service, artifactID, 1, bob, appendBlocks(t, ask("Which region goes first?")))
	editAsBrowserPeer(t, service, artifactID, 1, bob, removeBlockWithID("reused"))
	waitForLandedAppends(t, service, artifactID)
	service.addConnection(artifactID, 2, alice)
	release := holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, func(tree *pmdoc.Node) *pmdoc.Node {
		tree = appendBlocks(t, limitedAsk+"\n"+ask(question))(tree)
		emptyMalformedOption(tree)
		return tree
	})
	if recorded := recordedAskAuthors(t, service.store, artifactID); recorded["reused"] != bob {
		t.Fatalf("the recorded authors before the settlement are %v, want bob for the earlier question", recorded)
	}
	limit := service.roomItemLimit
	service.roomItemLimit = 1
	settleNow(service, artifactID)
	if asked := asksOn(t, service, artifactID); asked != 0 {
		t.Fatalf("the settlement opened %d questions, so its repairs fitted and nothing here is tested", asked)
	}
	if recorded := recordedAskAuthors(t, service.store, artifactID); recorded["reused"] != alice {
		t.Errorf("the recorded authors after the settlement are %v, want alice for the question that she typed", recorded)
	}
	service.roomItemLimit = limit
	release()
	waitForLandedAppends(t, service, artifactID)
	service.removeConnection(artifactID, 2)
	settleCurrentGeneration(t, service, artifactID)
	if author := askAuthorByQuestion(t, service, artifactID, question); author != alice {
		t.Errorf("the question has author %+v, want alice", author)
	}
}

func TestAnUploadClearsOnlyTheEditsItsForkHeld(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}
	bob := model.Actor{Kind: "user", ID: "bob"}
	uploader := model.Actor{Kind: "session", ID: "uploader-session"}
	editAsConnectedPeer(t, service, artifactID, 1, bob, appendBlocks(t, "Bob's paragraph.\n"))
	waitForLandedAppends(t, service, artifactID)

	edited := false
	service.afterForkRead = func(room string) {
		if room != artifactID || edited {
			return
		}
		edited = true
		editAsConnectedPeer(t, service, artifactID, 2, alice, appendBlocks(t, "Alice's paragraph.\n"))
		awaitAppendLandedOrQueued(t, service, artifactID)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the upload: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	const uploaded = "First.\n\nSecond, uploaded.\n"
	if _, err := service.ReplaceText(joined, artifactID, uploaded, uploader, liveDocumentToken(t, service, artifactID)); err != nil {
		t.Fatalf("upload the replacement: %v", err)
	}
	service.afterForkRead = nil
	if !edited {
		t.Fatal("the upload's fork never read the room")
	}
	number := nextVersionNumber(t, service.store, artifactID)
	if _, err := tx.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors) values ($1, $2, $3, $4)
	`, artifactID, number, uploaded, []model.Actor{uploader}); err != nil {
		t.Fatalf("insert the upload's version: %v", err)
	}
	ledger.WroteVersion(artifactID, model.Version{Number: number, Authors: []model.Actor{uploader}})
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the upload: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); slices.Contains(owed, bob) {
		t.Fatalf("pending authors after the upload = %+v, want no bob: his edit was in its fork", owed)
	}

	next := commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "versioner-session"})
	if !slices.Contains(next.Authors, alice) || slices.Contains(next.Authors, bob) {
		t.Fatalf("the version after the upload lists %+v, want alice and not bob", next.Authors)
	}
}

// A settlement writes the block ids it gives into its room before its commit. Where a step refuses
// that commit, nothing stored holds them, and a write that waits for the document's lock behind the
// settlement reads the room next. The room must have failed by then, so that write is refused, not
// stored with the ids. It answers while the refused settlement is held right after its commit
// (holdFailedSettlement) and the failed room before its eviction (holdFailedEviction). The
// document's next version reads as its stored updates replay. Where the commit lands, the queued
// version is stored and reads as they replay.
func TestAVersionQueuedBehindARefusedSettlementHoldsOnlyWhatIsStored(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refused bool
	}{
		{name: "the settlement commits"},
		{name: "a step refuses the settlement", refused: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, service, artifactID := seededChecksDocument(t, "Checks\n\n:::check{#c-first "+firstCheck+"}\n"+firstWords+"\n:::\n")
			service.settle = time.Hour
			copied, err := pmdoc.Parse("A paragraph with the check's id.\n")
			if err != nil {
				t.Fatal(err)
			}
			copied.Children[0].Attrs.BlockID = pmdoc.Some("c-first")
			if err := service.warmLiveDocument(ctx, artifactID); err != nil {
				t.Fatalf("load the room: %v", err)
			}
			typeInRoom(t, service, artifactID, 1, model.Actor{Kind: "user", ID: "bob"}, func(tree *pmdoc.Node) *pmdoc.Node {
				tree.Children = slices.Concat(copied.Children, tree.Children)
				return tree
			})
			waitForLandedAppends(t, service, artifactID)
			evicting, reload := holdFailedEviction(t, service, artifactID)
			failing, releaseSettlement := holdFailedSettlement(t, service, artifactID)
			saved, head := savedVersion(t, database, artifactID), storedHead(t, database, artifactID)

			hold, atStep, release := holdFirst(t, artifactID)
			step := func(context.Context, pgx.Tx) error {
				hold(artifactID)
				if row.refused {
					return errors.New("a step refused the transaction")
				}
				return nil
			}
			state := service.lockState(artifactID)
			generation := state.roomGeneration
			service.unlockState(artifactID, state)
			settled := make(chan settleOutcome, 1)
			go func() {
				settled <- service.settleRoomWithin(store.WithFenceStep(ctx, step), artifactID, generation, false)
			}()
			testwait.Receive(t, "the settlement to reach its step", atStep)
			named := make(chan error, 1)
			go func() {
				named <- joinedWrite(service, func(ctx context.Context) error {
					_, err := service.NamedVersion(ctx, artifactID, "behind the settlement", model.Actor{Kind: "session", ID: "versioner"})
					return err
				})
			}()
			waitForLockWait(t, ctx, database, "%owner_lock%", named)
			release()

			if row.refused {
				testwait.Receive(t, "the refused settlement to drop the versions its commit had in flight", failing)
				if err := testwait.Receive(t, "the version queued behind the refused settlement", named); !errors.Is(err, ErrServiceUnavailable) {
					t.Fatalf("the version queued behind the refused settlement answered %v, want the failed room's refusal", err)
				}
				if service.roomFailure(artifactID) == nil {
					t.Fatal("the room is not failed once its refused settlement dropped the versions that hold the ids")
				}
				if number, stored := savedVersion(t, database, artifactID), storedHead(t, database, artifactID); number != saved || stored != head {
					t.Fatalf("after the refusal the document is at version %d and update %d, want %d and %d as before it", number, stored, saved, head)
				}
				releaseSettlement()
				if outcome := testwait.Receive(t, "the refused settlement to end", settled); !errors.As(outcome.err, new(*store.BeforeCommitError)) {
					t.Fatalf("the settlement ended with %v, want the step's refusal", outcome.err)
				}
				testwait.Receive(t, "the failed room to start its eviction", evicting)
				reload()
				testwait.Until(t, "the failed room to reload", func() (error, bool) {
					err := service.warmLiveDocument(ctx, artifactID)
					return err, err == nil
				})
				settleCurrentGeneration(t, service, artifactID)
			} else {
				if err := testwait.Receive(t, "the version queued behind the settlement", named); err != nil {
					t.Fatalf("the version queued behind the settlement answered %v, want it stored", err)
				}
				outcome := testwait.Receive(t, "the settlement to end", settled)
				if failure := service.roomFailure(artifactID); outcome.err != nil || failure != nil {
					t.Fatalf("the settlement ended with %v and the room failed with %v, want it stored and no failure", outcome.err, failure)
				}
				if storedHead(t, database, artifactID) == head {
					t.Fatal("the settlement gave no block an id, so nothing here is tested")
				}
			}
			markdown, through := latestVersionOf(t, database, artifactID)
			if number, stored := savedVersion(t, database, artifactID), storedHead(t, database, artifactID); number == saved || through != stored {
				t.Fatalf("the document is at version %d of update %d, want one after version %d at its last update, %d", number, through, saved, stored)
			}
			if replay := storedMarkdown(t, database, artifactID); markdown != replay {
				t.Fatalf("the version of update %d reads\n%s\nwant what the document's updates replay to\n%s", through, markdown, replay)
			}
		})
	}
}

func TestADiscardedNamedVersionMarksNothing(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}

	edited := false
	service.afterReadWarm = func(room string) {
		if room != artifactID || edited {
			return
		}
		edited = true
		editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
		awaitAppendLandedOrQueued(t, service, artifactID)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the discarded version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	discarded, err := service.NamedVersion(joined, artifactID, "discarded", model.Actor{Kind: "session", ID: "discarded-session"})
	service.afterReadWarm = nil
	if err != nil {
		t.Fatalf("name the discarded version: %v", err)
	}
	if !slices.Contains(discarded.Version.Authors, alice) {
		t.Fatalf("the discarded version lists %+v, want alice", discarded.Version.Authors)
	}
	ledger.Discard()
	if err := tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the discarded version back: %v", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if owed := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(owed, alice) {
		t.Fatalf("pending authors after the discard = %+v, want alice", owed)
	}

	commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "first-versioner"})
	commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "second-versioner"})
	if listed := countVersionAuthor(t, service.store, artifactID, alice); listed != 1 {
		t.Fatalf("alice is listed on %d versions, want exactly one", listed)
	}
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors = %+v, want none", owed)
	}
}

func TestAnEvictionDuringAVersionsCommitListsItsAuthorOnce(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
	settleCurrentGeneration(t, service, artifactID)
	alice := model.Actor{Kind: "user", ID: "alice"}

	edited := false
	service.afterReadWarm = func(room string) {
		if room != artifactID || edited {
			return
		}
		edited = true
		editAsConnectedPeer(t, service, artifactID, 1, alice, appendBlocks(t, "Alice's paragraph.\n"))
		awaitAppendLandedOrQueued(t, service, artifactID)
	}
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the version: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	named, err := service.NamedVersion(joined, artifactID, "evicted", model.Actor{Kind: "session", ID: "versioner-session"})
	service.afterReadWarm = nil
	if err != nil {
		t.Fatalf("name the version: %v", err)
	}
	if !slices.Contains(named.Version.Authors, alice) {
		t.Fatalf("the version lists %+v, want alice", named.Version.Authors)
	}
	closing := make(chan struct{})
	var closingOnce sync.Once
	removeAwareness := service.srv.beforeClose
	service.srv.beforeClose = func(room string) {
		removeAwareness(room)
		if room == artifactID {
			closingOnce.Do(func() { close(closing) })
		}
	}
	evicted := make(chan error, 1)
	go func() { evicted <- service.Evict(context.Background(), artifactID) }()
	testwait.Receive(t, "the eviction to reach the room's close", closing)
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit the version: %v", err)
	}
	if err := testwait.Receive(t, "the eviction to finish", evicted); err != nil {
		t.Fatalf("evict the room: %v", err)
	}
	waitFor(t, 30*time.Second, "alice's append to land", func() bool {
		return !service.hasDurableAppend(artifactID) && !service.hasPendingUpdates(artifactID)
	})
	if owed := pendingAuthorRows(t, service.store, artifactID); len(owed) != 0 {
		t.Fatalf("pending authors after the commit = %+v, want none: the version listed alice", owed)
	}
	commitNamedVersion(t, service, artifactID, model.Actor{Kind: "session", ID: "next-versioner"})
	if listed := countVersionAuthor(t, service.store, artifactID, alice); listed != 1 {
		t.Fatalf("alice is listed on %d versions, want exactly one", listed)
	}
}
