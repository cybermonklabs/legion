package docs

import (
	"context"
	"testing"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func copyPageDocument(t *testing.T, state []byte, client crdt.ClientID) *crdt.Doc {
	t.Helper()
	doc := newDocumentCopy(crdt.WithClientID(client))
	testcleanup.Add(t, doc.Destroy)
	if len(state) > 0 {
		if err := decodeStoredState(doc, state); err != nil {
			t.Fatal(err)
		}
	}
	return doc
}

func elementOfType(t *testing.T, fragment *crdt.YXmlFragment, typ string) *crdt.YXmlElement {
	t.Helper()
	element := findElement(fragment, typ)
	if element == nil {
		t.Fatalf("fixture has no %s", typ)
	}
	return element
}

// findElement is a live element of type typ at any depth of fragment, nil where it holds none.
func findElement(fragment *crdt.YXmlFragment, typ string) *crdt.YXmlElement {
	var pending []*crdt.YXmlFragment
	pending = append(pending, fragment)
	for len(pending) > 0 {
		current := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		for _, child := range current.Children() {
			if element, ok := child.(*crdt.YXmlElement); ok {
				if element.NodeName == typ {
					return element
				}
				pending = append(pending, &element.YXmlFragment)
			}
		}
	}
	return nil
}

func firstPageText(t *testing.T, fragment *crdt.YXmlElement) *crdt.YXmlText {
	t.Helper()
	text := crafted.FirstText(&fragment.YXmlFragment)
	if text == nil {
		t.Fatal("fixture has no text")
	}
	return text
}

const pageCheckSeed = "Earlier.\n\n:::requirement{#requirement}\nRequired.\n:::\n\n:::check{#check}\nChecked.\n:::\n"

type pageCheckRow struct {
	name, seed string
	change     func(*testing.T, *crdt.Doc) []byte
	decoder    bool
}

func pageChange(change func(*testing.T, *crdt.Doc, *crdt.Transaction)) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { change(t, doc, tx) })
	}
}

func pageChild(parent, child string) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		fragment := doc.GetXmlFragment(fragmentName)
		var element *crdt.YXmlElement
		if parent != "" {
			element = elementOfType(t, fragment, parent)
		}
		return docspeer.Transact(doc, func(tx *crdt.Transaction) {
			if element == nil {
				fragment.InsertElement(tx, fragment.Len(), crdt.NewYXmlElement(child))
			} else {
				element.InsertElement(tx, element.Len(), crdt.NewYXmlElement(child))
			}
		})
	}
}

func pageAttribute(typ, key string, value any) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		element := elementOfType(t, doc.GetXmlFragment(fragmentName), typ)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { element.SetAttributeValue(tx, key, value) })
	}
}

func pageMark(typ, key string, value any) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		text := firstPageText(t, elementOfType(t, doc.GetXmlFragment(fragmentName), typ))
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { text.Format(tx, 0, text.Len(), crdt.Attributes{key: value}) })
	}
}

func pageDepth(level int) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		fragment := doc.GetXmlFragment(fragmentName)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { crafted.WriteDeepChain(tx, fragment, level, "deep") })
	}
}

