package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// collectedDeletedBlockUpdate is what a Yjs client sends a room that lacks a paragraph the client
// holds as added and then deleted: the client's state from the room's state vector on, as a
// provider's SyncStep2 answers a room's SyncStep1. A document that collects deleted content (gc,
// on by default in Yjs and in ygo) carries that paragraph as deleted content with no type
// (crdt.ContentDeleted); one that does not carries it as a deleted element. parent names the
// element the paragraph was added to, "" for the document fragment.
func collectedDeletedBlockUpdate(t *testing.T, state []byte, parent string, gc bool) []byte {
	t.Helper()
	writer := newDocumentCopy(crdt.WithClientID(830), crdt.WithGC(gc))
	testcleanup.Add(t, writer.Destroy)
	if err := decodeStoredState(writer, state); err != nil {
		t.Fatal(err)
	}
	roomState := writer.StateVector()
	fragment := writer.GetXmlFragment(fragmentName)
	var element *crdt.YXmlElement
	if parent != "" {
		element = elementOfType(t, fragment, parent)
	}
	docspeer.Transact(writer, func(tx *crdt.Transaction) {
		if element == nil {
			fragment.InsertElement(tx, fragment.Len(), crdt.NewYXmlElement("paragraph"))
		} else {
			element.InsertElement(tx, element.Len(), crdt.NewYXmlElement("paragraph"))
		}
	})
	docspeer.Transact(writer, func(tx *crdt.Transaction) {
		if element == nil {
			fragment.Delete(tx, fragment.Len()-1, 1)
		} else {
			element.Delete(tx, element.Len()-1, 1)
		}
	})
	return crdt.EncodeStateAsUpdateV1(writer, roomState)
}

// collectedAttributeUpdate is what a Yjs client sends a room that lacks two values the client set
// in turn on the attribute urgency of the document's ask: the first value, which the second
// replaced, is deleted, and a document that collects deleted content carries it as deleted content
// (crdt.ContentDeleted) under that key.
func collectedAttributeUpdate(t *testing.T, state []byte, gc bool) []byte {
	t.Helper()
	writer := newDocumentCopy(crdt.WithClientID(830), crdt.WithGC(gc))
	testcleanup.Add(t, writer.Destroy)
	if err := decodeStoredState(writer, state); err != nil {
		t.Fatal(err)
	}
	roomState := writer.StateVector()
	ask := elementOfType(t, writer.GetXmlFragment(fragmentName), "ask")
	for _, value := range []string{"high", "med"} {
		docspeer.Transact(writer, func(tx *crdt.Transaction) { ask.SetAttributeValue(tx, "urgency", value) })
	}
	return crdt.EncodeStateAsUpdateV1(writer, roomState)
}

// insertedUnder applies update in a judged apply to a copy of state, and answers the content of
// each item the apply inserted directly under the node of type parent ("" for the fragment), as
// the page update check's view (crdt.ApplyView.Inserted) gives it.
func insertedUnder(t *testing.T, state, update []byte, parent string) []any {
	t.Helper()
	items := insertedItemsUnder(t, state, update, func(scratch *crdt.Doc) crdt.SharedType {
		fragment := scratch.GetXmlFragment(fragmentName)
		if parent != "" {
			return elementOfType(t, fragment, parent)
		}
		return fragment
	})
	if len(items) == 0 {
		return nil
	}
	contents := make([]any, len(items))
	for i, item := range items {
		contents[i] = item.Content
	}
	return contents
}

// insertedItemsUnder answers the items a judged apply of update inserts directly under the
// shared type targetOf finds in a copy of state, as crdt.ApplyView.Inserted gives them.
func insertedItemsUnder(t *testing.T, state, update []byte, targetOf func(*crdt.Doc) crdt.SharedType) []crdt.InsertedItem {
	t.Helper()
	scratch := newDocumentCopy(crdt.WithClientID(831))
	testcleanup.Add(t, scratch.Destroy)
	if err := decodeStoredState(scratch, state); err != nil {
		t.Fatal(err)
	}
	target := targetOf(scratch)
	judged := &struct{ _ byte }{}
	var items []crdt.InsertedItem
	scratch.SetJudgedOrigins(func(origin any) bool { return origin == judged })
	scratch.SetApplyCheck(func(_ any, view *crdt.ApplyView) error {
		items = append(items, view.Inserted(target)...)
		return nil
	})
	if err := crdt.ApplyUpdateV1(scratch, update, judged); err != nil {
		t.Fatal(err)
	}
	return items
}
