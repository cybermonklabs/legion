package docs

import (
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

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
<<<<<<< ours
||||||| base

// A page update that carries a block its Yjs client added and then deleted, as a reconnect's
// SyncStep2 does to a room that lacks that block, inserts nothing: the page update check refuses
// only what an update inserts, and such an update applies with no refusal and no close. A browser
// page's Y.Doc collects what other clients deleted at once, and what its own edits deleted once
// the server answers them (proof-editor's transport.ts, gcFilter), so it carries such a block as
// deleted content.
func TestAPageUpdateCarryingACollectedDeletedBlockApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, seed, parent string
		gc, step2, value   bool
	}{
		{name: "collected paragraph at the top level in an Update", gc: true},
		{name: "collected paragraph at the top level in a SyncStep2", gc: true, step2: true},
		{name: "collected paragraph in a requirement in an Update", parent: "requirement", gc: true},
		{name: "collected paragraph in an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", gc: true, step2: true},
		{name: "uncollected paragraph at the top level in an Update"},
		{name: "uncollected paragraph in a requirement in a SyncStep2", parent: "requirement", step2: true},
		{name: "collected replaced attribute value of an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", gc: true, step2: true, value: true},
		{name: "uncollected replaced attribute value of an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", step2: true, value: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, row.seed)
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			var update []byte
			if row.value {
				update = collectedAttributeUpdate(t, state, row.gc)
			} else {
				update = collectedDeletedBlockUpdate(t, state, row.parent, row.gc)
			}
			collected := false
			for _, content := range insertedUnder(t, state, update, row.parent) {
				if _, ok := content.(*crdt.ContentDeleted); ok {
					collected = true
				}
			}
			if collected != row.gc {
				t.Fatalf("the update carries deleted content under %q as collected content: %t, want %t", row.parent, collected, row.gc)
			}
			if row.step2 {
				page.sendSync(encodeSyncStep2Update(update))
			} else {
				page.sendSync(ygsync.EncodeUpdate(update))
			}
			page.readTheAnswers("the room's answer to the page's update")
			if last := len(page.statuses) - 1; page.ended != nil || page.statuses[last] != 1 {
				t.Fatalf("the room refused an update that inserts nothing: statuses %v, close %v, stateless %q, log %s",
					page.statuses, page.ended, page.stateless, logs.Lines("dispatch: refuse"))
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
			waitForLandedAppends(t, s, room)
			if !pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room does not hold the update")
			}
		})
	}
}
=======

func TestAPageUpdateCarryingACollectedDeletedBlockApplies(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, seed, parent string
		gc, step2, value   bool
	}{
		{name: "collected paragraph at the top level in an Update", gc: true},
		{name: "collected paragraph at the top level in a SyncStep2", gc: true, step2: true},
		{name: "collected paragraph in a requirement in an Update", parent: "requirement", gc: true},
		{name: "collected paragraph in an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", gc: true, step2: true},
		{name: "uncollected paragraph at the top level in an Update"},
		{name: "uncollected paragraph in a requirement in a SyncStep2", parent: "requirement", step2: true},
		{name: "collected replaced attribute value of an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", gc: true, step2: true, value: true},
		{name: "uncollected replaced attribute value of an ask in a SyncStep2", seed: ":::ask{#ask}\nQuestion?\n:::\n", parent: "ask", step2: true, value: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, row.seed)
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			var update []byte
			if row.value {
				update = collectedAttributeUpdate(t, state, row.gc)
			} else {
				update = collectedDeletedBlockUpdate(t, state, row.parent, row.gc)
			}
			collected := false
			for _, content := range insertedUnder(t, state, update, row.parent) {
				if _, ok := content.(*crdt.ContentDeleted); ok {
					collected = true
				}
			}
			if collected != row.gc {
				t.Fatalf("the update carries deleted content under %q as collected content: %t, want %t", row.parent, collected, row.gc)
			}
			if row.step2 {
				page.sendSync(encodeSyncStep2Update(update))
			} else {
				page.sendSync(ygsync.EncodeUpdate(update))
			}
			page.readTheAnswers("the room's answer to the page's update")
			if last := len(page.statuses) - 1; page.ended != nil || page.statuses[last] != 1 {
				t.Fatalf("the room refused an update that inserts nothing: statuses %v, close %v, stateless %q, log %s",
					page.statuses, page.ended, page.stateless, logs.Lines("dispatch: refuse"))
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
			waitForLandedAppends(t, s, room)
			if !pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room does not hold the update")
			}
		})
	}
}
>>>>>>> theirs
