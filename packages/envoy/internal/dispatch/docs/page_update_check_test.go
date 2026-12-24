package docs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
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

<<<<<<< ours
||||||| base
// An update inserts none of the content it leaves deleted, even with gc off. Each live pair must
// still be refused, so a deleted item is never confused with a live one the schema does not admit.
func TestAPageUpdateJudgesOnlyLiveInsertions(t *testing.T) {
	t.Parallel()
	if err := pmdoc.CheckAttribute("ask", "urgency", "urgent"); !errors.Is(err, pmdoc.ErrAttributeValue) {
		t.Fatalf("the fixture's urgency is not a refused typed-block value: %v", err)
	}
	for _, row := range []struct {
		name, kind, seed string
		transient        bool
	}{
		{name: "replaced attribute value", kind: "urgency", seed: ":::ask{#ask}\nQuestion?\n:::\n", transient: true},
		{name: "live attribute value", kind: "urgency", seed: ":::ask{#ask}\nQuestion?\n:::\n"},
		{name: "deleted child", kind: "child", transient: true},
		{name: "live child", kind: "child"},
		{name: "removed undeclared attribute", kind: "undeclared", transient: true},
		{name: "live undeclared attribute", kind: "undeclared"},
		{name: "live undeclared NaN attribute", kind: "undeclared NaN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, row.seed)
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			writer := newDocumentCopy(crdt.WithClientID(835), crdt.WithGC(false))
			testcleanup.Add(t, writer.Destroy)
			if err := decodeStoredState(writer, state); err != nil {
				t.Fatal(err)
			}
			known := writer.StateVector()
			parent := "requirement"
			if row.kind == "urgency" {
				parent = "ask"
			}
			element := elementOfType(t, writer.GetXmlFragment(fragmentName), parent)
			docspeer.Transact(writer, func(tx *crdt.Transaction) {
				switch row.kind {
				case "urgency":
					element.SetAttributeValue(tx, "urgency", "urgent")
				case "child":
					element.InsertElement(tx, element.Len(), crdt.NewYXmlElement("bullet_list"))
				case "undeclared":
					element.SetAttributeValue(tx, "undeclared", true)
				case "undeclared NaN":
					element.SetAttributeValue(tx, "undeclared", math.NaN())
				}
			})
			if row.transient {
				docspeer.Transact(writer, func(tx *crdt.Transaction) {
					switch row.kind {
					case "urgency":
						element.SetAttributeValue(tx, "urgency", "med")
					case "child":
						element.Delete(tx, element.Len()-1, 1)
					case "undeclared":
						element.DeleteAttribute(tx, "undeclared")
					}
				})
			}
			update := crdt.EncodeStateAsUpdateV1(writer, known)
			contents := insertedUnder(t, state, update, parent)
			if len(contents) == 0 {
				t.Fatal("the fixture carries no inserted content")
			}
			for _, content := range contents {
				if _, collected := content.(*crdt.ContentDeleted); collected {
					t.Fatal("the fixture collected its deleted content with gc off")
				}
			}
			if row.kind == "urgency" {
				want := []any{"urgent"}
				if row.transient {
					want = append(want, "med")
				}
				if !reflect.DeepEqual(contents, want) {
					t.Fatalf("inserted attribute values = %#v, want the uncollected %#v", contents, want)
				}
			}
			page.sendSync(encodeSyncStep2Update(update))
			page.readTheAnswers("the room's answer to the uncollected update")
			if !row.transient {
				var close *gws.CloseError
				if !errors.As(page.ended, &close) || close.Code != contracts.DocumentTooLargeCloseCode || page.statuses[len(page.statuses)-1] != 0 {
					t.Fatalf("the live insertion was not refused: statuses %v, close %v", page.statuses, page.ended)
				}
				if lines := logs.Lines("dispatch: refuse"); lines == "" {
					t.Fatal("the live insertion's refusal was not logged")
				}
				if pageHolds(t, s.srv.GetDoc(room), update) {
					t.Fatal("the room holds the refused live insertion")
				}
				return
			}
			if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 {
				t.Fatalf("the deleted insertion was refused: statuses %v, close %v, log %s",
					page.statuses, page.ended, logs.Lines("dispatch: refuse"))
			}
			waitForLandedAppends(t, s, room)
			if !pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room does not hold the uncollected update")
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
		})
	}
}

=======
func TestAPageUpdateJudgesOnlyLiveInsertions(t *testing.T) {
	t.Parallel()
	if err := pmdoc.CheckAttribute("ask", "urgency", "urgent"); !errors.Is(err, pmdoc.ErrAttributeValue) {
		t.Fatalf("the fixture's urgency is not a refused typed-block value: %v", err)
	}
	for _, row := range []struct {
		name, kind, seed string
		transient        bool
	}{
		{name: "replaced attribute value", kind: "urgency", seed: ":::ask{#ask}\nQuestion?\n:::\n", transient: true},
		{name: "live attribute value", kind: "urgency", seed: ":::ask{#ask}\nQuestion?\n:::\n"},
		{name: "deleted child", kind: "child", transient: true},
		{name: "live child", kind: "child"},
		{name: "removed undeclared attribute", kind: "undeclared", transient: true},
		{name: "live undeclared attribute", kind: "undeclared"},
		{name: "live undeclared NaN attribute", kind: "undeclared NaN"},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, row.seed)
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			writer := newDocumentCopy(crdt.WithClientID(835), crdt.WithGC(false))
			testcleanup.Add(t, writer.Destroy)
			if err := decodeStoredState(writer, state); err != nil {
				t.Fatal(err)
			}
			known := writer.StateVector()
			parent := "requirement"
			if row.kind == "urgency" {
				parent = "ask"
			}
			element := elementOfType(t, writer.GetXmlFragment(fragmentName), parent)
			docspeer.Transact(writer, func(tx *crdt.Transaction) {
				switch row.kind {
				case "urgency":
					element.SetAttributeValue(tx, "urgency", "urgent")
				case "child":
					element.InsertElement(tx, element.Len(), crdt.NewYXmlElement("bullet_list"))
				case "undeclared":
					element.SetAttributeValue(tx, "undeclared", true)
				case "undeclared NaN":
					element.SetAttributeValue(tx, "undeclared", math.NaN())
				}
			})
			if row.transient {
				docspeer.Transact(writer, func(tx *crdt.Transaction) {
					switch row.kind {
					case "urgency":
						element.SetAttributeValue(tx, "urgency", "med")
					case "child":
						element.Delete(tx, element.Len()-1, 1)
					case "undeclared":
						element.DeleteAttribute(tx, "undeclared")
					}
				})
			}
			update := crdt.EncodeStateAsUpdateV1(writer, known)
			contents := insertedUnder(t, state, update, parent)
			if len(contents) == 0 {
				t.Fatal("the fixture carries no inserted content")
			}
			for _, content := range contents {
				if _, collected := content.(*crdt.ContentDeleted); collected {
					t.Fatal("the fixture collected its deleted content with gc off")
				}
			}
			if row.kind == "urgency" {
				want := []any{"urgent"}
				if row.transient {
					want = append(want, "med")
				}
				if !reflect.DeepEqual(contents, want) {
					t.Fatalf("inserted attribute values = %#v, want the uncollected %#v", contents, want)
				}
			}
			page.sendSync(encodeSyncStep2Update(update))
			page.readTheAnswers("the room's answer to the uncollected update")
			if !row.transient {
				var close *gws.CloseError
				if !errors.As(page.ended, &close) || close.Code != contracts.DocumentTooLargeCloseCode || page.statuses[len(page.statuses)-1] != 0 {
					t.Fatalf("the live insertion was not refused: statuses %v, close %v", page.statuses, page.ended)
				}
				if lines := logs.Lines("dispatch: refuse"); lines == "" {
					t.Fatal("the live insertion's refusal was not logged")
				}
				if pageHolds(t, s.srv.GetDoc(room), update) {
					t.Fatal("the room holds the refused live insertion")
				}
				return
			}
			if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 {
				t.Fatalf("the deleted insertion was refused: statuses %v, close %v, log %s",
					page.statuses, page.ended, logs.Lines("dispatch: refuse"))
			}
			waitForLandedAppends(t, s, room)
			if !pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room does not hold the uncollected update")
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatalf("refusal logged: %s", lines)
			}
		})
	}
}

