//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// Settlement is a transaction too: it holds the document's advisory lock while it stamps block
// ids into the room, so a room that fails in that window fails the settlement rather than
// holding it until an eviction that waits for its lock. The reloaded room settles as ever.
func TestASettlementHoldingTheRoomLockFailsFastOnItsFailedRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := lockOrderServiceFor(t, database)
	service.settleSeams.afterSettleLock = func(room string) {
		service.failRoom(room, errors.New("injected room failure"))
	}
	settled := make(chan struct{})
	go func() {
		service.settleRoom(artifactID, 0)
		close(settled)
	}()
	select {
	case <-settled:
	case <-time.After(recoveryBound):
		t.Fatal("a settlement holding the document's lock waited for its failed room's recovery")
	}
	awaitRecovered(t, service, artifactID)

	service.settleSeams.afterSettleLock = nil
	settleCurrentGeneration(t, service, artifactID)
	loaded, err := NewPgVersioned(database).Load(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("load settled document: %v", err)
	}
	doc := crdt.New()
	if err := crdt.ApplyUpdateV1(doc, loaded.Update, nil); err != nil {
		t.Fatalf("decode settled document: %v", err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read settled document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		t.Fatalf("the reloaded room's settlement left %d unstamped blocks", repairs)
	}
}
