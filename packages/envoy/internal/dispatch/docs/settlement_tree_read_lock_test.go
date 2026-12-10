package docs

import (
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/testwait"
)

// treePoint reads the live room inside one live-document read (crdt.Doc.View,
// pmdoc.ReadOwnedInView), which holds the document's read lock, so a room committing while a
// settlement reads it is serialised.
//
// This test drives one goroutine committing to the room and draining the commits while another
// reads the tree, so -race reports any unlocked read of the live document.
func TestTheSettlementTreeReadWalksTheRoomUnderItsReadLock(t *testing.T) {
	t.Parallel()
	service := &Service{}
	live := newDocumentCopy()
	if err := crdt.ApplyUpdateV1(live, newProofHistory(t, 1).write("## Heading\n\nThe paragraph the room types into.\n"), nil); err != nil {
		t.Fatalf("load the room: %v", err)
	}
	rendering := benchmarkRendering(t, service, "room", live)
	typeIntoLastParagraph(t, live, "first ")
	rendering.observe()

	// The keystrokes run without the test's helpers, which call t.Fatal, since this goroutine is
	// not the test's own.
	target := lastParagraphText(t, live)
	const rounds = 200
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for range rounds {
			live.Transact(func(txn *crdt.Transaction) { target.Insert(txn, 0, "x", nil) })
			rendering.observe()
		}
	}()
	for range rounds {
		if _, _, _, err := service.treePoint("room", live); err != nil {
			t.Errorf("the tree read of a room committing beside it answered %v", err)
			break
		}
	}
	testwait.Returns(t, "the room's commits and the replica's observations of them to finish", wg.Wait)
}