>>>>>>> theirs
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
	raw := encoding.EncodeBytes(func(enc *encoding.Encoder) {
		enc.WriteVarUint(1)
		enc.WriteVarUint(1)
		enc.WriteVarUint(840)
		enc.WriteVarUint(0)
		if keyed {
			enc.WriteUint8(0x20 | 3)
			enc.WriteUint8(0)
			enc.WriteVarUint(839)
			enc.WriteVarUint(0)
			enc.WriteVarString(pmdoc.BlockIDAttr)
			enc.WriteVarBytes([]byte{1})
		} else {
			enc.WriteUint8(4)
			enc.WriteUint8(1)
			enc.WriteVarString(fragmentName)
			enc.WriteVarString("gone")
		}
		enc.WriteVarUint(0)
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

func deletedInvalidMarkUpdate(t *testing.T, state []byte) ([]byte, []crdt.ID) {
	t.Helper()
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
		text.InsertEmbed(tx, 0, map[string]any{"bad": true}, nil)
		text.Delete(tx, 0, 1)
	})
	update := crdt.EncodeStateAsUpdateV1(writer, roomState)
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

<<<<<<< ours
||||||| base
// The check reads no deletion state for a raw content child, a content wrapper set as an
// attribute, or an uncollected item that holds no type under a text, since a text is not a
// *crdt.YXmlElement (arrivesDeleted). It still judges those items and refuses invalid ones: no Yjs
// XML type writes the first two, and the editor writes no embed or invalid mark. Each row pins the
// refusal of one item of these three kinds, inserted and deleted in one update; the third kind by
// an invalid mark's format item and by an embed. An ApplyView method that reported an inserted
// item's deletion would let each row apply.
func TestAPageUpdateStillJudgesDeletedItemsWithoutDeletionState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		fixture func(t *testing.T, state []byte) (update []byte, deleted []crdt.ID)
	}{
		{
			name: "deleted raw string child is still refused without deletion state",
			fixture: func(t *testing.T, state []byte) ([]byte, []crdt.ID) {
				return deletedRawItemUpdate(t, state, false)
			},
		},
		{
			name: "deleted keyed content wrapper is still refused without deletion state",
			fixture: func(t *testing.T, state []byte) ([]byte, []crdt.ID) {
				return deletedRawItemUpdate(t, state, true)
			},
		},
		{name: "deleted invalid mark on text is still refused without deletion state", fixture: deletedInvalidMarkUpdate},
		{name: "deleted embed in a text is still refused without deletion state", fixture: deletedEmbedUpdate},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, "")
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			update, deleted := row.fixture(t, state)
			control := copyPageDocument(t, state, 841)
			if err := decodeStoredState(control, update); err != nil {
				t.Fatal(err)
			}
			if parksOrGuards(control) {
				t.Fatal("the unchecked update did not integrate")
			}
			deleteSet := crdt.DeleteSetFromDoc(control)
			for _, id := range deleted {
				if !deleteSet.Has(id.Client, id.Clock) {
					t.Fatalf("the unchecked update did not delete its item %d:%d", id.Client, id.Clock)
				}
			}
			page.sendSync(encodeSyncStep2Update(update))
			page.readTheAnswers("the room's refusal of an item without deletion state")
			var close *gws.CloseError
			if !errors.As(page.ended, &close) || close.Code != contracts.DocumentTooLargeCloseCode || page.statuses[len(page.statuses)-1] != 0 {
				t.Fatalf("the item without deletion state was not refused: statuses %v, close %v", page.statuses, page.ended)
			}
			if lines := logs.Lines("dispatch: refuse"); strings.Count(lines, "dispatch: refuse") != 1 {
				t.Fatalf("want one refusal log line, got %s", lines)
			}
			if pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room holds the refused item without deletion state")
			}
		})
	}
}

// A link on code text would be refused while live. Once another client deletes that marked run,
// a collecting client's reconnect carries only deleted content under the text and inserts no mark.
func TestAPageUpdateCarryingCollectedMarkedTextApplies(t *testing.T) {
	t.Parallel()
	s, room, page, _, logs := pageCheckRoom(t, "```\ncode\n```\n")
	state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
	writer := copyPageDocument(t, state, 836)
	known := writer.StateVector()
	code := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "code_block"))
	at := code.Len()
	link := map[string]any{"href": "https://example.com"}
	if err := pmdoc.CheckMark("code_block", "link", link); err == nil {
		t.Fatal("the fixture's live mark is not refused")
	}
	docspeer.Transact(writer, func(tx *crdt.Transaction) { code.Insert(tx, at, "gone", crdt.Attributes{"link": link}) })
	deleter := newDocumentCopy(crdt.WithClientID(837), crdt.WithGC(true))
	testcleanup.Add(t, deleter.Destroy)
	if err := decodeStoredState(deleter, crdt.EncodeStateAsUpdateV1(writer, nil)); err != nil {
		t.Fatal(err)
	}
	deleted := firstPageText(t, elementOfType(t, deleter.GetXmlFragment(fragmentName), "code_block"))
	docspeer.Transact(deleter, func(tx *crdt.Transaction) { deleted.Delete(tx, at, 4) })
	update := crdt.EncodeStateAsUpdateV1(deleter, known)
	probe := copyPageDocument(t, state, 838)
	target := firstPageText(t, elementOfType(t, probe.GetXmlFragment(fragmentName), "code_block"))
	collected := 0
	var liveFormat *crdt.ContentFormat
	probe.SetApplyCheck(func(_ any, view *crdt.ApplyView) error {
		for _, item := range view.Inserted(target) {
			if _, ok := item.Content.(*crdt.ContentDeleted); ok {
				collected++
			}
			if format, ok := item.Content.(*crdt.ContentFormat); ok && format.Val != nil {
				liveFormat = format
			}
		}
		return nil
	})
	if err := crdt.ApplyUpdateV1(probe, update, "probe"); err != nil {
		t.Fatal(err)
	}
	if collected == 0 {
		t.Fatal("the update carries no collected content under the text")
	}
	if liveFormat != nil {
		t.Fatalf("the deleted run still carries a live format: %+v", liveFormat)
	}
	page.sendSync(encodeSyncStep2Update(update))
	page.readTheAnswers("the room's answer to the collected marked text")
	if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 {
		t.Fatalf("the deleted marked text was refused: statuses %v, close %v, log %s",
			page.statuses, page.ended, logs.Lines("dispatch: refuse"))
	}
	waitForLandedAppends(t, s, room)
	if !pageHolds(t, s.srv.GetDoc(room), update) {
		t.Fatal("the room does not hold the deleted marked text's update")
	}
	if lines := logs.Lines("dispatch: refuse"); lines != "" {
		t.Fatalf("refusal logged: %s", lines)
	}
}

