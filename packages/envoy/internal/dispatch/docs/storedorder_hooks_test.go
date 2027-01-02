//go:build testhooks

package docs

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestStoredOrderSettlementOverAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	if _, err := joinedApplyOps(service, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, agent."}}, storedOrderAgent, nil); err != nil {
		t.Fatalf("agent's edit: %v", err)
	}
	var release func()
	service.afterSettleLock = onFirst(artifactID, func() {
		release = holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	})
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	service.afterSettleLock = nil
	if release == nil {
		t.Fatal("the settlement never reached its lock")
	}
	release()
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", after, before+1)
	}
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderEditAfterTheForkReadIsNotInTheWritesVersion(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	_, token, err := service.TextWithToken(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the document token: %v", err)
	}
	service.addConnection(artifactID, 1, storedOrderBob)
	service.afterForkRead = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	if err := joinedWrite(service, func(ctx context.Context) error {
		if _, err := service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "replace", Find: "First.", With: "First, agent."}}, storedOrderAgent, &model.EditPrecondition{Document: token}); err != nil {
			return err
		}
		_, err := service.NamedVersion(ctx, artifactID, "agent's version", storedOrderAgent)
		return err
	}); err != nil {
		t.Fatalf("agent's edit and version: %v", err)
	}
	service.afterForkRead = nil
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderEditAfterTheForkReadIntoADeletedParagraph(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	service.addConnection(artifactID, 1, storedOrderBob)
	service.afterForkRead = onFirst(artifactID, func() {
		editAsPeer(t, service, artifactID, replaceRun("Second.", "Second, bob."))
	})
	_, err := joinedReplaceText(service, artifactID, "First.\n", storedOrderAgent)
	service.afterForkRead = nil
	if changing, refused := errors.AsType[*ErrBlockChanging](err); !refused || changing.Words != "Second." {
		t.Fatalf("the replacement beside bob's edit of the paragraph that it removes: %v, want it refused", err)
	}
	waitForLandedAppends(t, service, artifactID)
	if stored, want := storedMarkdown(t, service.store, artifactID), "First.\n\nSecond, bob.\n"; stored != want {
		t.Errorf("the stored document reads %q, want %q", stored, want)
	}
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderEditBetweenCommitAndPublishIntoADeletedParagraph(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	removeSecondUnderBob(t, service, artifactID, &service.afterLiveCommit)
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderSnapshotOverAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	alice := model.Actor{Kind: "user", ID: "alice"}
	if _, err := joinedReplaceText(service, artifactID, "First, alice.\n\nSecond.\n", alice); err != nil {
		t.Fatalf("alice's edit: %v", err)
	}
	service.addConnection(artifactID, 1, storedOrderBob)
	ctx := context.Background()
	tx, err := service.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin snapshot transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	joined, ledger := service.Join(ctx, tx)
	defer ledger.Discard()
	var release func()
	service.afterCaptureAuthorsTake = onFirst(artifactID, func() {
		release = holdPeerEdit(t, service, artifactID, &service.afterCreditUpdate, replaceRun("Second.", "Second, bob."))
	})
	snapshot, err := service.SnapshotVersion(joined, artifactID, alice)
	if err != nil {
		t.Fatalf("snapshot document: %v", err)
	}
	if !snapshot.Wrote || release == nil {
		t.Fatalf("snapshot = %#v, release=%t, want a version and the author-to-copy window", snapshot, release != nil)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatalf("commit snapshot: %v", err)
	}
	service.afterCaptureAuthorsTake = nil
	release()
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderTwoBrowsersOutOfOrder(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	head := func() persistence.Version {
		version, err := service.persistence.Head(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("read the stored head: %v", err)
		}
		return version
	}
	before := head()
	releaseFirst := holdPeerEdit(t, service, artifactID, &service.beforeObserveUpdate, replaceRun("Second.", "Second, bob."))
	editAsPeer(t, service, artifactID, replaceRun("bob", "bob and carol"))
	waitFor(t, roomWait(t), "the second peer's update to be stored", func() bool { return head() > before })
	releaseFirst()
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderRemeasuredClassMovesCreditAndSettlement(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	removeSecondUnderBob(t, service, artifactID, &service.afterLiveCommit)
	before := latestVersionNumber(t, service, artifactID)
	settleCurrentGeneration(t, service, artifactID)
	if after := latestVersionNumber(t, service, artifactID); after != before+1 {
		t.Fatalf("latest version = %d, want the settlement's version %d", after, before+1)
	}
	if authors := latestVersionAuthors(t, service, artifactID); !slices.Equal(authors, []model.Actor{storedOrderAgent}) {
		t.Errorf("the settlement's version names %+v, want the agent alone: bob's stored update changes nothing", authors)
	}
	assertStoredOrder(t, service, artifactID)
}

func TestStoredOrderSettlementStampOverAnUnstoredEdit(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	first := liveTree(t, service, artifactID).Children[0].ID()
	if first == "" {
		t.Fatal("the document's first block has no id to repeat")
	}
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob,
		appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
	awaitHeldAppend(t, entered)

	settleNow(service, artifactID)
	stored := persistedProofTree(t, service.store, artifactID)
	if repairs := pmdoc.BlockIDRepairCount(stored); len(stored.Children) != 3 || repairs != 0 {
		t.Fatalf("the settlement stored %d blocks that need %d ids, want bob's paragraph stored under an id of its own", len(stored.Children), repairs)
	}
	release()
	if report := assertStoredOrder(t, service, artifactID); report.UpdatesChecked == 0 {
		t.Fatal("the check compared no update, so a clean result means nothing")
	}
}

func TestStoredOrderSettlementDoesNotStoreTheRoomsCommittedEditTwice(t *testing.T) {
	t.Parallel()
	service, artifactID := storedOrderService(t)
	window := holdBatchWindow(t, service, artifactID)

	first := liveTree(t, service, artifactID).Children[0].ID()
	if first == "" {
		t.Fatal("the document's first block has no id to repeat")
	}
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob,
		appendBlockWithCraftedID(t, "A paragraph repeating the first block's id.\n", first))
	testwait.Receive(t, "bob's batch to read its run", window.measured)

	state := service.lockState(artifactID)
	generation := state.roomGeneration
	service.unlockState(artifactID, state)
	settled := make(chan error, 1)
	go func() { settled <- service.settleRoomWithin(context.Background(), artifactID, generation, false).err }()
	waitForLockWait(t, context.Background(), service.store, "%pg_advisory_xact_lock%", settled)
	window.releaseMeasure()
	edit := testwait.Receive(t, "bob's edit to commit, which opens the window it is held in", window.committed)
	waitForResolutionWaiters(t, service, artifactID, 1, settled)
	window.releaseCommit()
	if err := testwait.Receive(t, "the settlement to return once the worker was released", settled); err != nil {
		t.Fatalf("the settlement failed: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(persistedProofTree(t, service.store, artifactID)); repairs != 0 {
		t.Fatalf("the stored document still needs %d block ids, so the settlement stored no stamp and this test proves nothing", repairs)
	}

	var update []byte
	if err := service.store.Pool.QueryRow(context.Background(),
		`select update from doc_updates where artifact_id = $1 and version = $2`, artifactID, int64(edit)).Scan(&update); err != nil {
		t.Fatalf("read the update the room's worker stored: %v", err)
	}
	var rows int
	if err := service.store.Pool.QueryRow(context.Background(),
		`select count(*) from doc_updates where artifact_id = $1 and update = $2`, artifactID, update).Scan(&rows); err != nil {
		t.Fatalf("count the rows holding bob's edit: %v", err)
	}
	if rows != 1 {
		t.Errorf("bob's edit is stored in %d rows, want 1: the settlement read the room's queue before it held the document's lock", rows)
	}
	checked := assertStoredOrder(t, service, artifactID)
	if checked.UpdatesChecked == 0 {
		t.Fatal("the check compared no update, so a clean result means nothing")
	}
}
