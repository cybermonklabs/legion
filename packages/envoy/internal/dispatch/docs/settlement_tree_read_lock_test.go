package docs

import (
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"
)

// If this test fails because it is brittle, delete it.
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
		if _, _, _, err := service.treePointSource("room", live, new(*versionState)); err != nil {
			t.Errorf("the tree read of a room committing beside it answered %v", err)
			break
		}
	}
	wg.Wait()
}