func TestANullFormatRemovesAMarkWithoutARefusal(t *testing.T) {
	t.Parallel()
	t.Run("strong on a paragraph", func(t *testing.T) {
		s, room, page, _, logs := pageCheckRoom(t, "")
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 812)
		for index, value := range []any{map[string]any{}, nil} {
			u := pageMark("paragraph", "strong", value)(t, writer)
			page.sendSync(ygsync.EncodeUpdate(u))
			page.readUntil("mark update's answer", func() bool { return len(page.statuses) == index+2 })
			if page.statuses[index+1] != 1 {
				t.Fatal("mark addition or removal refused")
			}
		}
		waitForLandedAppends(t, s, room)
		if lines := logs.Lines("dispatch: refuse"); lines != "" {
			t.Fatal(lines)
		}
	})
	t.Run("link on a code block's text", func(t *testing.T) {
		var nulls atomic.Int64
		s, room, page, _, logs := pageCheckRoomJudged(t, "```\ncode\n```\n", func(item crdt.InsertedItem) {
			if format, ok := item.Content.(*crdt.ContentFormat); ok && format.Key == "link" && format.Val == nil {
				nulls.Add(1)
			}
		})
		live := s.srv.GetDoc(room)
		link := map[string]any{"href": "https://example.com"}
		marked := pageMark("code_block", "link", link)(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 831))
		if e := s.srv.Inject(context.Background(), cluster.Inbound{Room: room, Kind: cluster.KindSync, Data: marked}); e != nil {
			t.Fatal(e)
		}
		step2s := page.step2s
		page.sendSync(ygsync.EncodeSyncStep1(page.doc))
		page.readUntil("unjudged link", func() bool { return page.step2s > step2s })
		state := crdt.EncodeStateAsUpdateV1(live, nil)
		writer := copyPageDocument(t, state, 832)
		code := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "code_block"))
		text := code.ToString()
		u := docspeer.Transact(writer, func(tx *crdt.Transaction) { code.Format(tx, 1, code.Len()-1, crdt.Attributes{"link": nil}) })
		control := copyPageDocument(t, state, 833)
		if e := decodeStoredState(control, u); e != nil || control.PendingStats().Items != 0 || control.PendingStats().DeleteRanges != 0 {
			t.Fatalf("unchecked apply: %v, pending %+v", e, control.PendingStats())
		}
		statuses := len(page.statuses)
		page.sendSync(ygsync.EncodeUpdate(u))
		page.readUntil("null link format's answer", func() bool { return len(page.statuses) > statuses })
		if page.statuses[len(page.statuses)-1] != 1 {
			t.Fatalf("null link format refused: %v", page.statuses)
		}
		if n := nulls.Load(); n != 1 {
			t.Fatalf("the room judged %d null link formats, want the page's one", n)
		}
		waitForLandedAppends(t, s, room)
		if !pageHolds(t, live, u) {
			t.Fatal("the room does not hold the null link format")
		}
		if lines := logs.Lines("dispatch: refuse"); lines != "" {
			t.Fatal(lines)
		}
		after := firstPageText(t, elementOfType(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 834).GetXmlFragment(fragmentName), "code_block"))
		want := []crdt.Delta{
			{Op: crdt.DeltaOpInsert, Insert: text[:1], Attributes: crdt.Attributes{"link": link}},
			{Op: crdt.DeltaOpInsert, Insert: text[1:]},
		}
		if got := after.ToDelta(); !reflect.DeepEqual(got, want) {
			t.Fatalf("live code text = %+v, want %+v", got, want)
		}
	})
}

func TestEveryRemoteApplyOfARoomIsJudgedOrNot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"page Update", "page SyncStep2", "guarded landing", "catch-up batch", "published live write", "Server.Inject", "load"} {
		t.Run(path, func(t *testing.T) {
			var judged atomic.Int64
			s, room, page, _, _ := pageCheckRoomJudged(t, "", func(crdt.InsertedItem) { judged.Add(1) })
			live := s.srv.GetDoc(room)
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 813)
			u := pageChild("requirement", "bullet_list")(t, writer)
			want := path == "page Update" || path == "page SyncStep2" || path == "guarded landing"
			switch path {
			case "page Update", "page SyncStep2":
				message := ygsync.EncodeUpdate(u)
				if path == "page SyncStep2" {
					message = encodeSyncStep2Update(u)
				}
				page.sendSync(message)
				page.readToTheEnd("judged page refusal")
			case "guarded landing":
				if e := live.ApplyGuardedUpdateV1(u); e != nil {
					t.Fatal(e)
				}
			case "catch-up batch":
				_, open, e := s.applyRemoteBatch(room, live, u, nil)
				if e != nil || !open {
					t.Fatalf("catch-up batch: open=%t err=%v", open, e)
				}
			case "published live write":
				slot := s.prepareSuppressedPersistence(room)
				origin := &liveWriteOrigin{slot: slot}
				if e := crdt.ApplyUpdateV1(live, u, origin); e != nil {
					t.Fatal(e)
				}
			case "Server.Inject":
				if e := s.srv.Inject(context.Background(), cluster.Inbound{Room: room, Kind: cluster.KindSync, Data: u}); e != nil {
					t.Fatal(e)
				}
			case "load":
				if e := s.Evict(context.Background(), room); e != nil {
					t.Fatal(e)
				}
				appendUpdates(t, s.persistence.pgVersioned(), room, u)
				if e := s.warmLiveDocument(context.Background(), room); e != nil {
					t.Fatalf("load the stored document: %v", e)
				}
			}
			if (judged.Load() > 0) != want {
				t.Fatalf("%s judged %d inserted items, want judged=%t", path, judged.Load(), want)
			}
			if !want && !pageHolds(t, s.srv.GetDoc(room), u) {
				t.Fatalf("%s did not apply to the room", path)
			}
		})
	}
}

=======
// If this test fails because it is brittle, delete it.
func TestAPageUpdateStillJudgesDeletedItemsWithoutDeletionState(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		fixture func(t *testing.T, state []byte) (update []byte, deleted []crdt.ID)
	}{
		{
			name: "deleted raw string child is still refused without deletion state",
			fixture: func(t *testing.T, state []byte) ([]byte, []crdt.ID) {
				return deletedRawItemUpdate(t, state, false)
			},
		},
		{
			name: "deleted keyed content wrapper is still refused without deletion state",
			fixture: func(t *testing.T, state []byte) ([]byte, []crdt.ID) {
				return deletedRawItemUpdate(t, state, true)
			},
		},
		{name: "deleted invalid mark on text is still refused without deletion state", fixture: deletedInvalidMarkUpdate},
		{name: "deleted embed in a text is still refused without deletion state", fixture: deletedEmbedUpdate},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, "")
			state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
			update, deleted := row.fixture(t, state)
			control := copyPageDocument(t, state, 841)
			if err := decodeStoredState(control, update); err != nil {
				t.Fatal(err)
			}
			if parksOrGuards(control) {
				t.Fatal("the unchecked update did not integrate")
			}
			deleteSet := crdt.DeleteSetFromDoc(control)
			for _, id := range deleted {
				if !deleteSet.Has(id.Client, id.Clock) {
					t.Fatalf("the unchecked update did not delete its item %d:%d", id.Client, id.Clock)
				}
			}
			page.sendSync(encodeSyncStep2Update(update))
			page.readTheAnswers("the room's refusal of an item without deletion state")
			var close *gws.CloseError
			if !errors.As(page.ended, &close) || close.Code != contracts.DocumentTooLargeCloseCode || page.statuses[len(page.statuses)-1] != 0 {
				t.Fatalf("the item without deletion state was not refused: statuses %v, close %v", page.statuses, page.ended)
			}
			if lines := logs.Lines("dispatch: refuse"); strings.Count(lines, "dispatch: refuse") != 1 {
				t.Fatalf("want one refusal log line, got %s", lines)
			}
			if pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the room holds the refused item without deletion state")
			}
		})
	}
}

