package docs

import (
	"context"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// editDocTree makes a tree change in doc itself, as pmdoc.Update writes it: the same writer an
// operation of a write and a browser's edit both go through, so an edit predicted on a scratch
// copy leaves the items the write's own operation leaves.
func editDocTree(t *testing.T, doc *crdt.Doc, edit func(*pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	tree, err := treeOf(doc)
	if err != nil {
		t.Fatalf("read the document to edit: %v", err)
	}
	fragment := doc.GetXmlFragment(fragmentName)
	var editErr error
	doc.Transact(func(txn *crdt.Transaction) { editErr = pmdoc.Update(txn, fragment, edit(tree)) })
	if editErr != nil {
		t.Fatalf("make the edit: %v", editErr)
	}
}

// applyParked applies update to the room as a browser's update reaches it, and fails the test
// unless the room parked it: the row needs an update waiting on items the room does not hold.
func applyParked(t *testing.T, room *crdt.Doc, update []byte) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(room, update, "peer"); err != nil {
		t.Fatalf("apply the browser's update to the room: %v", err)
	}
	if pending := room.PendingStats(); pending.Items == 0 && pending.DeleteRanges == 0 {
		t.Fatal("the room parked nothing of the browser's update, so this row holds no parked edit")
	}
}

// boundedContext is a context of its own that gives up after within, so a row that waits for a
// lock no one lets go of fails by name rather than holding the package's test binary.
func boundedContext(t *testing.T, within time.Duration) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	testcleanup.Add(t, cancel)
	return ctx
}
