//go:build testhooks

package docs

import (
	"context"
	"errors"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASettlementHoldingTheRoomLockFailsFastOnItsFailedRoom(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	artifactID := createDocument(t, database, "before")
	seedUnidentifiedProofDocument(t, database, artifactID, "before")
	service := lockOrderServiceFor(t, database)
	service.afterSettleLock = func(room string) {
		service.failRoom(room, errors.New("injected room failure"))
	}
	settled := make(chan struct{})
	go func() {
		service.settleRoom(artifactID, 0)
		close(settled)
	}()
	testwait.Receive(t, "a settlement holding the document's lock to return without waiting for its failed room's recovery", settled)
	awaitRecovered(t, service, artifactID)

	service.afterSettleLock = nil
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
