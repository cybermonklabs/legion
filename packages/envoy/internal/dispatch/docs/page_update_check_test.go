package docs

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/provider/websocket"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

func pageCheckRoom(t *testing.T, seed string) (*Service, string, *statusFramePage, *statusFramePage, *storetest.LockedLog) {
	t.Helper()
	return pageCheckRoomJudged(t, seed, nil)
}

// pageCheckRoomJudged installs judged before the room's first load, where the room's check reads
// the service's test seam once.
func pageCheckRoomJudged(t *testing.T, seed string, judged func(crdt.InsertedItem)) (*Service, string, *statusFramePage, *statusFramePage, *storetest.LockedLog) {
	t.Helper()
	if seed == "" {
		seed = pageCheckSeed
	}
	logs, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	room := createDocument(t, database, seed)
	tree, err := pmdoc.Parse(seed)
	if err != nil {
		t.Fatal(err)
	}
	// Seed from the saved version, including readable kinds this build may not create yet.
	update, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, NewPgVersioned(database), room, update)
	s := newTestServiceOnTo(t, database, logger)
	s.settle = time.Hour
	s.pageCheckJudged = judged
	server := newTestServer(t, s)
	a := dialWritableStatusFramePage(t, server.URL, room)
	a.handshake()
	b := dialWritableStatusFramePage(t, server.URL, room)
	b.handshake()
	waitForLandedAppends(t, s, room)
	return s, room, a, b, logs
}

func requirePageStillOpen(t *testing.T, p *statusFramePage) {
	t.Helper()
	statuses := len(p.statuses)
	probe := newDocumentCopy()
	testcleanup.Add(t, probe.Destroy)
	m := probe.GetMap("page-check-barrier")
	update := docspeer.Transact(probe, func(tx *crdt.Transaction) { m.Set(tx, "barrier", true) })
	p.sendSync(ygsync.EncodeUpdate(update))
	p.readUntil("page's barrier answer", func() bool { return len(p.statuses) > statuses })
	if p.statuses[len(p.statuses)-1] != 1 {
		t.Fatalf("barrier refused: %v", p.statuses)
	}
}

func encodeSyncStep2Update(update []byte) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(uint64(ygsync.MsgSyncStep2))
		e.WriteVarBytes(update)
	})
}

func pageRefusalMessages(t *testing.T, lines []string) (pairs [][2]uint64, statelessAt, statusAt int) {
	t.Helper()
	statelessAt, statusAt = -1, -1
	for i, line := range lines {
		if !strings.HasPrefix(line, "read ") {
			continue
		}
		message, e := hex.DecodeString(strings.TrimPrefix(line, "read "))
		if e != nil {
			t.Fatal(e)
		}
		_, kind, n, ok := documentMessageKind(message)
		if !ok {
			t.Fatal("unnamed response")
		}
		switch kind {
		case hocuspocusStatelessType:
			payload, e := encoding.NewDecoder(message[n:]).ReadVarString()
			if e != nil {
				t.Fatal(e)
			}
			if !strings.HasPrefix(payload, contracts.DocumentUpdateRefusedMessagePrefix) {
				continue
			}
			if statelessAt >= 0 {
				t.Fatal("two refusal messages for one page apply")
			}
			statelessAt = i
			if e := json.Unmarshal([]byte(strings.TrimPrefix(payload, contracts.DocumentUpdateRefusedMessagePrefix)), &pairs); e != nil {
				t.Fatal(e)
			}
		case hocuspocusSyncStatusType:
			flag, e := encoding.NewDecoder(message[n:]).ReadVarUint()
			if e != nil {
				t.Fatal(e)
			}
			if flag == 0 {
				statusAt = i
			}
		}
	}
	return
}