func pageRefusalRows() []pageCheckRow {
	return []pageCheckRow{
		{name: "list-in-requirement", change: pageChild("requirement", "bullet_list")},
		{name: "heading-in-check", change: pageChild("check", "heading")},
		{name: "text-in-requirement", change: func(t *testing.T, d *crdt.Doc) []byte {
			r := elementOfType(t, d.GetXmlFragment(fragmentName), "requirement")
			return docspeer.Transact(d, func(tx *crdt.Transaction) { r.InsertText(tx, 0, crdt.NewYXmlText()) })
		}},
		{name: "reading-at-top-level", change: pageChild("", "reading")},
		{name: "inline-text-at-top-level", change: func(t *testing.T, d *crdt.Doc) []byte {
			f := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { f.InsertText(tx, 0, crdt.NewYXmlText()) })
		}},
		{name: "unknown-element", change: pageChild("", "unknown_element_for_page_check")},
		{name: "undeclared-typed-block-attribute", change: pageAttribute("requirement", "undeclared", true)},
		{name: "refused-typed-block-value", seed: ":::ask{#ask}\nQuestion?\n:::\n", change: pageAttribute("ask", "urgency", "urgent")},
		{name: "mark-payload-not-an-object", change: pageMark("paragraph", "strong", true)},
		{name: "link-mark-in-code-block", seed: "```\ncode\n```\n", change: pageMark("code_block", "link", map[string]any{"href": "https://example.com"})},
		{name: "embed-in-text", change: func(t *testing.T, d *crdt.Doc) []byte {
			text := crafted.FirstText(d.GetXmlFragment(fragmentName))
			return docspeer.Transact(d, func(tx *crdt.Transaction) { text.InsertEmbed(tx, 0, map[string]any{"bad": true}, nil) })
		}},
		{name: "list-inside-a-new-requirement", change: func(t *testing.T, d *crdt.Doc) []byte {
			f := d.GetXmlFragment(fragmentName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				r := crdt.NewYXmlElement("requirement")
				f.InsertElement(tx, 0, r)
				r.SetAttribute(tx, pmdoc.BlockIDAttr, "new-requirement")
				r.InsertElement(tx, 0, crdt.NewYXmlElement("bullet_list"))
			})
		}},
		{name: "one-level-past-the-tree-bound", change: pageDepth(pmdoc.MaxTreeDepth + 1)},
		{name: "one-level-past-the-attribute-nesting-bound", change: pageAttribute("paragraph", "nested", crafted.NestedEmptyArrays(101))},
		{name: "node-attribute-101-arrays-around-a-scalar", change: pageAttribute("paragraph", "nested", crafted.NestedValue(101)), decoder: true},
		{name: "mark-attribute-depth100", change: func(t *testing.T, d *crdt.Doc) []byte {
			u, e := crafted.NestedLinkUpdate(d, crafted.NestedValue(100))
			if e != nil {
				t.Fatal(e)
			}
			return u
		}},
	}
}

func encodeSyncStep2Update(update []byte) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(uint64(ygsync.MsgSyncStep2))
		e.WriteVarBytes(update)
	})
}

// pageHolds reports whether doc already holds update: applying it again to a copy of doc changes
// neither the copy's clocks nor its deletions nor what it parks. A room's own format cleanup
// commits, and a page's own client, do not change the answer.
func pageHolds(t *testing.T, doc *crdt.Doc, update []byte) bool {
	t.Helper()
	state := crdt.EncodeStateAsUpdateV1(doc, nil)
	before := copyPageDocument(t, state, 950)
	after := copyPageDocument(t, state, 951)
	if err := decodeStoredState(after, update); err != nil {
		t.Fatalf("apply the update to a copy of the document: %v", err)
	}
	return sameStoredState(before, after)
}