func TestAPageUpdateCarryingCollectedMarkedTextApplies(t *testing.T) {
	t.Parallel()
	s, room, page, _, logs := pageCheckRoom(t, "```\ncode\n```\n")
	state := crdt.EncodeStateAsUpdateV1(page.doc, nil)
	writer := copyPageDocument(t, state, 836)
	known := writer.StateVector()
	code := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "code_block"))
	at := code.Len()
	link := map[string]any{"href": "https://example.com"}
	if err := pmdoc.CheckMark("code_block", "link", link); err == nil {
		t.Fatal("the fixture's live mark is not refused")
	}
	docspeer.Transact(writer, func(tx *crdt.Transaction) { code.Insert(tx, at, "gone", crdt.Attributes{"link": link}) })
	deleter := newDocumentCopy(crdt.WithClientID(837), crdt.WithGC(true))
	testcleanup.Add(t, deleter.Destroy)
	if err := decodeStoredState(deleter, crdt.EncodeStateAsUpdateV1(writer, nil)); err != nil {
		t.Fatal(err)
	}
	deleted := firstPageText(t, elementOfType(t, deleter.GetXmlFragment(fragmentName), "code_block"))
	docspeer.Transact(deleter, func(tx *crdt.Transaction) { deleted.Delete(tx, at, 4) })
	update := crdt.EncodeStateAsUpdateV1(deleter, known)
	probe := copyPageDocument(t, state, 838)
	target := firstPageText(t, elementOfType(t, probe.GetXmlFragment(fragmentName), "code_block"))
	collected := 0
	var liveFormat *crdt.ContentFormat
	probe.SetApplyCheck(func(_ any, view *crdt.ApplyView) error {
		for _, item := range view.Inserted(target) {
			if _, ok := item.Content.(*crdt.ContentDeleted); ok {
				collected++
			}
			if format, ok := item.Content.(*crdt.ContentFormat); ok && format.Val != nil {
				liveFormat = format
			}
		}
		return nil
	})
	if err := crdt.ApplyUpdateV1(probe, update, "probe"); err != nil {
		t.Fatal(err)
	}
	if collected == 0 {
		t.Fatal("the update carries no collected content under the text")
	}
	if liveFormat != nil {
		t.Fatalf("the deleted run still carries a live format: %+v", liveFormat)
	}
	page.sendSync(encodeSyncStep2Update(update))
	page.readTheAnswers("the room's answer to the collected marked text")
	if page.ended != nil || page.statuses[len(page.statuses)-1] != 1 {
		t.Fatalf("the deleted marked text was refused: statuses %v, close %v, log %s",
			page.statuses, page.ended, logs.Lines("dispatch: refuse"))
	}
	waitForLandedAppends(t, s, room)
	if !pageHolds(t, s.srv.GetDoc(room), update) {
		t.Fatal("the room does not hold the deleted marked text's update")
	}
	if lines := logs.Lines("dispatch: refuse"); lines != "" {
		t.Fatalf("refusal logged: %s", lines)
	}
}

func TestANullFormatRemovesAMarkWithoutARefusal(t *testing.T) {
	t.Parallel()
	t.Run("strong on a paragraph", func(t *testing.T) {
		s, room, page, _, logs := pageCheckRoom(t, "")
		writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 812)
		for index, value := range []any{map[string]any{}, nil} {
			u := pageMark("paragraph", "strong", value)(t, writer)
			page.sendSync(ygsync.EncodeUpdate(u))
			page.readUntil("mark update's answer", func() bool { return len(page.statuses) == index+2 })
			if page.statuses[index+1] != 1 {
				t.Fatal("mark addition or removal refused")
			}
		}
		waitForLandedAppends(t, s, room)
		if lines := logs.Lines("dispatch: refuse"); lines != "" {
			t.Fatal(lines)
		}
	})
	t.Run("link on a code block's text", func(t *testing.T) {
		var nulls atomic.Int64
		s, room, page, _, logs := pageCheckRoomJudged(t, "```\ncode\n```\n", func(item crdt.InsertedItem) {
			if format, ok := item.Content.(*crdt.ContentFormat); ok && format.Key == "link" && format.Val == nil {
				nulls.Add(1)
			}
		})
		live := s.srv.GetDoc(room)
		link := map[string]any{"href": "https://example.com"}
		marked := pageMark("code_block", "link", link)(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 831))
		if e := s.srv.Inject(context.Background(), cluster.Inbound{Room: room, Kind: cluster.KindSync, Data: marked}); e != nil {
			t.Fatal(e)
		}
		step2s := page.step2s
		page.sendSync(ygsync.EncodeSyncStep1(page.doc))
		page.readUntil("unjudged link", func() bool { return page.step2s > step2s })
		state := crdt.EncodeStateAsUpdateV1(live, nil)
		writer := copyPageDocument(t, state, 832)
		code := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "code_block"))
		text := code.ToString()
		u := docspeer.Transact(writer, func(tx *crdt.Transaction) { code.Format(tx, 1, code.Len()-1, crdt.Attributes{"link": nil}) })
		control := copyPageDocument(t, state, 833)
		if e := decodeStoredState(control, u); e != nil || control.PendingStats().Items != 0 || control.PendingStats().DeleteRanges != 0 {
			t.Fatalf("unchecked apply: %v, pending %+v", e, control.PendingStats())
		}
		statuses := len(page.statuses)
		page.sendSync(ygsync.EncodeUpdate(u))
		page.readUntil("null link format's answer", func() bool { return len(page.statuses) > statuses })
		if page.statuses[len(page.statuses)-1] != 1 {
			t.Fatalf("null link format refused: %v", page.statuses)
		}
		if n := nulls.Load(); n != 1 {
			t.Fatalf("the room judged %d null link formats, want the page's one", n)
		}
		waitForLandedAppends(t, s, room)
		if !pageHolds(t, live, u) {
			t.Fatal("the room does not hold the null link format")
		}
		if lines := logs.Lines("dispatch: refuse"); lines != "" {
			t.Fatal(lines)
		}
		after := firstPageText(t, elementOfType(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 834).GetXmlFragment(fragmentName), "code_block"))
		want := []crdt.Delta{
			{Op: crdt.DeltaOpInsert, Insert: text[:1], Attributes: crdt.Attributes{"link": link}},
			{Op: crdt.DeltaOpInsert, Insert: text[1:]},
		}
		if got := after.ToDelta(); !reflect.DeepEqual(got, want) {
			t.Fatalf("live code text = %+v, want %+v", got, want)
		}
	})
}

func TestEveryRemoteApplyOfARoomIsJudgedOrNot(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"page Update", "page SyncStep2", "guarded landing", "catch-up batch", "published live write", "Server.Inject", "load"} {
		t.Run(path, func(t *testing.T) {
			var judged atomic.Int64
			s, room, page, _, _ := pageCheckRoomJudged(t, "", func(crdt.InsertedItem) { judged.Add(1) })
			live := s.srv.GetDoc(room)
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 813)
			u := pageChild("requirement", "bullet_list")(t, writer)
			want := path == "page Update" || path == "page SyncStep2" || path == "guarded landing"
			switch path {
			case "page Update", "page SyncStep2":
				message := ygsync.EncodeUpdate(u)
				if path == "page SyncStep2" {
					message = encodeSyncStep2Update(u)
				}
				page.sendSync(message)
				page.readToTheEnd("judged page refusal")
			case "guarded landing":
				if e := live.ApplyGuardedUpdateV1(u); e != nil {
					t.Fatal(e)
				}
			case "catch-up batch":
				_, open, e := s.applyRemoteBatch(room, live, u, nil)
				if e != nil || !open {
					t.Fatalf("catch-up batch: open=%t err=%v", open, e)
				}
			case "published live write":
				slot := s.prepareSuppressedPersistence(room)
				origin := &liveWriteOrigin{slot: slot}
				if e := crdt.ApplyUpdateV1(live, u, origin); e != nil {
					t.Fatal(e)
				}
			case "Server.Inject":
				if e := s.srv.Inject(context.Background(), cluster.Inbound{Room: room, Kind: cluster.KindSync, Data: u}); e != nil {
					t.Fatal(e)
				}
			case "load":
				if e := s.Evict(context.Background(), room); e != nil {
					t.Fatal(e)
				}
				appendUpdates(t, s.persistence.pgVersioned(), room, u)
				if e := s.warmLiveDocument(context.Background(), room); e != nil {
					t.Fatalf("load the stored document: %v", e)
				}
			}
			if (judged.Load() > 0) != want {
				t.Fatalf("%s judged %d inserted items, want judged=%t", path, judged.Load(), want)
			}
			if !want && !pageHolds(t, s.srv.GetDoc(room), u) {
				t.Fatalf("%s did not apply to the room", path)
			}
		})
	}
}