func TestAPageUpdateThatInsertsWhatTheSchemaNeverAdmitsHasNoEffect(t *testing.T) {
	t.Parallel()
	for _, row := range pageRefusalRows() {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, other, logs := pageCheckRoom(t, row.seed)
			before := crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)
			rows := storedRows(t, s.store, room)
			text, err := s.Text(context.Background(), room)
			if err != nil {
				t.Fatal(err)
			}
			writer := copyPageDocument(t, before, 807)
			update := row.change(t, writer)
			// Prove this fixture reaches integration in the unguarded, unchecked path.
			control := copyPageDocument(t, before, 808)
			controlErr := decodeStoredState(control, update)
			if row.decoder {
				if controlErr == nil {
					t.Fatal("decoder control did not fail")
				}
			} else if controlErr != nil || bytes.Equal(before, crdt.EncodeStateAsUpdateV1(control, nil)) {
				t.Fatalf("control never integrated the fixture: %v", controlErr)
			}
			start := len(page.lines)
			page.sendSync(ygsync.EncodeUpdate(update))
			if row.decoder {
				page.readUntil("decoder failure's unrefused answer", func() bool { return len(page.statuses) == 2 })
			} else {
				page.readToTheEnd("schema refusal")
			}
			pairs, message, status := pageRefusalMessages(t, page.lines[start:])
			if row.decoder {
				if len(pairs) > 0 || page.ended != nil || page.statuses[len(page.statuses)-1] != 0 {
					t.Fatalf("decoder failure got refusal handling: %v %v", pairs, page.ended)
				}
				if lines := logs.Lines("dispatch: refuse a page's"); lines != "" {
					t.Fatal(lines)
				}
			} else {
				var close *gws.CloseError
				if !errors.As(page.ended, &close) || close.Code != contracts.DocumentTooLargeCloseCode || close.Text != contracts.DocumentUpdateRefusedCloseReason {
					t.Fatalf("close = %v", page.ended)
				}
				if len(pairs) != 1 || pairs[0][0] != 807 || message < 0 || status <= message {
					t.Fatalf("refusal order/pairs: %v stateless=%d status=%d", pairs, message, status)
				}
				ids, e := crdt.ContentIDsFromUpdateV1(update)
				if e != nil {
					t.Fatal(e)
				}
				if !ids.Inserts.Has(807, pairs[0][1]) {
					t.Fatal("refusal clock does not name an inserted item")
				}
				lines := logs.Lines("dispatch: refuse a page's")
				if strings.Count(lines, "dispatch: refuse a page's") != 1 || !strings.Contains(lines, room) || !strings.Contains(lines, "connection=") || !strings.Contains(lines, "client=807") || !strings.Contains(lines, "error=") {
					t.Fatalf("refusal log: %s", lines)
				}
			}
			if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)) {
				t.Fatal("refused update changed room bytes")
			}
			requireRowsAsStored(t, s.store, room, rows)
			after, e := s.Text(context.Background(), room)
			if e != nil || !reflect.DeepEqual(after, text) {
				t.Fatalf("API read changed: %v %v", after, e)
			}
			// An explicit document answer is a barrier after every earlier relay on this socket.
			updates, step2s := other.updates, other.step2s
			other.sendSync(ygsync.EncodeSyncStep1(other.doc))
			other.readUntil("other page's read barrier", func() bool { return other.step2s > step2s })
			if other.updates != updates {
				t.Fatal("refused frame reached the other page")
			}
		})
	}
	// Beside a widened block the document holds, a page of this release edits as it does anywhere:
	// a second list in the held requirement, typing in its list item, and one update that deletes
	// the document's only widened block and inserts it at another top-level place, as a native drop
	// does, which the check judges against the shapes the room held before the update, apply; the
	// room holds the shape once still, and no read floor is stored for a shape it already held.
	for _, row := range []struct {
		name   string
		change func(*testing.T, *crdt.Doc) []byte
	}{
		{name: "a list added beside a held list", change: listInto("requirement", "A second list beside the held one.")},
		{name: "typing inside a held list item", change: func(t *testing.T, d *crdt.Doc) []byte {
			text := firstPageText(t, elementOfType(t, d.GetXmlFragment(fragmentName), "list_item"))
			return docspeer.Transact(d, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Typed ", nil) })
		}},
		{name: "a drop that moves the document's only widened block", change: dropRequirementToTheEnd},
	} {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, _, logs := pageCheckRoom(t, listSeed)
			u := row.change(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 842))
			page.sendSync(ygsync.EncodeUpdate(u))
			page.readUntil("the room's answer to the page's edit", func() bool { return len(page.statuses) == 2 })
			if page.statuses[1] != 1 || page.ended != nil {
				t.Fatalf("the page's edit beside the held list was answered %v and its socket ended (%v)", page.statuses, page.ended)
			}
			if !pageHolds(t, s.srv.GetDoc(room), u) {
				t.Fatal("the room does not hold the page's edit")
			}
			rendering := roomRenderingOf(t, s, room)
			var held int32
			s.srv.GetDoc(room).View(func(*crdt.ApplyView) { held = rendering.shapeCounts[widenedShape("requirement")] })
			if held != 1 {
				t.Fatalf("the room counts %d blocks holding the requirement's widened shape, want 1", held)
			}
			requireReadFloor(t, s.persistence, room, 0, "after an edit beside a shape the room held")
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatal(lines)
			}
		})
	}
	// The rule follows the document as it stands: once its one list is deleted, a new list is
	// creation again, which this build refuses, and the stored read floor, which never falls, still
	// refuses a page at 19.
	t.Run("a list into a document that held one and deleted it", func(t *testing.T) {
		s, room, serverURL, _ := gateRoom(t, listSeed, slog.LevelWarn, nil)
		// The list's introduction stored the document's read floor, as a creator build's write does.
		if err := s.persistence.RaiseReadFloor(context.Background(), room, listVersion); err != nil {
			t.Fatal(err)
		}
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		requirement := elementOfType(t, p.doc.GetXmlFragment(fragmentName), "requirement")
		p.sendSync(ygsync.EncodeUpdate(docspeer.Transact(p.doc, func(tx *crdt.Transaction) { requirement.Delete(tx, 1, 1) })))
		p.readUntil("the room's answer to the list's deletion", func() bool { return len(p.statuses) == 3 })
		if p.statuses[2] != 1 {
			t.Fatalf("the list's deletion was answered %v", p.statuses)
		}
		list := listInto("requirement", "A list into a requirement that held one.")(t, p.doc)
		p.sendSync(ygsync.EncodeUpdate(list))
		if answered := p.barrier("the page's barrier after the new list"); answered || !closedWith(p, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason) {
			t.Errorf("the page was answered %t and ended with %v, want it closed with %d %s", answered, p.ended, contracts.DocumentTooLargeCloseCode, contracts.DocumentUpdateRefusedCloseReason)
		}
		if findElement(copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 843).GetXmlFragment(fragmentName), "bullet_list") != nil {
			t.Fatal("the room holds the new list")
		}
		requireRefusedBelow(t, serverURL, room, belowList, "a page at 19 once the list is deleted")
	})
}

