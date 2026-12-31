//go:build testhooks

package docs

import (
	"context"
	"slices"
	"testing"

	"github.com/reearth/ygo/persistence"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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
	removeSecondUnderBob(t, service, artifactID, &service.afterForkRead)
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
	removeSecondUnderBob(t, service, artifactID, &service.afterForkRead)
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