>>>>>>> theirs
func pageCheckPair(t *testing.T, base []byte) (deletion, list []byte) {
	t.Helper()
	deleter := copyPageDocument(t, base, 815)
	fragment := deleter.GetXmlFragment(fragmentName)
	requirement := elementOfType(t, fragment, "requirement")
	index := 0
	for i, node := range fragment.Children() {
		if node == requirement {
			index = i
		}
	}
	deletion = docspeer.Transact(deleter, func(tx *crdt.Transaction) { fragment.Delete(tx, index, 1) })
	return deletion, pageChild("requirement", "bullet_list")(t, copyPageDocument(t, base, 816))
}

func requireNoRequirementOrList(t *testing.T, s *Service, room string, page *crdt.Doc) {
	t.Helper()
	waitForLandedAppends(t, s, room)
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	for _, held := range []struct {
		name string
		doc  *crdt.Doc
	}{
		{"the room", copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 952)},
		{"a fresh load of the stored history", copyPageDocument(t, loaded.Update, 953)},
		{"page a's document", page},
	} {
		for _, typ := range []string{"requirement", "bullet_list"} {
			if findElement(held.doc.GetXmlFragment(fragmentName), typ) != nil {
				t.Fatalf("%s holds a live %s", held.name, typ)
			}
		}
	}
}

type pageFrame struct {
	message []byte
	err     error
}

func readPageFrames(t *testing.T, connection *gws.Conn) <-chan pageFrame {
	frames, done := make(chan pageFrame), make(chan struct{})
	testcleanup.Add(t, func() { close(done) })
	go func() {
		for {
			_, message, err := connection.ReadMessage()
			select {
			case frames <- pageFrame{message: message, err: err}:
			case <-done:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	return frames
}

func pageFrameStatus(t *testing.T, doc *crdt.Doc, frame pageFrame) (uint64, bool) {
	t.Helper()
	if frame.err != nil {
		t.Fatalf("the page's socket ended: %v", frame.err)
	}
	_, kind, read, named := documentMessageKind(frame.message)
	if !named {
		t.Fatalf("read the document name and type of the room's message %x", frame.message)
	}
	switch kind {
	case hocuspocusSyncType:
		if _, err := ygsync.ApplySyncMessage(doc, frame.message[read:], nil); err != nil {
			t.Fatalf("apply the room's sync message %x: %v", frame.message, err)
		}
	case hocuspocusSyncStatusType:
		flag, err := encoding.NewDecoder(frame.message[read:]).ReadVarUint()
		if err != nil {
			t.Fatalf("read the flag of the room's SyncStatus %x: %v", frame.message, err)
		}
		return flag, true
	}
	return 0, false
}

<<<<<<< ours
||||||| base
// A page's update is judged under the room's apply lock, so two pages' updates are judged in the
// order the room applies them. Page b's list (pageCheckPair) is refused where it is judged before
// page a's deletion, and applies unjudged after it, so each subtest forces one order through the
// check's seam. A page's own update reaches it from the room only where the apply drained
// something, so page a applies its deletion to its own document, as a browser holds its own edit.
func TestConcurrentPageUpdatesAreEachJudgedUnderTheLock(t *testing.T) {
	t.Parallel()
	t.Run("judged while the deletion waits", func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		hold, releaseJudgement := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(release) })
		s, room, a, b, _ := pageCheckRoomJudged(t, "", func(item crdt.InsertedItem) {
			if element, ok := item.Type.(*crdt.YXmlElement); ok && item.ID.Client == 816 && element.NodeName == "bullet_list" {
				hold()
				<-release
			}
		})
		testcleanup.Add(t, releaseJudgement)
		deletion, list := pageCheckPair(t, crdt.EncodeStateAsUpdateV1(a.doc, nil))
		b.refusing(list)
		b.sendSync(ygsync.EncodeUpdate(list))
		testwait.Receive(t, "the room's judgement of page b's list", held)
		frames := readPageFrames(t, a.connection)
		a.sendSync(ygsync.EncodeUpdate(deletion))
		if err := crdt.ApplyUpdateV1(a.doc, deletion, nil); err != nil {
			t.Fatal(err)
		}
		window := time.After(time.Second)
	waiting:
		for {
			select {
			case frame := <-frames:
				if flag, status := pageFrameStatus(t, a.doc, frame); status {
					t.Fatalf("the room answered page a's deletion %d while it judged page b's list", flag)
				}
			case <-window:
				break waiting
			}
		}
		releaseJudgement()
		b.readToTheEnd("the refusal of page b's list")
		b.requireRefusal()
		if b.statuses[len(b.statuses)-1] != 0 {
			t.Fatalf("page b's list was answered %v", b.statuses)
		}
		for {
			flag, status := pageFrameStatus(t, a.doc, testwait.Receive(t, "the room's answer to page a's deletion", frames))
			if !status {
				continue
			}
			if flag != 1 {
				t.Fatalf("page a's deletion was answered %d", flag)
			}
			break
		}
		requireNoRequirementOrList(t, s, room, a.doc)
	})
	t.Run("deletion first", func(t *testing.T) {
		var judgedList atomic.Int64
		s, room, a, b, _ := pageCheckRoomJudged(t, "", func(item crdt.InsertedItem) {
			if item.ID.Client == 816 {
				judgedList.Add(1)
			}
		})
		deletion, list := pageCheckPair(t, crdt.EncodeStateAsUpdateV1(a.doc, nil))
		a.sendSync(ygsync.EncodeUpdate(deletion))
		if err := crdt.ApplyUpdateV1(a.doc, deletion, nil); err != nil {
			t.Fatal(err)
		}
		a.readUntil("the room's answer to page a's deletion", func() bool { return len(a.statuses) == 2 })
		if a.statuses[1] != 1 {
			t.Fatalf("page a's deletion was answered %v", a.statuses)
		}
		b.sendSync(ygsync.EncodeUpdate(list))
		b.readUntil("the room's answer to page b's list", func() bool { return len(b.statuses) == 2 })
		if b.statuses[1] != 1 || b.ended != nil || judgedList.Load() != 0 {
			t.Fatalf("page b's list inside the deleted requirement was answered %v, its socket ended (%v), and the room judged %d of its items",
				b.statuses, b.ended, judgedList.Load())
		}
		requireNoRequirementOrList(t, s, room, a.doc)
	})
}

func TestTwoConcurrentRowDeletionsBothApply(t *testing.T) {
	t.Parallel()
	s, room, a, b, _ := pageCheckRoom(t, "| Header |\n| ------ |\n| First |\n| Second |\n")
	base := crdt.EncodeStateAsUpdateV1(a.doc, nil)
	writers := []*crdt.Doc{copyPageDocument(t, base, 817), copyPageDocument(t, base, 818)}
	var updates [][]byte
	for i, d := range writers {
		table := elementOfType(t, d.GetXmlFragment(fragmentName), "table")
		u := docspeer.Transact(d, func(tx *crdt.Transaction) { table.Delete(tx, i+1, 1) })
		if _, e := renderDocument(d); e != nil {
			t.Fatalf("individual deletion is not valid: %v", e)
		}
		updates = append(updates, u)
	}
	control := copyPageDocument(t, base, 819)
	for _, u := range updates {
		if e := decodeStoredState(control, u); e != nil {
			t.Fatal(e)
		}
	}
	a.sendSync(ygsync.EncodeUpdate(updates[0]))
	b.sendSync(ygsync.EncodeUpdate(updates[1]))
	for _, p := range []*statusFramePage{a, b} {
		p.readUntil("row deletion's answer", func() bool { return len(p.statuses) == 2 })
		if p.statuses[1] != 1 {
			t.Fatal("concurrent row deletion refused")
		}
	}
	waitForLandedAppends(t, s, room)
	if !sameStoredState(control, s.srv.GetDoc(room)) {
		t.Fatal("row deletion merge differs from the unchecked apply")
	}
	loaded, e := s.persistence.Load(context.Background(), room)
	if e != nil {
		t.Fatal(e)
	}
	if !sameStoredState(control, copyPageDocument(t, loaded.Update, 820)) {
		t.Fatal("stored deletion merge differs from the unchecked apply")
	}
}