// dropRequirementToTheEnd is one update that deletes the document's requirement and inserts it at
// the end of the document with its id, its paragraph and its list, as a native drop of the whole
// block does.
func dropRequirementToTheEnd(t *testing.T, doc *crdt.Doc) []byte {
	t.Helper()
	fragment := doc.GetXmlFragment(fragmentName)
	old := elementOfType(t, fragment, "requirement")
	at := -1
	for index, node := range fragment.Children() {
		if node == old {
			at = index
		}
	}
	return docspeer.Transact(doc, func(tx *crdt.Transaction) {
		fragment.Delete(tx, at, 1)
		requirement, paragraph, run := crdt.NewYXmlElement("requirement"), crdt.NewYXmlElement("paragraph"), crdt.NewYXmlText()
		fragment.InsertElement(tx, fragment.Len(), requirement)
		requirement.SetAttribute(tx, pmdoc.BlockIDAttr, "requirement")
		requirement.InsertElement(tx, 0, paragraph)
		paragraph.InsertText(tx, 0, run)
		run.Insert(tx, 0, "Required.", nil)
		insertList(tx, requirement, 1, "Listed.")
	})
}

func TestAPageUpdateThatOnlyBreaksACountOrOrderRuleApplies(t *testing.T) {
	t.Parallel()
	rows := []pageCheckRow{
		{name: "empty-list", change: pageChild("", "bullet_list")},
		{name: "second-paragraph-in-a-table-cell", seed: "| A |\n| - |\n| B |\n", change: pageChild("table_cell", "paragraph")},
		{name: "table-without-header-row", seed: "| A |\n| - |\n| B |\n", change: func(t *testing.T, d *crdt.Doc) []byte {
			table := elementOfType(t, d.GetXmlFragment(fragmentName), "table")
			return docspeer.Transact(d, func(tx *crdt.Transaction) { table.Delete(tx, 0, 1) })
		}},
		{name: "list-item-starting-with-a-heading", seed: "- item\n", change: func(t *testing.T, d *crdt.Doc) []byte {
			item := elementOfType(t, d.GetXmlFragment(fragmentName), "list_item")
			return docspeer.Transact(d, func(tx *crdt.Transaction) { item.InsertElement(tx, 0, crdt.NewYXmlElement("heading")) })
		}},
		{name: "turn-into-callout-inside-an-ask", seed: ":::ask{#ask}\nQuestion?\n:::\n", change: pageChild("ask", "callout")},
		{name: "deleting-the-last-paragraph-of-a-requirement", change: func(t *testing.T, d *crdt.Doc) []byte {
			r := elementOfType(t, d.GetXmlFragment(fragmentName), "requirement")
			return docspeer.Transact(d, func(tx *crdt.Transaction) { r.Delete(tx, 0, r.Len()) })
		}},
		{name: "content-inside-a-deleted-parent", change: func(t *testing.T, d *crdt.Doc) []byte {
			f := d.GetXmlFragment(fragmentName)
			r := elementOfType(t, f, "requirement")
			index := 0
			for i, n := range f.Children() {
				if n == r {
					index = i
				}
			}
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				r.InsertElement(tx, 0, crdt.NewYXmlElement("bullet_list"))
				f.Delete(tx, index, 1)
			})
		}},
		{name: "core-attribute-with-a-typed-block-attribute-name", change: pageAttribute("paragraph", "urgency", "high")},
		{name: "unknown-entry-in-a-mark-payload", change: pageMark("paragraph", "link", map[string]any{"href": "https://example.com", "future": true})},
		{name: "malformed-entry-in-a-mark-payload", change: pageMark("paragraph", "link", map[string]any{"href": false})},
		{name: "at-the-tree-bound", change: pageDepth(pmdoc.MaxTreeDepth)},
		{name: "at-the-attribute-nesting-bound", change: pageAttribute("paragraph", "nested", crafted.NestedValue(100))},
		{name: "mark-attribute-depth99", change: func(t *testing.T, d *crdt.Doc) []byte {
			u, e := crafted.NestedLinkUpdate(d, crafted.NestedValue(99))
			if e != nil {
				t.Fatal(e)
			}
			return u
		}},
		{name: "pasted-ask-with-null-server-attributes", seed: ":::ask{#ask}\nQuestion?\n:::\n", change: func(t *testing.T, d *crdt.Doc) []byte {
			a := elementOfType(t, d.GetXmlFragment(fragmentName), "ask")
			return docspeer.Transact(d, func(tx *crdt.Transaction) {
				for _, key := range pmdoc.ServerAttributes("ask") {
					a.SetAttributeValue(tx, key, nil)
				}
			})
		}},
		{name: "string-embed-is-text", change: func(t *testing.T, d *crdt.Doc) []byte {
			text := crafted.FirstText(d.GetXmlFragment(fragmentName))
			return docspeer.Transact(d, func(tx *crdt.Transaction) { text.InsertEmbed(tx, 0, "carried text", nil) })
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			s, room, page, other, logs := pageCheckRoom(t, row.seed)
			writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 809)
			update := row.change(t, writer)
			// The same update applied without the check must integrate: the row tests the
			// count or order rule, not an update the room could never place.
			control := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 810)
			if e := decodeStoredState(control, update); e != nil || control.PendingStats().Items != 0 {
				t.Fatalf("unchecked apply: %v, pending %+v", e, control.PendingStats())
			}
			page.sendSync(ygsync.EncodeUpdate(update))
			page.readUntil("accepted edit's answer", func() bool { return len(page.statuses) == 2 })
			if page.statuses[1] != 1 {
				t.Fatalf("ordinary update got status %v", page.statuses)
			}
			waitForLandedAppends(t, s, room)
			if !pageHolds(t, s.srv.GetDoc(room), update) {
				t.Fatal("the checked room does not hold the ordinary update")
			}
			loaded, e := s.persistence.Load(context.Background(), room)
			if e != nil {
				t.Fatal(e)
			}
			if !pageHolds(t, copyPageDocument(t, loaded.Update, 811), update) {
				t.Fatal("the store does not hold the ordinary update")
			}
			step2s := other.step2s
			other.sendSync(ygsync.EncodeSyncStep1(other.doc))
			other.readUntil("relayed ordinary update and document barrier", func() bool { return other.step2s > step2s })
			if !pageHolds(t, other.doc, update) {
				t.Fatal("the other page did not receive the ordinary update")
			}
			if lines := logs.Lines("dispatch: refuse"); lines != "" {
				t.Fatal(lines)
			}
		})
	}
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

