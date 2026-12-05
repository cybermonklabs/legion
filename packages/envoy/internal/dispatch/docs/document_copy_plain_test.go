//go:build !race

// This file holds the settlement that stamps more blocks than ygo's default pending queue of
// 100,000, which the race build does not compile. The regression is an update of more items than
// that queue holds, so the test cannot stamp fewer blocks, and under the race detector it grew the
// binary by about 2.7 GB (envoy-go-race-docs job 137302424274, whose memory sampler ran it alone).
// The test starts no goroutine of its own: the settlement runs once, on its goroutine. The
// settlement's concurrent paths stay under the detector in the package's other settlement tests.
// envoy-go-race-impossible's step "Test what the race build cannot run at all or at full size"
// runs it at full size.

package docs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// A settlement stamps a block id on every block that lacks one, in one update it broadcasts to the
// room's peers and appends to the store. The stamp of a block the document already holds leans on
// that block, so the update decoded alone parks one item per stamp, more than ygo's default queue
// of 100,000 here, which the test holds by decoding the stamp alone. The store's check of it reads
// the item count its header declares rather than decoding it (refuseUpdateItemCap), and ygo's
// check of the broadcast takes no pending queue (reearth/ygo#268, in the pinned fork); a decode of
// it at ygo's default queue refuses it, which fails the room on every reload, and the document is
// never stamped.
func TestASettlementStampsMoreBlocksThanYgosDefaultQueue(t *testing.T) {
	// Not parallel: run alone with no race detector it peaked at 1,948,600 KiB resident (a gVisor
	// pod), and beside the package's other tests it would add that heap to theirs.
	service, artifactID := newTestService(t)
	// The settlement runs below, once, on the test's own goroutine.
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, "before")
	ctx := context.Background()
	const blocks = 150_000
	// The room's state before the settlement, so the stamp is what the stored history holds past it.
	var unstamped crdt.StateVector
	if err := service.srv.Apply(ctx, artifactID, func(doc *crdt.Doc, transact func(func(*crdt.Transaction))) {
		fragment := doc.GetXmlFragment(fragmentName)
		transact(func(txn *crdt.Transaction) {
			for range blocks {
				fragment.InsertElement(txn, 0, crdt.NewYXmlElement("paragraph"))
			}
		})
		unstamped = doc.StateVector()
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
	if stamped, err := service.Blocks(ctx, artifactID); err != nil || len(stamped) != blocks+1 {
		t.Fatalf("the settled document has %d blocks with ids (%v), want %d", len(stamped), err, blocks+1)
	}
	stored, err := NewPgVersioned(service.store).Load(ctx, artifactID)
	if err != nil {
		t.Fatalf("load the stored history: %v", err)
	}
	durable := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(durable, stored.Update, nil); err != nil {
		t.Fatalf("decode the stored history: %v", err)
	}
	tree, err := treeOf(durable)
	if err != nil {
		t.Fatalf("read the stored document: %v", err)
	}
	if repairs := pmdoc.BlockIDRepairCount(tree); repairs != 0 {
		t.Fatalf("the stored document still needs %d block-id repairs", repairs)
	}
	// The stamp is what the stored history holds past the room's state before the settlement:
	// decoded alone at ygo's default queue it parks one item per block it stamps, and is refused.
	if err := crdt.ApplyUpdateV1(crdt.New(), crdt.EncodeStateAsUpdateV1(durable, unstamped), nil); err == nil {
		t.Fatal("ygo's default pending queue took the settlement's stamp; this test no longer reaches the queue")
	}
}