// deletedRawItemUpdate is an update that inserts one raw item no Yjs XML type writes and deletes
// it: the item and its deletion are encoded apart and merged, so nothing collects the item. With
// keyed, the update also adds an ask, and the item is a binary content wrapper set as the ask's
// attribute blockId; otherwise it is the raw string "gone", a child of the document fragment. It
// answers the update and the item's ID, 840:0.
func deletedRawItemUpdate(t *testing.T, state []byte, keyed bool) ([]byte, []crdt.ID) {
	t.Helper()
	parentState, parent := state, ""
	var parts [][]byte
	length := uint64(4)
	if keyed {
		writer := copyPageDocument(t, state, 839)
		fragment := writer.GetXmlFragment(fragmentName)
		parts = append(parts, docspeer.Transact(writer, func(tx *crdt.Transaction) {
			fragment.InsertElement(tx, fragment.Len(), crdt.NewYXmlElement("ask"))
		}))
		parentState, parent = crdt.EncodeStateAsUpdateV1(writer, nil), "ask"
		length = 1
	}
	// Encode the real content and its deletion separately, without collecting it. A keyed binary's
	// parent is the ask's first item, 839:0; the raw string's parent is the root.
	raw := encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarUint(1) // one client group
		enc.WriteVarUint(1) // one struct
		enc.WriteVarUint(840)
		enc.WriteVarUint(0) // first clock
		if keyed {
			enc.WriteUint8(0x20 | 3) // parentSub and ContentBinary
			enc.WriteUint8(0)        // parent by item ID
			enc.WriteVarUint(839)
			enc.WriteVarUint(0)
			enc.WriteVarString(pmdoc.BlockIDAttr)
			enc.WriteVarBytes([]byte{1})
		} else {
			enc.WriteUint8(4) // ContentString, no origins
			enc.WriteUint8(1) // parent by root name
			enc.WriteVarString(fragmentName)
			enc.WriteVarString("gone")
		}
		enc.WriteVarUint(0) // no deletions in this part
	})
	parts = append(parts, raw, refusedDeleteRangeUpdate(840, 0, length))
	update, err := mergeUpdates(parts)
	if err != nil {
		t.Fatal(err)
	}
	contents := insertedUnder(t, parentState, update, parent)
	if len(contents) != 1 {
		t.Fatalf("the fixture inserted %d items, want one", len(contents))
	}
	if keyed {
		if _, ok := contents[0].(*crdt.ContentBinary); !ok {
			t.Fatalf("the keyed value is %T, want ContentBinary", contents[0])
		}
	} else if _, ok := contents[0].(*crdt.ContentString); !ok {
		t.Fatalf("the raw child is %T, want ContentString", contents[0])
	}
	return update, []crdt.ID{{Client: 840, Clock: 0}}
}

// deletedInvalidMarkUpdate is what a Yjs client that keeps deleted content sends a room after it
// inserts text with the invalid mark strong: true into the first paragraph and deletes that text
// in one transaction. It answers the update and the IDs of the mark's format items, which the
// update carries as deleted items rather than as collected content.
func deletedInvalidMarkUpdate(t *testing.T, state []byte) ([]byte, []crdt.ID) {
	t.Helper()
	// A mark's payload must be an object, so strong: true is invalid.
	if err := pmdoc.CheckMark("paragraph", "strong", true); err == nil {
		t.Fatal("the fixture's live mark is not refused")
	}
	writer := newDocumentCopy(crdt.WithClientID(842), crdt.WithGC(false))
	testcleanup.Add(t, writer.Destroy)
	if err := decodeStoredState(writer, state); err != nil {
		t.Fatal(err)
	}
	roomState := writer.StateVector()
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph"))
	docspeer.Transact(writer, func(tx *crdt.Transaction) {
		text.Insert(tx, 0, "x", crdt.Attributes{"strong": true})
		text.Delete(tx, 0, 1)
	})
	update := crdt.EncodeStateAsUpdateV1(writer, roomState)
	// Collect the format items under the text as the check's view gives them.
	items := insertedItemsUnder(t, state, update, func(probe *crdt.Doc) crdt.SharedType {
		return firstPageText(t, elementOfType(t, probe.GetXmlFragment(fragmentName), "paragraph"))
	})
	var deleted []crdt.ID
	for _, item := range items {
		if _, ok := item.Content.(*crdt.ContentFormat); ok {
			deleted = append(deleted, item.ID)
		}
	}
	if len(deleted) == 0 {
		t.Fatal("the fixture inserts no format item under the text")
	}
	return update, deleted
}

// deletedEmbedUpdate is what a Yjs client that keeps deleted content sends a room after it
// inserts an embed into the first paragraph's text and deletes it in one transaction. It answers
// the update and the IDs of the embed's items, which the update carries as deleted items rather
// than as collected content.
func deletedEmbedUpdate(t *testing.T, state []byte) ([]byte, []crdt.ID) {
	t.Helper()
	writer := newDocumentCopy(crdt.WithClientID(843), crdt.WithGC(false))
	testcleanup.Add(t, writer.Destroy)
	if err := decodeStoredState(writer, state); err != nil {
		t.Fatal(err)
	}
	roomState := writer.StateVector()
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "paragraph"))
	docspeer.Transact(writer, func(tx *crdt.Transaction) {
		// The check refuses an embed whose value is not a string.
		text.InsertEmbed(tx, 0, map[string]any{"bad": true}, nil)
		text.Delete(tx, 0, 1)
	})
	update := crdt.EncodeStateAsUpdateV1(writer, roomState)
	// Collect the embed items under the text as the check's view gives them.
	items := insertedItemsUnder(t, state, update, func(probe *crdt.Doc) crdt.SharedType {
		return firstPageText(t, elementOfType(t, probe.GetXmlFragment(fragmentName), "paragraph"))
	})
	var deleted []crdt.ID
	for _, item := range items {
		if _, ok := item.Content.(*crdt.ContentEmbed); ok {
			deleted = append(deleted, item.ID)
		}
	}
	if len(deleted) == 0 {
		t.Fatal("the fixture inserts no embed under the text")
	}
	return update, deleted
}