// An update inserts none of the content it leaves deleted, even with gc off. Each live pair must
// still be refused, so a deleted item is never confused with a live one the schema does not admit.
func TestAPageUpdateJudgesOnlyLiveInsertions(t *testing.T) {
	t.Parallel()
	if err := pmdoc.CheckAttribute("ask", "urgency", "urgent"); !errors.Is(err, pmdoc.ErrAttributeValue) {
		t.Fatalf("the fixture's urgency is not a refused typed-block value: %v", err)
	}
	// A row whose content is transient deletes in the same update what it inserted, and applies; a
	// row that leaves its content live is refused.
	for _, row := range []struct {
		name, kind, seed string
		transient        bool
	}{
		// The refused urgency is replaced by an admitted one within the update, with gc off.
		{name: "replaced attribute value", kind: "urgency", seed: ":::ask{#ask}\nQuestion?\n:::\n", transient: true},
		// A live refused urgency must still reach CheckAttribute.
		{name: "live attribute value", kind: "urgency", seed: ":::ask{#ask}\nQuestion?\n:::\n"},
		// A list inserted and then deleted arrives as a real, deleted type, not ContentDeleted.
		{name: "deleted child", kind: "child", transient: true},
		// The same list, left live, must still be refused inside the requirement.
		{name: "live child", kind: "child"},
		// A removed undeclared attribute arrives as a real value, with no live attribute to judge.
		{name: "removed undeclared attribute", kind: "undeclared", transient: true},
		// The same undeclared attribute, left set, must still be refused.
		{name: "live undeclared attribute", kind: "undeclared"},
		// A live NaN never equals itself, so it must not read as a value its key no longer holds.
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
		name string
		// fixture answers an update that inserts each item of deleted and leaves it deleted once
		// applied.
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
		// A code block's text admits only the record marks: the check refuses a page's link there
		// (link-mark-in-code-block), and would refuse a null link format there if it judged it as a
		// mark. Only an origin the check does not judge can put the link there; Server.Inject's is one.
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
		// ygo, as Yjs, inserts a null format only where the range starts inside the marked run: taking
		// the mark off its whole run deletes the run's markers and inserts no format. This removal
		// starts one character in, so its update inserts a null link format.
		u := docspeer.Transact(writer, func(tx *crdt.Transaction) { code.Format(tx, 1, code.Len()-1, crdt.Attributes{"link": nil}) })
		// The same update applied without the check must integrate: the row tests the null format,
		// not an update the room parks.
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
				// The room's own load (onLoadDocument) decodes the stored history before it installs
				// the check, so a stored document that holds what the check refuses loads unjudged.
				// Evict stops the room's armed settlement before it closes the room, so no settlement
				// loads the room again before this row's load.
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

// Every path into a live room that leaves it holding a widened block raises the room's required
// version to that block's read version, judged or not: the page's Update and SyncStep2 and the
// guarded landing, which apply here because this process creates the list (pmdoc.CreateStagedForTest),
// a catch-up batch, a published live write, Server.Inject, and the room's load of a stored history
// that holds the list. The room's commit note counts what every commit leaves, whatever its origin,
// and the load counts what it loaded.
func TestEveryRemoteApplyOfARoomRaisesItsRequiredVersion(t *testing.T) {
	// Not parallel: the judged paths make this process create what its manifest stages
	// (pmdoc.CreateStagedForTest), which is the whole process's.
	for _, path := range []string{"page Update", "page SyncStep2", "guarded landing", "catch-up batch", "published live write", "Server.Inject", "load"} {
		t.Run(path, func(t *testing.T) {
			s, room, page, _, _ := pageCheckRoom(t, "")
			if required, _, _ := roomFactsOf(t, s, room); required >= listVersion {
				t.Fatalf("the room's required version is %d before the list, want below %d", required, listVersion)
			}
			live := s.srv.GetDoc(room)
			u := listInto("requirement", "Listed.")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 839))
			switch path {
			case "page Update", "page SyncStep2":
				stageCreation(t)
				message := ygsync.EncodeUpdate(u)
				if path == "page SyncStep2" {
					message = encodeSyncStep2Update(u)
				}
				page.sendSync(message)
				page.readUntil("the room's answer to the page's list", func() bool { return len(page.statuses) == 2 })
				if page.statuses[1] != 1 {
					t.Fatalf("the page's list was answered %v", page.statuses)
				}
			case "guarded landing":
				stageCreation(t)
				if e := live.ApplyGuardedUpdateV1(u); e != nil {
					t.Fatal(e)
				}
			case "catch-up batch":
				_, open, e := s.applyRemoteBatch(room, live, u, nil)
				if e != nil || !open {
					t.Fatalf("catch-up batch: open=%t err=%v", open, e)
				}
			case "published live write":
				stageCreation(t)
				insertListOp(t, s, room, "requirement", "Listed.")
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
			if path != "published live write" && !pageHolds(t, s.srv.GetDoc(room), u) {
				t.Fatalf("%s did not apply the list to the room", path)
			}
			required, contentSince, holdsList := roomFactsOf(t, s, room)
			if required != listVersion || contentSince != listVersion || !holdsList {
				t.Fatalf("after %s the room's required version is %d, its content since %d and it holds the list %t, want %d, %d and true",
					path, required, contentSince, holdsList, listVersion, listVersion)
			}
		})
	}
}

func TestEveryOutsideSchemaTreeIsJudgedAsAPageUpdate(t *testing.T) {
	t.Parallel()
	verdicts := map[string]struct {
		refuse bool
		why    string
	}{
		"a tree the reader refuses":             {false, "an empty callout breaks only a count rule"},
		"a tree only the renderer refuses":      {false, "a missing blockId is no inserted undeclared attribute"},
		"a paragraph whose text holds an embed": {true, "a non-string embed belongs to no alphabet"},
		"a mark nested past the bound":          {true, "mark payload nesting exceeds the read bound"},
		"a mark on a code block's text":         {true, "strong is not a record mark"},
		"a mark whose value is not an object":   {true, "mark payload is not an object"},
	}
	for _, corruption := range OutsideSchemaCorruptionsForTest {
		t.Run(corruption.Name, func(t *testing.T) {
			verdict, ok := verdicts[corruption.Name]
			if !ok || verdict.why == "" {
				t.Fatal("corruption has no membership verdict and reason")
			}
			db := storetest.Open(t)
			artifact := createDocument(t, db, "Earlier.")
			p := NewPgVersioned(db)
			seed := newDocumentCopy()
			testcleanup.Add(t, seed.Destroy)
			seed.Transact(typeParagraph(seed, "Earlier."))
			appendUpdates(t, p, artifact, crdt.EncodeStateAsUpdateV1(seed, nil))
			before := storedRows(t, db, artifact)
			if e := corruption.Corrupt(context.Background(), db, artifact); e != nil {
				t.Fatal(e)
			}
			after := storedRows(t, db, artifact)
			if len(after) != len(before)+1 {
				t.Fatal("corruption did not write one fixture row")
			}
			live := copyPageDocument(t, before[0].update, 814)
			fragment := live.GetXmlFragment(fragmentName)
			live.SetApplyCheck(pageCheck{fragment: fragment, room: stubRoom{}, admittedOf: func(any) (int, bool) { return 0, false }}.check)
			e := crdt.ApplyUpdateV1(live, after[len(after)-1].update, "page")
			if errors.Is(e, crdt.ErrApplyCheck) != verdict.refuse {
				t.Fatalf("%s: apply=%v, want refusal=%t", verdict.why, e, verdict.refuse)
			}
		})
	}
	if len(verdicts) != len(OutsideSchemaCorruptionsForTest) {
		t.Fatal("verdict inventory contains a removed corruption")
	}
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
		// Registered after the room's service, so it runs before the service shuts down, and a
		// failure leaves no apply of the room blocked in the seam.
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
			live.SetApplyCheck(pageCheck{fragment: live.GetXmlFragment(fragmentName), room: stubRoom{}, admittedOf: func(any) (int, bool) { return 0, false },
				judged: func(crdt.InsertedItem) { count++ }}.check)
			if e := crdt.ApplyUpdateV1(live, u, "page"); e != nil {
				t.Fatal(e)
			}
			if count != row.want {
				t.Fatalf("judged %d items, want %d", count, row.want)
			}
		})
	}
}