=======
func TestConcurrentPageUpdatesAreEachJudgedUnderTheLock(t *testing.T) {
	t.Parallel()
	t.Run("judged while the deletion waits", func(t *testing.T) {
		held, release := make(chan struct{}), make(chan struct{})
		hold, releaseJudgement := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(release) })
		s, room, a, b, _ := pageCheckRoomJudged(t, "", func(item crdt.InsertedItem) {
			if element, ok := item.Type.(*crdt.YXmlElement); ok && item.ID.Client == 816 && element.NodeName == "bullet_list" {
				hold()
				<-release
			}
		})
		testcleanup.Add(t, releaseJudgement)
		deletion, list := pageCheckPair(t, crdt.EncodeStateAsUpdateV1(a.doc, nil))
		b.refusing(list)
		b.sendSync(ygsync.EncodeUpdate(list))
		testwait.Receive(t, "the room's judgement of page b's list", held)
		frames := readPageFrames(t, a.connection)
		applying := make(chan uint64, 8)
		s.beforePeerApply = func(string) { applying <- goroutinetest.ID() }
		a.sendSync(ygsync.EncodeUpdate(deletion))
		if err := crdt.ApplyUpdateV1(a.doc, deletion, nil); err != nil {
			t.Fatal(err)
		}
		applier := testwait.Receive(t, "page a's deletion to reach the room's apply", applying)
		testwait.Until(t, "page a's deletion to wait for the document lock page b's judgement holds", func() (string, bool) {
			trace, live := goroutinetest.Trace(applier)
			return trace, live && strings.Contains(trace, "[sync.Mutex.Lock") && strings.Contains(trace, "sync.(*RWMutex).Lock(") && strings.Contains(trace, "crdt.ApplyUpdateV1Outcome(")
		})
	waiting:
		for {
			select {
			case frame := <-frames:
				if flag, status := pageFrameStatus(t, a.doc, frame); status {
					t.Fatalf("the room answered page a's deletion %d while it judged page b's list", flag)
				}
			default:
				break waiting
			}
		}
		releaseJudgement()
		b.readToTheEnd("the refusal of page b's list")
		b.requireRefusal()
		if b.statuses[len(b.statuses)-1] != 0 {
			t.Fatalf("page b's list was answered %v", b.statuses)
		}
		for {
			flag, status := pageFrameStatus(t, a.doc, testwait.Receive(t, "the room's answer to page a's deletion", frames))
			if !status {
				continue
			}
			if flag != 1 {
				t.Fatalf("page a's deletion was answered %d", flag)
			}
			break
		}
		requireNoRequirementOrList(t, s, room, a.doc)
	})
	t.Run("deletion first", func(t *testing.T) {
		var judgedList atomic.Int64
		s, room, a, b, _ := pageCheckRoomJudged(t, "", func(item crdt.InsertedItem) {
			if item.ID.Client == 816 {
				judgedList.Add(1)
			}
		})
		deletion, list := pageCheckPair(t, crdt.EncodeStateAsUpdateV1(a.doc, nil))
		a.sendSync(ygsync.EncodeUpdate(deletion))
		if err := crdt.ApplyUpdateV1(a.doc, deletion, nil); err != nil {
			t.Fatal(err)
		}
		a.readUntil("the room's answer to page a's deletion", func() bool { return len(a.statuses) == 2 })
		if a.statuses[1] != 1 {
			t.Fatalf("page a's deletion was answered %v", a.statuses)
		}
		b.sendSync(ygsync.EncodeUpdate(list))
		b.readUntil("the room's answer to page b's list", func() bool { return len(b.statuses) == 2 })
		if b.statuses[1] != 1 || b.ended != nil || judgedList.Load() != 0 {
			t.Fatalf("page b's list inside the deleted requirement was answered %v, its socket ended (%v), and the room judged %d of its items",
				b.statuses, b.ended, judgedList.Load())
		}
		requireNoRequirementOrList(t, s, room, a.doc)
	})
}

func TestTwoConcurrentRowDeletionsBothApply(t *testing.T) {
	t.Parallel()
	s, room, a, b, _ := pageCheckRoom(t, "| Header |\n| ------ |\n| First |\n| Second |\n")
	base := crdt.EncodeStateAsUpdateV1(a.doc, nil)
	writers := []*crdt.Doc{copyPageDocument(t, base, 817), copyPageDocument(t, base, 818)}
	var updates [][]byte
	for i, d := range writers {
		table := elementOfType(t, d.GetXmlFragment(fragmentName), "table")
		u := docspeer.Transact(d, func(tx *crdt.Transaction) { table.Delete(tx, i+1, 1) })
		if _, e := renderDocument(d); e != nil {
			t.Fatalf("individual deletion is not valid: %v", e)
		}
		updates = append(updates, u)
	}
	control := copyPageDocument(t, base, 819)
	for _, u := range updates {
		if e := decodeStoredState(control, u); e != nil {
			t.Fatal(e)
		}
	}
	a.sendSync(ygsync.EncodeUpdate(updates[0]))
	b.sendSync(ygsync.EncodeUpdate(updates[1]))
	for _, p := range []*statusFramePage{a, b} {
		p.readUntil("row deletion's answer", func() bool { return len(p.statuses) == 2 })
		if p.statuses[1] != 1 {
			t.Fatal("concurrent row deletion refused")
		}
	}
	waitForLandedAppends(t, s, room)
	if !sameStoredState(control, s.srv.GetDoc(room)) {
		t.Fatal("row deletion merge differs from the unchecked apply")
	}
	loaded, e := s.persistence.Load(context.Background(), room)
	if e != nil {
		t.Fatal(e)
	}
	if !sameStoredState(control, copyPageDocument(t, loaded.Update, 820)) {
		t.Fatal("stored deletion merge differs from the unchecked apply")
	}
}

>>>>>>> theirs
func TestTheCheckJudgesOnlyWhatTheUpdateInserts(t *testing.T) {
	t.Parallel()
	base := newDocumentCopy()
	testcleanup.Add(t, base.Destroy)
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
			live.SetApplyCheck(insertedMembershipCheck(live.GetXmlFragment(fragmentName), nil, func(crdt.InsertedItem) { count++ }))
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
	if _, err := traced.Pool.Exec(context.Background(), `select 1`); err != nil {
		t.Fatal(err)
	}
	if counter.Count() != before+1 {
		t.Fatal("statement counter did not observe its control query")
	}
}

const sizeHoldSeed = ":::plan_task{#zero size=\"0m\"}\nZero.\n:::\n\n:::plan_task{#big size=\"20000m\"}\nBig.\n:::\n\n:::plan_task{#plain size=\"45\"}\nPlain.\n:::\n"

func sizeTask(t *testing.T, fragment *crdt.YXmlFragment, id string) (*crdt.YXmlElement, int) {
	t.Helper()
	for index, child := range fragment.Children() {
		if element, ok := child.(*crdt.YXmlElement); ok && element.NodeName == "plan_task" {
			if held, _ := element.GetAttributeValue(pmdoc.BlockIDAttr); held == id {
				return element, index
			}
		}
	}
	t.Fatalf("the page's document holds no plan_task %s", id)
	return nil, 0
}

