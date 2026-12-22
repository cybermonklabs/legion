//go:build !race

// This file holds the settlement that stamps more blocks than ygo's default pending queue of
// 100,000, which the race build does not compile. The regression is an update of more items than
// that queue holds, so the test cannot stamp fewer blocks, and under the race detector it grew the
// binary by about 2.7 GB (envoy-go-race-docs job 137302424274, whose memory sampler ran it alone).
// The test starts no goroutine of its own: the settlement runs once, on its goroutine. The
// settlement's concurrent paths stay under the detector in the package's other settlement tests.
// docs_norace_settlement_test runs it at full size.

package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A settlement stamps a block id on every block that lacks one, in one update it broadcasts to the
// room's peers and appends to the store. The stamp of a block the document already holds leans on
// that block, so the update decoded alone parks one item per stamp, more than ygo's default queue
// of 100,000 here. The store's check of it reads the item count its header declares rather than
// decoding it (refuseUpdateItemCap), and ygo's check of the broadcast takes no pending queue
// (reearth/ygo#268, in the pinned fork); a decode of it at ygo's default queue refuses it, which
// fails the room on every reload, and the document is never stamped.
//
//nolint:paralleltest // run alone with no race detector it peaked at 1,948,600 KiB resident (a gVisor pod), and beside the package's other tests it would add that heap to theirs.
func TestASettlementStampsMoreBlocksThanYgosDefaultQueue(t *testing.T) {
	service, artifactID := newTestService(t)
	// The settlement runs below, once, on the test's own goroutine.
	service.settle = stagedAhead
	holdRoomsResident(t, service)
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	const blocks = 100_001 // Each stamp parks one item in a new decoder with a 100,000-item queue.
	if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			for range blocks {
				fragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
			}
		})
	}); err != nil {
		t.Fatalf("write %d paragraphs without block ids: %v", blocks, err)
	}
	versions := func() (count int) {
		t.Helper()
		if err := service.store.Pool.QueryRow(ctx, `select count(*) from artifact_versions where artifact_id = $1`, artifactID).Scan(&count); err != nil {
			t.Fatalf("count document versions: %v", err)
		}
		return count
	}
	before := versions()

	settleCurrentGeneration(t, service, artifactID)
	if err := service.roomFailure(artifactID); err != nil {
		t.Fatalf("the settlement failed the room: %v", err)
	}
	if after := versions(); after != before+1 {
		t.Fatalf("the settlement wrote %d versions, want 1", after-before)
	}
	if service.srv.GetDoc(artifactID) == nil {
		t.Fatal("the settled room is not resident, so its blocks would be read from the store")
	}
	if stamped, err := service.Blocks(ctx, artifactID); err != nil || len(stamped) != blocks+1 {
		t.Fatalf("the settled document has %d blocks with ids (%v), want %d", len(stamped), err, blocks+1)
	}
	persist := testVersioned(t, service.store)
	head, err := persist.Head(ctx, artifactID)
	if err != nil {
		t.Fatalf("read the settled document's head: %v", err)
	}
	// Eviction must not supply a stamp the settlement failed to persist.
	if err := service.Evict(testwait.Context(t), artifactID); err != nil {
		t.Fatalf("evict the settled room: %v", err)
	}
	stored, err := persist.LoadDocument(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	if got := stored.Stamp.Version; got != int64(head) {
		t.Fatalf("eviction moved the stored head from %d to %d", head, got)
	}
	tree, err := treeOf(stored.Doc)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		t.Fatalf("the stored document still needs %d block-id repairs", repairs)
	}
}