// The page apply check on a bare document: a frame of a page admitted below the room's required
// version is refused whatever it does (staleFrameRefusal), and a page at that version applies; a
// list into a requirement, which only the wider rule the shipped manifest declares admits, is
// refused while the room holds no such shape and this build creates none (step 3), and applies
// where the room holds one; a heading under a check, the same. A shape this process creates
// (pmdoc.CreateStagedForTest) into a room that holds none applies once its read floor is stored,
// before the check returns (step 4), and a floor that cannot be stored refuses the page's frame
// (floorWriteFailure) and, for a guarded landing, answers a plain error, so ygo keeps its structs
// guarded.
func TestTheCheckRefusesAStalePageAndAnUncreatableShape(t *testing.T) {
	// Not parallel: some rows make this process create what its manifest stages
	// (pmdoc.CreateStagedForTest), which is the whole process's.
	seed, err := pmdoc.Parse(pageCheckSeed)
	if err != nil {
		t.Fatal(err)
	}
	base, err := encodeDocumentTree(seed)
	if err != nil {
		t.Fatal(err)
	}
	typing := func(t *testing.T, doc *crdt.Doc) []byte {
		text := firstPageText(t, elementOfType(t, doc.GetXmlFragment(fragmentName), "requirement"))
		return docspeer.Transact(doc, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Typed ", nil) })
	}
	held := func(typ string) map[pmdoc.Element]bool { return map[pmdoc.Element]bool{widenedShape(typ): true} }
	errFloor := errors.New("the read floor's store is down")
	for _, row := range []struct {
		name       string
		change     func(*testing.T, *crdt.Doc) []byte
		admitted   int
		landing    bool
		room       stubRoom
		create     bool
		floorErr   error
		stale      bool
		refused    bool
		floorWrite bool
		floor      int
	}{
		{name: "a page admitted below the required version", change: typing, admitted: belowList, room: stubRoom{required: listVersion}, stale: true},
		{name: "a page admitted at the required version", change: typing, admitted: listVersion, room: stubRoom{required: listVersion}},
		{name: "a list into a requirement while the room holds none", change: pageChild("requirement", "bullet_list"), admitted: listVersion, refused: true},
		{name: "a list into a requirement while the room holds one", change: pageChild("requirement", "bullet_list"), admitted: listVersion, room: stubRoom{held: held("requirement")}},
		{name: "a heading under a check while the room holds none", change: pageChild("check", "heading"), admitted: listVersion, refused: true},
		{name: "a heading under a check while the room holds a requirement's", change: pageChild("check", "heading"), admitted: listVersion, room: stubRoom{held: held("requirement")}, refused: true},
		{name: "a list this process creates into a room that holds none", change: pageChild("requirement", "bullet_list"), admitted: listVersion, create: true, floor: listVersion},
		{name: "a list this process creates whose floor cannot be stored", change: pageChild("requirement", "bullet_list"), admitted: listVersion, create: true, floorErr: errFloor, floorWrite: true, floor: listVersion},
		{name: "a guarded landing of a list this process creates whose floor cannot be stored", change: pageChild("requirement", "bullet_list"), landing: true, create: true, floorErr: errFloor, floor: listVersion},
	} {
		t.Run(row.name, func(t *testing.T) {
			if row.create {
				restore := pmdoc.CreateStagedForTest()
				defer restore()
			}
			update := row.change(t, copyPageDocument(t, base, 826))
			live := copyPageDocument(t, base, 827)
			var raised []int
			raiseFloor := func(version int) error {
				raised = append(raised, version)
				return row.floorErr
			}
			admittedOf := func(origin any) (int, bool) {
				if row.landing {
					return 0, false
				}
				return row.admitted, origin == "page"
			}
			live.SetApplyCheck(pageCheck{fragment: live.GetXmlFragment(fragmentName), room: row.room, admittedOf: admittedOf, raiseFloor: raiseFloor}.check)
			var err error
			if row.landing {
				live.SetJudgedOrigins(isGuardedLanding)
				err = live.ApplyGuardedUpdateV1(update)
			} else {
				err = crdt.ApplyUpdateV1(live, update, "page")
			}
			var stale staleFrameRefusal
			if errors.As(err, &stale) != row.stale || (row.stale && stale != (staleFrameRefusal{admitted: row.admitted, required: row.room.required})) {
				t.Errorf("apply = %v, want a stale frame's refusal %t of a page admitted at %d below %d", err, row.stale, row.admitted, row.room.required)
			}
			var refused *crdt.RefusedItemsError
			if errors.As(err, &refused) != row.refused {
				t.Errorf("apply = %v, want the membership check's refusal %t", err, row.refused)
			}
			var floor floorWriteFailure
			if errors.As(err, &floor) != row.floorWrite || (row.floorWrite && (floor.since != row.floor || !errors.Is(err, errFloor))) {
				t.Errorf("apply = %v, want the floor write's failure %t at %d, wrapping the store's error", err, row.floorWrite, row.floor)
			}
			if want := row.floor != 0; (len(raised) == 1 && raised[0] == row.floor) != want || len(raised) > 1 {
				t.Errorf("the check raised the read floor to %v, want %d", raised, row.floor)
			}
			applies := !row.stale && !row.refused && row.floorErr == nil
			if (err == nil) != (applies || row.landing) {
				t.Errorf("apply = %v, want it applied %t", err, applies)
			}
			if row.landing && live.PendingStats().Guarded == 0 {
				t.Error("the guarded landing whose floor could not be stored left no struct guarded, want them kept for a later try")
			}
			if holds := pageHolds(t, live, update); holds != applies {
				t.Errorf("the document holds the update %t after the apply, want %t", holds, applies)
			}
		})
	}
}

// staleFrameRun is what runStaleFrameAcrossWidening leaves: the service, the room, the page
// admitted writable at 19 whose deletion of the requirement waited for the document's lock, a page
// at 20 on the room, and the service's log lines at INFO and above.
type staleFrameRun struct {
	s              *Service
	room           string
	stale, current *statusFramePage
	logs           *storetest.LockedLog
}

// runStaleFrameAcrossWidening has a page admitted writable at 19 send a frame that deletes the
// document's paragraph-only requirement while a commit that puts a list into that requirement holds
// the document's write lock, its note held at beforeCommitClass: the frame passes the refusal of a
// closed socket (beforePeerApply) before that commit's note revokes the page, so its apply takes
// the lock only after the commit, against the required version the commit raised. It returns once
// the commit has returned and the stale page's socket has ended or answered a barrier after the
// frame.
func runStaleFrameAcrossWidening(t *testing.T) staleFrameRun {
	t.Helper()
	var framing atomic.Bool
	reached := make(chan struct{}, 1)
	s, room, serverURL, logs := gateRoom(t, pageCheckSeed, slog.LevelInfo, func(service *Service) {
		service.beforePeerApply = func(string) {
			if framing.CompareAndSwap(true, false) {
				reached <- struct{}{}
			}
		}
	})
	stale := dialPageAt(t, serverURL, room, belowList, true)
	requireAdmitted(t, stale, true)
	current := dialPageAt(t, serverURL, room, listVersion, true)
	requireAdmitted(t, current, true)
	waitForLandedAppends(t, s, room)
	var holding atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	releaseNote := sync.OnceFunc(func() { close(release) })
	hook := func(string) {
		if holding.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
	}
	s.commitHooks.beforeCommitClass.Store(&hook)
	// Registered after the room's service, so it runs before the service shuts down, and a failure
	// leaves no commit of the room held in the note.
	testcleanup.Add(t, releaseNote)
	holding.Store(true)
	committed := make(chan error, 1)
	go func() { committed <- commitListInRoom(s, room, "requirement", "Listed while a stale frame waits.") }()
	testwait.Receive(t, "the list's commit to hold the document's lock in its note", held)
	fragment := stale.doc.GetXmlFragment(fragmentName)
	requirement := elementOfType(t, fragment, "requirement")
	at := -1
	for index, node := range fragment.Children() {
		if node == requirement {
			at = index
		}
	}
	framing.Store(true)
	stale.sendSync(ygsync.EncodeUpdate(docspeer.Transact(stale.doc, func(tx *crdt.Transaction) { fragment.Delete(tx, at, 1) })))
	testwait.Receive(t, "the stale page's deletion to pass the refusal of a closed socket", reached)
	releaseNote()
	if err := testwait.Receive(t, "the list's commit", committed); err != nil {
		t.Fatalf("commit the list: %v", err)
	}
	stale.barrier("the stale page's barrier after its deletion")
	return staleFrameRun{s: s, room: room, stale: stale, current: current, logs: logs}
}

// requireRequirementWithItsList fails t unless doc holds the seed's requirement with its paragraph's
// text and a list.
func requireRequirementWithItsList(t *testing.T, what string, doc *crdt.Doc) {
	t.Helper()
	requirement := findElement(doc.GetXmlFragment(fragmentName), "requirement")
	if requirement == nil {
		t.Fatalf("%s holds no requirement", what)
	}
	if text := crafted.FirstText(&requirement.YXmlFragment); text == nil || text.ToString() != "Required." || findElement(&requirement.YXmlFragment, "bullet_list") == nil {
		t.Fatalf("%s holds the requirement without its text or its list", what)
	}
}

// A frame of a page admitted writable at 19 that was already past the refusal of a closed socket
// when a commit put a list into the requirement it deletes is refused when its apply takes the
// lock, against the required version that commit raised (staleFrameRefusal), and the page is
// closed with DOC_ADMISSION_REVOKED: the requirement, its text and its list stay in the room and in
// the stored history, no other page receives the deletion, and the fleet's re-check logs nothing.
func TestAStaleFrameHeldAcrossTheWideningIsRefusedBeforeAnyEffect(t *testing.T) {
	t.Parallel()
	run := runStaleFrameAcrossWidening(t)
	if !closedWith(run.stale, contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason) {
		t.Errorf("the stale page ended with %v (statuses %v), want it closed with %d", run.stale.ended, run.stale.statuses, contracts.DocumentAdmissionRevokedCloseCode)
	}
	waitForLandedAppends(t, run.s, run.room)
	requireRequirementWithItsList(t, "the room", copyPageDocument(t, crdt.EncodeStateAsUpdateV1(run.s.srv.GetDoc(run.room), nil), 840))
	loaded, err := run.s.persistence.Load(context.Background(), run.room)
	if err != nil {
		t.Fatal(err)
	}
	requireRequirementWithItsList(t, "a fresh load of the stored history", copyPageDocument(t, loaded.Update, 841))
	requireAdmitted(t, run.current, true)
	requireRequirementWithItsList(t, "the page at 20", run.current.doc)
	if lines := run.logs.Lines("dispatch: close a writable document socket the live server processes no longer admit"); lines != "" {
		t.Fatalf("the fleet's re-check closed a socket:\n%s", lines)
	}
}

// The refusal of a stale frame is logged once, at WARN, with the room, the connection, the actor,
// the version the page was admitted at and the room's required version. The frame comes on the
// context of a socket admitted writable at 19 to a room whose list requires 20, so the stale-frame
// step answers it. On a live socket the commit that raised the room's version can close the page
// before its frame applies, which ends the frame with nothing to log
// (runStaleFrameAcrossWidening), so this row hands the frame to onPeerUpdate itself.
func TestAStaleFrameRefusalIsLoggedOnceWithItsFields(t *testing.T) {
	t.Parallel()
	s, room, _, _, logs := pageCheckRoom(t, listSeed)
	live := s.srv.GetDoc(room)
	if required, _, _ := roomFactsOf(t, s, room); required != listVersion {
		t.Fatalf("the room requires %d, want the list's %d", required, listVersion)
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	testcleanup.Add(t, func() { cancel(nil) })
	admission := &schemaAdmission{
		key:      schemaAdmissionKey{room: room, token: strconv.Itoa(belowList)},
		page:     schemaPageOf(page(belowList, belowList)),
		writable: true,
		cancel:   cancel,
	}
	s.schemaAdmissions.admit(admission)
	const connection = 41
	ctx = context.WithValue(ctx, connectionContextKey{}, &connectionState{room: room, id: connection, caller: SocketCaller{Actor: classifiedAgent}, admission: admission})
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), 856)
	text := firstPageText(t, elementOfType(t, writer.GetXmlFragment(fragmentName), "requirement"))
	update := docspeer.Transact(writer, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Typed ", nil) })
	origin := &pageUpdateCheckPage{name: "a page admitted at 19"}
	err := s.onPeerUpdate(websocket.PeerUpdateInfo{Room: room, Doc: live, Update: update, Origin: origin, Context: ctx}, func() error {
		return crdt.ApplyUpdateV1(live, update, origin)
	})
	var closed *websocket.PeerClose
	if !errors.As(err, &closed) || closed.Code != contracts.DocumentAdmissionRevokedCloseCode {
		t.Fatalf("the stale frame was answered %v, want the close %d", err, contracts.DocumentAdmissionRevokedCloseCode)
	}
	const line = "dispatch: refuse a document update from a page admitted below the document's read version"
	lines := logs.Lines(line)
	if strings.Count(lines, line) != 1 {
		t.Fatalf("the stale frame's refusal logged %d times:\n%s", strings.Count(lines, line), lines)
	}
	for _, field := range []string{"level=WARN", "room=" + room, fmt.Sprintf("connection=%d", connection), "actor=", fmt.Sprintf("admitted=%d", belowList), fmt.Sprintf("required=%d", listVersion)} {
		if !strings.Contains(lines, field) {
			t.Fatalf("the stale frame's refusal misses %s: %s", field, lines)
		}
	}
}

// A frame whose context carries no connection has no page version to be admitted at, so it counts
// as admitted at none: the stale-frame step refuses it in a room that requires any version and
// closes it with DOC_ADMISSION_REVOKED before it has any effect. Only a direct call, which passes
// no context, counts as a page of this build.
func TestAFrameWhoseContextCarriesNoConnectionIsRefusedAsStale(t *testing.T) {
	t.Parallel()
	s, room, _, _, _ := pageCheckRoom(t, "")
	live := s.srv.GetDoc(room)
	if required, _, _ := roomFactsOf(t, s, room); required == 0 {
		t.Fatal("the room requires no version, so no frame is stale in it")
	}
	for _, row := range []struct {
		name    string
		context context.Context
		client  crdt.ClientID
		stale   bool
	}{
		{name: "a context that carries no connection", context: context.Background(), client: 854, stale: true},
		{name: "no context", client: 855},
	} {
		t.Run(row.name, func(t *testing.T) {
			page := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(live, nil), row.client)
			text := firstPageText(t, elementOfType(t, page.GetXmlFragment(fragmentName), "requirement"))
			update := docspeer.Transact(page, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Typed ", nil) })
			origin := &pageUpdateCheckPage{name: row.name}
			err := s.onPeerUpdate(websocket.PeerUpdateInfo{Room: room, Doc: live, Update: update, Origin: origin, Context: row.context}, func() error {
				return crdt.ApplyUpdateV1(live, update, origin)
			})
			var closed *websocket.PeerClose
			if revoked := errors.As(err, &closed) && closed.Code == contracts.DocumentAdmissionRevokedCloseCode; revoked != row.stale || (!row.stale && err != nil) {
				t.Errorf("the frame was answered %v, want it closed with %d %t", err, contracts.DocumentAdmissionRevokedCloseCode, row.stale)
			}
			if holds := pageHolds(t, live, update); holds == row.stale {
				t.Errorf("the room holds the frame's typing %t, want %t", holds, !row.stale)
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
	service.installPageUpdateCheck("no-query", scratch, &roomRendering{})
	origin := &struct{ page bool }{true}
	service.pageApplies.Store(origin, pageApply{admitted: pmdoc.SchemaVersion()})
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
	// On a live room, a compatible frame takes the note's incremental path, renders the document
	// no whole time, and asks the read floor's store nothing: the gate's facts are the room's own.
	t.Run("a live room", func(t *testing.T) {
		s, store, _, room, serverURL, _ := floorStoreRoom(t)
		p := dialPageAt(t, serverURL, room, listVersion, true)
		requireAdmitted(t, p, true)
		waitForLandedAppends(t, s, room)
		paths, calls := readRenderPaths(s), store.floorCalls.Load()
		text := firstPageText(t, elementOfType(t, p.doc.GetXmlFragment(fragmentName), "requirement"))
		p.sendSync(ygsync.EncodeUpdate(docspeer.Transact(p.doc, func(tx *crdt.Transaction) { text.Insert(tx, 0, "Typed ", nil) })))
		p.readUntil("the room's answer to the page's typing", func() bool { return len(p.statuses) == 3 })
		if p.statuses[2] != 1 {
			t.Fatalf("the page's typing was answered %v", p.statuses)
		}
		if took := readRenderPaths(s).minus(paths); took.noteIncremental != 1 || took.noteRendered != 0 {
			t.Errorf("the compatible frame's commit took the note's paths %+v, want one incremental and no whole render", took)
		}
		if asked := store.floorCalls.Load() - calls; asked != 0 {
			t.Errorf("the compatible frame asked the read floor's store %d times, want none", asked)
		}
	})
}

func TestARefusalIsLoggedOnceWithItsRoomConnectionAndCause(t *testing.T) {
	t.Parallel()
	_, room, page, _, logs := pageCheckRoom(t, "")
	u := pageChild("requirement", "bullet_list")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 825))
	page.sendSync(ygsync.EncodeUpdate(u))
	page.readToTheEnd("refusal log")
	lines := logs.Lines("dispatch: refuse a page's")
	// The rule of a refusal that quotes no value keeps its words.
	for _, field := range []string{room, "connection=", "actor=", "client=825", "block=requirement", "type=requirement", "bullet_list", `holds child \"bullet_list\" only as content \"block+\" of typed block \"requirement\", which this Dispatch build reads but cannot create yet`, "error="} {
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

	// A refused typed-block value is text the page wrote. Neither the refusal of the page's update
	// nor the later refusal of a parked part logs it: each line names the attribute, and the rule
	// and the refusal by their classes instead.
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

	// P adds a check, and U, written after P by another client, sets that check's surface to the
	// value: U parks until P arrives, and P's landing refuses it.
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
	// The new check stands first, so U sets the value on it and not on the seed's check.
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
			live.SetApplyCheck(pageCheck{fragment: fragment, room: stubRoom{}, holds: holds, admittedOf: func(any) (int, bool) { return 0, false }}.check)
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