func setTaskSize(id string, size any) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		task, _ := sizeTask(t, doc.GetXmlFragment(fragmentName), id)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { task.SetAttributeValue(tx, "size", size) })
	}
}

func writeSizedTask(tx *crdt.Transaction, fragment *crdt.YXmlFragment, index int, id string, size float64) {
	task := crdt.NewYXmlElement("plan_task")
	fragment.InsertElement(tx, index, task)
	task.SetAttribute(tx, pmdoc.BlockIDAttr, id)
	task.SetAttributeValue(tx, "size", size)
	paragraph := crdt.NewYXmlElement("paragraph")
	task.InsertElement(tx, 0, paragraph)
	text := crdt.NewYXmlText()
	paragraph.InsertText(tx, 0, text)
	text.Insert(tx, 0, "Written again.", nil)
}

func writeTaskAgain(id string, size float64) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		fragment := doc.GetXmlFragment(fragmentName)
		_, index := sizeTask(t, fragment, id)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) {
			fragment.Delete(tx, index, 1)
			writeSizedTask(tx, fragment, index, id, size)
		})
	}
}

func newSizedTask(id string, size float64) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		fragment := doc.GetXmlFragment(fragmentName)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), id, size) })
	}
}

func editHeldTaskTexts(t *testing.T, doc *crdt.Doc) []byte {
	fragment := doc.GetXmlFragment(fragmentName)
	zero, _ := sizeTask(t, fragment, "zero")
	big, _ := sizeTask(t, fragment, "big")
	texts := []*crdt.YXmlText{firstPageText(t, zero), firstPageText(t, big)}
	return docspeer.Transact(doc, func(tx *crdt.Transaction) {
		for _, text := range texts {
			text.Insert(tx, 0, "Still ", nil)
		}
	})
}

type sizeHoldStep struct {
	change func(*testing.T, *crdt.Doc) []byte
	taken  bool
}

func sizeHoldRows() []struct {
	name  string
	steps []sizeHoldStep
} {
	return []struct {
		name  string
		steps []sizeHoldStep
	}{
		{"writing again the task that holds 0, as a move does", []sizeHoldStep{{writeTaskAgain("zero", 0), true}}},
		{"writing again the task that holds 20000, as a move does", []sizeHoldStep{{writeTaskAgain("big", 20000), true}}},
		{"setting the count the task holds, 0, again", []sizeHoldStep{{setTaskSize("zero", float64(0)), true}}},
		{"editing the text of the tasks that hold 0 and 20000", []sizeHoldStep{{editHeldTaskTexts, true}}},
		{"setting 10000", []sizeHoldStep{{setTaskSize("plain", float64(10000)), true}}},
		{"setting 0", []sizeHoldStep{{setTaskSize("plain", float64(0)), false}}},
		{"setting 10001", []sizeHoldStep{{setTaskSize("plain", float64(10001)), false}}},
		{"setting 90m", []sizeHoldStep{{setTaskSize("plain", "90m"), false}}},
		{"a new task holding 0", []sizeHoldStep{{newSizedTask("fresh", 0), false}}},
		{"a new task holding 10001", []sizeHoldStep{{newSizedTask("fresh", 10001), false}}},
		{"giving the task that holds 0 another count outside the bound", []sizeHoldStep{{setTaskSize("zero", float64(20000)), false}}},
		{"writing the task that holds 0 again with 10001", []sizeHoldStep{{writeTaskAgain("zero", 10001), false}}},
		{"setting 0 again once an update changed the task's 0 to 45", []sizeHoldStep{{setTaskSize("zero", float64(45)), true}, {setTaskSize("zero", float64(0)), false}}},
	}
}

func requireSizeCreated(t *testing.T) {
	t.Helper()
	size := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"}
	if versions, declared := size.Versions(); !declared || versions.CreatableSince > pmdoc.SchemaVersion() {
		t.Fatalf("this build, at block schema %d, does not create %s (%+v)", pmdoc.SchemaVersion(), size, versions)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheSizeBoundJudgesAnUpdateAgainstTheCountsTheDocumentHeld(t *testing.T) {
	t.Parallel()
	requireSizeCreated(t)
	tree, err := pmdoc.Parse(sizeHoldSeed)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range sizeHoldRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			live := copyPageDocument(t, seed, 851)
			fragment := live.GetXmlFragment(fragmentName)
			holds := heldSizesOf(live, fragment)
			live.SetCommitNote(func(_ *crdt.Transaction, view *crdt.ApplyView) any {
				holds.noteCommit(view, fragment)
				return nil
			})
			live.SetApplyCheck(insertedMembershipCheck(fragment, holds, nil))
			writer := copyPageDocument(t, seed, 852)
			for index, step := range row.steps {
				update := step.change(t, writer)
				before := crdt.EncodeStateAsUpdateV1(live, nil)
				err := crdt.ApplyUpdateV1(live, update, "page")
				if step.taken {
					if err != nil {
						t.Fatalf("step %d: the check refused the edit: %v", index, err)
					}
					continue
				}
				if !errors.Is(err, crdt.ErrApplyCheck) || !strings.Contains(err.Error(), `typed block "plan_task" attribute "size"`) {
					t.Fatalf("step %d: the check answered the edit %v, want a refusal naming size", index, err)
				}
				if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(live, nil)) {
					t.Fatalf("step %d: the refused edit changed the document", index)
				}
			}
		})
	}
}

func TestAGuardedLandingIsJudgedAgainstTheCountsTheDurableRowsBeforeItLeft(t *testing.T) {
	t.Parallel()
	requireSizeCreated(t)
	tree, err := pmdoc.Parse(sizeHoldSeed)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	writer := copyPageDocument(t, seed, 861)
	changed := setTaskSize("zero", float64(45))(t, writer)
	setBack := setTaskSize("zero", float64(0))(t, writer)
	scratch := copyPageDocument(t, seed, 862)
	if err := restoreGuardedScratch(scratch, setBack); err != nil {
		t.Fatal(err)
	}
	if scratch.PendingStats().Guarded == 0 {
		t.Fatal("the guarded part that sets zero back to 0 did not wait for the row before it")
	}
	if err := decodeStoredState(scratch, changed); err != nil {
		t.Fatal(err)
	}
	zero, _ := sizeTask(t, scratch.GetXmlFragment(fragmentName), "zero")
	if size, held := zero.GetAttributeValue("size"); held || scratch.PendingStats().Guarded != 0 {
		t.Fatalf("after the durable row the scratch holds zero's size %v (%t), with %d guarded items waiting; want no size, the part's 0 refused", size, held, scratch.PendingStats().Guarded)
	}
}

func TestAScratchKeepsOneIndexOfHeldCountsAcrossRestores(t *testing.T) {
	t.Parallel()
	requireSizeCreated(t)
	tree, err := pmdoc.Parse(sizeHoldSeed)
	if err != nil {
		t.Fatal(err)
	}
	seed, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	durable := copyPageDocument(t, seed, 871)
	toForty := setTaskSize("zero", float64(45))(t, durable)
	backToZero := setTaskSize("zero", float64(0))(t, durable)
	texts := editHeldTaskTexts(t, copyPageDocument(t, seed, 872))
	again := setTaskSize("zero", float64(0))(t, copyPageDocument(t, seed, 873))

	scratch := copyPageDocument(t, seed, 874)
	if err := restoreGuardedScratch(scratch, texts); err != nil {
		t.Fatalf("the first restore, of a part that writes no size: %v", err)
	}
	for _, row := range [][]byte{toForty, backToZero} {
		if err := decodeStoredState(scratch, row); err != nil {
			t.Fatal(err)
		}
	}
	zero, _ := sizeTask(t, scratch.GetXmlFragment(fragmentName), "zero")
	if size, held := zero.GetAttributeValue("size"); !held || fmt.Sprint(size) != "0" {
		t.Fatalf("after the durable rows zero holds size %v (%t), want 0", size, held)
	}
	before := crdt.EncodeStateAsUpdateV1(scratch, nil)
	if err := restoreGuardedScratch(scratch, again); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(scratch, nil)) {
		t.Fatal("the second restore landed a part that writes 0 on the task whose 0 a durable row revoked; want it dropped")
	}
}
<<<<<<< ours
||||||| base

