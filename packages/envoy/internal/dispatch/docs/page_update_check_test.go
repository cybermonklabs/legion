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

// pageCheckPair is an order-dependent pair of page updates written from base, a state of
// pageCheckSeed: deletion, client 815's, deletes the requirement, and list, client 816's, inserts a
// bullet_list into it. The check refuses list where it judges it before deletion applies, and
// judges nothing of it after, since it skips what lands under a deleted parent
// (membershipLocations).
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

// requireNoRequirementOrList fails t unless the room, a fresh load of its stored history and page,
// a page's copy of the document, each hold neither a live requirement nor a live list.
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

// pageFrame is one read of a page's socket: the room's message, or the error that ended the reads.
type pageFrame struct {
	message []byte
	err     error
}

// readPageFrames hands each read of connection to the channel it returns, from a goroutine that
// owns the socket's reads from now on. A test that waits a span for no answer needs it:
// statusFramePage's reads fail the test at their deadline, and gorilla/websocket reads nothing
// after a read that timed out. The goroutine stops at the socket's end, which the page's cleanup
// brings, and sends nothing once t has ended.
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

// pageFrameStatus takes one read of readPageFrames as statusFramePage takes its own: a sync message
// is applied to doc, and a SyncStatus answers its flag and true. A read that ended the socket fails
// t.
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
	// The traced pool is live: the counter is not an unconnected stand-in.
	if _, err := traced.Pool.Exec(context.Background(), `select 1`); err != nil {
		t.Fatal(err)
	}
	if counter.Count() != before+1 {
		t.Fatal("statement counter did not observe its control query")
	}
}

// sizeHoldSeed is a plan whose tasks hold sizes as builds of 16 to 18 stored them: zero holds 0
// and big 20000, counts outside the bound a write sets a size within, and plain holds 45.
const sizeHoldSeed = ":::plan_task{#zero size=\"0m\"}\nZero.\n:::\n\n:::plan_task{#big size=\"20000m\"}\nBig.\n:::\n\n:::plan_task{#plain size=\"45\"}\nPlain.\n:::\n"

// sizeTask is the top-level plan_task of fragment whose block id is id, and its index.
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

// setTaskSize is a page's edit that gives the task id size, a value as Yjs carries it.
func setTaskSize(id string, size any) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		task, _ := sizeTask(t, doc.GetXmlFragment(fragmentName), id)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { task.SetAttributeValue(tx, "size", size) })
	}
}

// writeSizedTask writes, at index of fragment, a plan_task of id holding size and a paragraph.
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

// writeTaskAgain is a page's edit that deletes the task id and writes it again in its place, under
// its id, holding size: what a browser's editor sends for a block it moves.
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

// newSizedTask is a page's edit that writes a new task id holding size at the document's end.
func newSizedTask(id string, size float64) func(*testing.T, *crdt.Doc) []byte {
	return func(t *testing.T, doc *crdt.Doc) []byte {
		fragment := doc.GetXmlFragment(fragmentName)
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { writeSizedTask(tx, fragment, fragment.Len(), id, size) })
	}
}

// editHeldTaskTexts is a page's edit of the text of the tasks zero and big, which writes no size.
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

// sizeHoldStep is one page edit of a sizeHoldSeed document, and whether the check takes it.
type sizeHoldStep struct {
	change func(*testing.T, *crdt.Doc) []byte
	taken  bool
}

// sizeHoldRows are the edits of a sizeHoldSeed document, in turn, that the size bound of this
// build's page update check takes and refuses; each row ends at its first refusal.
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

// requireSizeCreated fails t unless this build creates plan_task's size.
func requireSizeCreated(t *testing.T) {
	t.Helper()
	size := pmdoc.Element{Kind: pmdoc.AttributeElement, Block: "plan_task", Name: "size"}
	if versions, declared := size.Versions(); !declared || versions.CreatableSince > pmdoc.SchemaVersion() {
		t.Fatalf("this build, at block schema %d, does not create %s (%+v)", pmdoc.SchemaVersion(), size, versions)
	}
}

// The page update check and its index of held counts, on a document with no room: each row of
// sizeHoldRows is applied to a copy of a sizeHoldSeed document whose check holds its counts
// (heldSizesOf), and whose commit note keeps them as the room's does (heldSizes.noteCommit). A
// refused update names size and leaves the document as it was.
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

// A scratch read of guarded history (restoreGuardedScratch) keeps its counts as a room does. A
// guarded part that sets task zero's held 0 back waits for the durable row that changed it to 45,
// since it comes after that row in its client's order; once the row lands and unblocks it, the part
// is judged against the counts the row left, so its 0 is refused. Its deletion of the 45, which the
// check does not judge, still applies, so zero holds no size; it never holds 0.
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

// A fold restores one guarded part after another onto one scratch document, and the counts the
// first restore held stay the index of every later one: a count a durable row revoked stays
// revoked when a later row sets it again, since the index gains no entry after the first call. Here
// task zero holds 0 at the first restore, a durable row changes it to 45 and a later one back to 0,
// and the guarded part of the second restore that writes 0 again is refused. An index rebuilt for
// each call would hold zero's 0 again and admit it.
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