func TestTheCheckJudgesOnlyWhatTheUpdateInserts(t *testing.T) {
	t.Parallel()
	base := newDocumentCopy()
	testcleanup.Add(t, base.Destroy)
	// Build outside the check; every paragraph has one text item. The four edits below must
	// visit only their inserted items, not these 5,000 existing siblings.
	fragment := base.GetXmlFragment(fragmentName)
	base.Transact(func(tx *crdt.Transaction) {
		for range 5000 {
			p := crdt.NewYXmlElement("paragraph")
			fragment.InsertElement(tx, fragment.Len(), p)
			text := crdt.NewYXmlText()
			p.InsertText(tx, 0, text)
			text.Insert(tx, 0, "x", nil)
		}
	})
	state := crdt.EncodeStateAsUpdateV1(base, nil)
	for _, row := range []struct {
		name     string
		blocks   int
		deletion bool
		want     int
	}{{"one character", 0, false, 1}, {"new block", 1, false, 3}, {"deleted block", 0, true, 0}, {"paste three blocks", 3, false, 9}} {
		t.Run(row.name, func(t *testing.T) {
			d := copyPageDocument(t, state, 821)
			f := d.GetXmlFragment(fragmentName)
			u := docspeer.Transact(d, func(tx *crdt.Transaction) {
				switch {
				case row.deletion:
					f.Delete(tx, 0, 1)
				case row.blocks == 0:
					text := firstPageText(t, f.Children()[0].(*crdt.YXmlElement))
					text.Insert(tx, 0, "y", nil)
				default:
					for range row.blocks {
						p := crdt.NewYXmlElement("paragraph")
						f.InsertElement(tx, 0, p)
						text := crdt.NewYXmlText()
						p.InsertText(tx, 0, text)
						text.Insert(tx, 0, "new", nil)
					}
				}
			})
			live := copyPageDocument(t, state, 822)
			count := 0
			live.SetApplyCheck(insertedMembershipCheck(live.GetXmlFragment(fragmentName), func(crdt.InsertedItem) { count++ }))
			if e := crdt.ApplyUpdateV1(live, u, "page"); e != nil {
				t.Fatal(e)
			}
			if count != row.want {
				t.Fatalf("judged %d items, want %d", count, row.want)
			}
		})
	}
}

func TestThePageUpdateCheckMakesNoQuery(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	counter := &storetest.StatementCounter{}
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, counter, nil)}
	base := makeGuardedHistory(t, false).base
	writer := copyPageDocument(t, base, 823)
	update := pageAttribute("paragraph", "carried", true)(t, writer)
	scratch := copyPageDocument(t, base, 824)
	service := &Service{store: traced}
	calls := 0
	service.pageCheckJudged = func(crdt.InsertedItem) { calls++ }
	service.installPageUpdateCheck("no-query", scratch)
	origin := &struct{ page bool }{true}
	service.pageApplies.Store(origin, struct{}{})
	before := counter.Count()
	if err := crdt.ApplyUpdateV1(scratch, update, origin); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || counter.Count() != before {
		t.Fatalf("checked %d items and made %d queries", calls, counter.Count()-before)
	}
	// The traced pool is live: the counter is not an unconnected stand-in.
	if _, err := traced.Pool.Exec(context.Background(), `select 1`); err != nil {
		t.Fatal(err)
	}
	if counter.Count() != before+1 {
		t.Fatal("statement counter did not observe its control query")
	}
}
