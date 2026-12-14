package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// renderedState is the markdown an encoded document state renders.
func renderedState(t *testing.T, state []byte) string {
	t.Helper()
	doc := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(doc, state, nil); err != nil {
		t.Fatalf("decode the read state: %v", err)
	}
	markdown, err := renderDocument(doc)
	if err != nil {
		t.Fatalf("render the read state: %v", err)
	}
	return markdown
}

// Bob's update is in the room and its append is held before the store. A joined transaction reads
// the room at an exact point and flushes through it: Bob's update is stored in that transaction,
// with his credit, and his held append, once released, stores nothing. The update is stored once,
// and the stored history replays.
func TestAFlushStoresTheRoomsHeldUpdateOnceWithItsCredit(t *testing.T) {
	t.Parallel()
	service, artifactID, entered, release := heldAppendService(t)
	before := storedUpdateCount(t, service.store, artifactID)
	editAsConnectedPeer(t, service, artifactID, 1, storedOrderBob, replaceRun("Second.", "Second, bob."))
	awaitHeldAppend(t, entered)
	live := service.srv.GetDoc(artifactID)
	var state []byte
	var point roomPoint
	if err := joinedWrite(service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := lockDocumentRoom(ctx, tx, artifactID); err != nil {
			return err
		}
		var err error
		if state, point, _, err = service.readPoint(artifactID, live); err != nil {
			return err
		}
		ledger := ledgerFrom(ctx)
		if err := ledger.flushThrough(ctx, tx, artifactID, point); err != nil {
			return err
		}
		// A second flush through the same point stores nothing again.
		return ledger.flushThrough(ctx, tx, artifactID, point)
	}); err != nil {
		t.Fatalf("flush the room in a joined transaction: %v", err)
	}
	if point.seq == 0 || point.cursor != service.cursorOf(live) {
		t.Fatalf("read point = %+v, want a position in the resident room instance", point)
	}
	if markdown := renderedState(t, state); !strings.Contains(markdown, "Second, bob.") {
		t.Fatalf("the read state renders %q, want Bob's edit in it", markdown)
	}
	if stored := storedUpdateCount(t, service.store, artifactID); stored != before+1 {
		t.Fatalf("the flush left %d stored updates, want %d: Bob's update, once", stored, before+1)
	}
	// The commit took the flushed version into the instance Bob's update was made in.
	head, err := service.persistence.Head(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the stored head: %v", err)
	}
	if at := point.cursor.heldThrough(); at != int64(head) {
		t.Fatalf("the room's cursor stands at %d after the flush committed, want the head, %d", at, head)
	}
	if authors := pendingAuthorRows(t, service.store, artifactID); !slices.Contains(authors, storedOrderBob) {
		t.Fatalf("the document's pending authors after the flush = %v, want %v among them", authors, storedOrderBob)
	}
	release()
	waitForLandedAppends(t, service, artifactID)
	if stored := storedUpdateCount(t, service.store, artifactID); stored != before+1 {
		t.Fatalf("Bob's held append left %d stored updates, want %d: the flush stored it already", stored, before+1)
	}
	assertStoredOrder(t, service, artifactID)
}