// This build creates plan_task's size, so a page's update sets or changes a size only to a whole
// number of minutes from 1 to 10,000, as every write does (pmdoc.SetOutsideBound): it refuses 0,
// 10001 and the string 90m on a task, and 0 and 10001 on a new task, and takes 10000. A count
// outside that bound a task held when the room loaded is kept where an update writes it again on
// that task: the same count set again, the task deleted and written again in one update as a move
// writes it, and an edit of the task's text, which writes no size. Another count outside the bound
// on that task is refused, and so is the count the task held once an update has changed it to 45
// (sizeHoldRows). Each refusal closes the page, leaves the room as it was, and logs the refused
// attribute.
func TestAPageUpdateSetsASizeInsideTheBoundAndKeepsOneATaskHeld(t *testing.T) {
	t.Parallel()
	requireSizeCreated(t)
	for _, row := range sizeHoldRows() {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, sizeHoldSeed)
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 841)
			for index, step := range row.steps {
				update := step.change(t, writer)
				before := crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)
				answered := len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(update))
				if step.taken {
					page.readUntil("the edit's answer", func() bool { return len(page.statuses) > answered })
					if page.statuses[answered] != 1 {
						t.Fatalf("step %d: the room answered the edit %v, want it taken", index, page.statuses[answered:])
					}
					continue
				}
				page.readToTheEnd("the edit's refusal")
				var closed *gws.CloseError
				if !errors.As(page.ended, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
					t.Fatalf("step %d: the page ended with %v, want the refusal's close", index, page.ended)
				}
				if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)) {
					t.Fatalf("step %d: the refused edit changed the room", index)
				}
				if lines := logs.Lines("dispatch: refuse a page's"); !strings.Contains(lines, `inserted="attribute \"size\""`) {
					t.Fatalf("step %d: the refusal's log names no size: %s", index, lines)
				}
			}
			if lines := logs.Lines("dispatch: refuse a page's"); row.steps[len(row.steps)-1].taken && lines != "" {
				t.Fatalf("a taken edit was logged as refused: %s", lines)
			}
		})
	}
}
=======

// If this test fails because it is brittle, delete it.
func TestAPageUpdateSetsASizeInsideTheBoundAndKeepsOneATaskHeld(t *testing.T) {
	t.Parallel()
	requireSizeCreated(t)
	for _, row := range sizeHoldRows() {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, sizeHoldSeed)
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 841)
			for index, step := range row.steps {
				update := step.change(t, writer)
				before := crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)
				answered := len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(update))
				if step.taken {
					page.readUntil("the edit's answer", func() bool { return len(page.statuses) > answered })
					if page.statuses[answered] != 1 {
						t.Fatalf("step %d: the room answered the edit %v, want it taken", index, page.statuses[answered:])
					}
					continue
				}
				page.readToTheEnd("the edit's refusal")
				var closed *gws.CloseError
				if !errors.As(page.ended, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
					t.Fatalf("step %d: the page ended with %v, want the refusal's close", index, page.ended)
				}
				if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)) {
					t.Fatalf("step %d: the refused edit changed the room", index)
				}
				if lines := logs.Lines("dispatch: refuse a page's"); !strings.Contains(lines, `inserted="attribute \"size\""`) {
					t.Fatalf("step %d: the refusal's log names no size: %s", index, lines)
				}
			}
			if lines := logs.Lines("dispatch: refuse a page's"); row.steps[len(row.steps)-1].taken && lines != "" {
				t.Fatalf("a taken edit was logged as refused: %s", lines)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARefusalIsLoggedOnceWithItsRoomConnectionAndCause(t *testing.T) {
	t.Parallel()
	_, room, page, _, logs := pageCheckRoom(t, "")
	u := pageChild("requirement", "bullet_list")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 825))
	page.sendSync(ygsync.EncodeUpdate(u))
	page.readToTheEnd("refusal log")
	lines := logs.Lines("dispatch: refuse a page's")
	for _, field := range []string{room, "connection=", "actor=", "client=825", "block=requirement", "type=requirement", "bullet_list", `never admits child \"bullet_list\"`, "error="} {
		if !strings.Contains(lines, field) {
			t.Fatalf("log misses %s: %s", field, lines)
		}
	}
	if strings.Count(lines, "dispatch: refuse a page's") != 1 {
		t.Fatal(lines)
	}
	got := refusedClientClocks([]crdt.ID{{Client: 3, Clock: 9}, {Client: 2, Clock: 7}, {Client: 3, Clock: 4}})
	if !reflect.DeepEqual(got, [][2]uint64{{2, 7}, {3, 4}}) {
		t.Fatalf("refusal minima = %v", got)
	}

	const secret = "sk-live-7f3a9c41-page-refusal-value"
	valueRule := `rule="` + pmdoc.ErrUnknownElement.Error() + `"`
	s, valueRoom, valuePage, parkedPage, valueLogs := pageCheckRoom(t, "")
	refused := pageAttribute("check", "surface", secret)(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(valuePage.doc, nil), 835))
	valuePage.sendSync(ygsync.EncodeUpdate(refused))
	valuePage.readToTheEnd("the refused value's close")
	lines = valueLogs.Lines("dispatch: refuse a page's")
	for _, field := range []string{valueRoom, "connection=", "actor=", "client=835", "block=check", "type=check", `inserted="attribute \"surface\""`, valueRule, "error="} {
		if !strings.Contains(lines, field) {
			t.Fatalf("the refused value's log misses %s: %s", field, lines)
		}
	}

	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(parkedPage.doc, nil), 836)
	fragment := writer.GetXmlFragment(fragmentName)
	check, paragraph, run := crdt.NewYXmlElement("check"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
	predecessor := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		fragment.InsertElement(tx, 0, check)
		check.SetAttribute(tx, pmdoc.BlockIDAttr, "parked-check")
		check.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Parked.", nil)
	})
	parked := pageAttribute("check", "surface", secret)(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(writer, nil), 837))
	done := make(chan error, 1)
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { done <- err }
	answered := len(parkedPage.statuses)
	parkedPage.sendSync(ygsync.EncodeUpdate(parked))
	parkedPage.readUntil("the parked value's acknowledgement", func() bool { return len(parkedPage.statuses) == answered+1 })
	if parkedPage.statuses[answered] != 1 || s.srv.GetDoc(valueRoom).PendingStats().Guarded == 0 {
		t.Fatal("the value set on a check the room lacks was not acknowledged and parked")
	}
	parkedPage.sendSync(ygsync.EncodeUpdate(predecessor))
	parkedPage.readUntil("the new check's acknowledgement", func() bool { return len(parkedPage.statuses) == answered+2 })
	if parkedPage.statuses[answered+1] != 1 {
		t.Fatal("the page adding the check was refused")
	}
	if err := testwait.Receive(t, "the parked value's durable refusal", done); err != nil {
		t.Fatal(err)
	}
	lines = valueLogs.Lines("dispatch: refuse a parked part")
	for _, field := range []string{valueRoom, "client=837", "block=parked-check", "type=check", `inserted="attribute \"surface\""`, valueRule, "error="} {
		if !strings.Contains(lines, field) {
			t.Fatalf("the parked value's log misses %s: %s", field, lines)
		}
	}
	if strings.Count(lines, "dispatch: refuse a parked part") != 1 {
		t.Fatal(lines)
	}
	if logged := valueLogs.Lines(""); strings.Contains(logged, secret) {
		t.Fatalf("a log line holds the refused value:\n%s", logged)
	}
}
>>>>>>> theirs
