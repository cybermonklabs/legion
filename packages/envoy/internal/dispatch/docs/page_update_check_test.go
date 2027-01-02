//go:build testhooks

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
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
		{name: "field-without-a-name", change: pageAttribute("paragraph", "nested", crafted.NestedObjects("", 1, "x"))},
		{name: "field-without-a-name-below-99-levels", change: pageAttribute("paragraph", "nested", crafted.NestedObjects("a", 98, []any{crafted.NestedObjects("", 1, "x")}))},
		{name: "field-without-a-name-in-a-mark", change: pageMark("paragraph", "link", map[string]any{"href": "https://example.com", "": true})},
		{name: "field-without-a-name-in-the-map-of-the-marks", change: func(_ *testing.T, d *crdt.Doc) []byte {
			marks := d.GetMap(marksMapName)
			return docspeer.Transact(d, func(tx *crdt.Transaction) { marks.Set(tx, "entry", crafted.NestedObjects("", 2, "x")) })
		}},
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
			updates, step2s := other.updates, other.step2s
			other.sendSync(ygsync.EncodeSyncStep1(other.doc))
			other.readUntil("other page's read barrier", func() bool { return other.step2s > step2s })
			if other.updates != updates {
				t.Fatal("refused frame reached the other page")
			}
		})
	}
}

func TestAPageWritesOnlyItsDocumentsTextAndMarks(t *testing.T) {
	t.Parallel()
	const other = "neither the text nor the marks"
	s, room, page, _, _ := pageCheckRoom(t, "The document's text.")
	live := s.srv.GetDoc(room)
	if err := s.srv.Apply(withOwnerVerified(context.Background()), room, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact(func(txn *crdt.Transaction) { txn.GetText(other).Insert(txn, 0, "The server's own text.", nil) })
	}); err != nil {
		t.Fatalf("write the server's own text: %v", err)
	}
	page.readUntil("the server's own text", func() bool { return page.doc.GetText(other).Len() > 0 })
	whole := crdt.EncodeStateAsUpdateV1(live, nil)
	writeAs := func(write func(*crdt.Transaction)) func() []byte {
		return func() []byte { return docspeer.Transact(copyPageDocument(t, whole, 847), write) }
	}
	for _, update := range []struct {
		name  string
		bytes func() []byte
		taken bool
	}{
		{"text under another name", func() []byte {
			doc := crdt.New()
			return docspeer.Transact(doc, func(txn *crdt.Transaction) { txn.GetText("a page's own text").Insert(txn, 0, "x", nil) })
		}, false},
		{"more of the server's own text", writeAs(func(txn *crdt.Transaction) { txn.GetText(other).Insert(txn, 0, "x", nil) }), false},
		{"a deletion in the server's own text", writeAs(func(txn *crdt.Transaction) { txn.GetText(other).Delete(txn, 0, 1) }), false},
		{"a mark", writeAs(func(txn *crdt.Transaction) { txn.GetMap(marksMapName).Set(txn, "mark", true) }), true},
		{"a paragraph, with the whole document as the page holds it", func() []byte {
			doc := copyPageDocument(t, whole, 848)
			doc.Transact(limitParagraph("The page's paragraph."))
			return crdt.EncodeStateAsUpdateV1(doc, nil)
		}, true},
	} {
		before, answered := crdt.EncodeStateAsUpdateV1(live, nil), len(page.statuses)
		page.sendSync(ygsync.EncodeUpdate(update.bytes()))
		page.readUntil("the answer to "+update.name, func() bool { return len(page.statuses) > answered })
		if taken := page.statuses[answered] == 1; taken != update.taken {
			t.Errorf("the room answered %s with %d, want it taken: %t", update.name, page.statuses[answered], update.taken)
		}
		if changed := !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(live, nil)); changed != update.taken {
			t.Errorf("%s changed the room: %t, want %t", update.name, changed, update.taken)
		}
	}
	if got := live.GetText(other).ToString(); got != "The server's own text." {
		t.Errorf("the server's own text reads %q after the page's updates, want it as the server wrote it", got)
	}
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
		{name: "objects-at-the-attribute-nesting-bound", change: pageAttribute("paragraph", "nested", crafted.NestedObjects("a", 100, "x"))},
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
		{name: "removed field without a name", kind: "nameless", transient: true},
		{name: "live field without a name", kind: "nameless"},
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
			switch row.kind {
			case "urgency":
				parent = "ask"
			case "nameless":
				parent = "paragraph"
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
				case "nameless":
					element.SetAttributeValue(tx, "nested", crafted.NestedObjects("", 2, "x"))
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
					case "nameless":
						element.DeleteAttribute(tx, "nested")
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

func TestAListedValueThatHoldsAFieldWithoutANameIsRefused(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		kind    byte
		content func(field string) func(*encoding.Encoder)
	}{
		{"an encoded value", anyContent, func(field string) func(*encoding.Encoder) {
			return func(e *encoding.Encoder) {
				e.WriteVarUint(1)
				e.WriteAny(map[string]any{field: "x"})
			}
		}},
		{"a value in JSON", jsonContent, func(field string) func(*encoding.Encoder) {
			return func(e *encoding.Encoder) {
				e.WriteVarUint(1)
				e.WriteVarString(fmt.Sprintf(`{%q:"x"}`, field))
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, _, page, _, logs := pageCheckRoom(t, "First.\n")
			requireSaved(t, page, "a field with a name", craftedItemInMarks(836, row.kind, row.content("note")))
			page.sendSync(ygsync.EncodeUpdate(craftedItemInMarks(837, row.kind, row.content(""))))
			page.readTheAnswers("the answer to a field without a name")
			requireSizeClose(t, page, "a field without a name", contracts.DocumentUpdateRefusedCloseReason, [][2]uint64{{837, 0}})
			if lines := logs.Lines("dispatch: refuse"); !strings.Contains(lines, "whose name is empty") {
				t.Fatalf("the refusal's log line names no empty field name: %q", lines)
			}
		})
	}
}

func TestADocumentThatHoldsAFieldWithoutANameTakesOtherEdits(t *testing.T) {
	t.Parallel()
	s, room, page, _, logs := pageCheckRoom(t, "First.\n\nSecond.\n")
	if err := s.srv.Apply(withOwnerVerified(context.Background()), room, func(_ *crdt.Doc, transact func(func(*crdt.Transaction))) {
		transact(func(tx *crdt.Transaction) {
			findElement(tx.GetXmlFragment(fragmentName), "paragraph").SetAttributeValue(tx, "nested", crafted.NestedObjects("", 2, "x"))
		})
	}); err != nil {
		t.Fatal(err)
	}
	writer := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 812)
	blocks := writer.GetXmlFragment(fragmentName).Children()
	holder, second := blocks[0].(*crdt.YXmlElement), blocks[1].(*crdt.YXmlElement)
	if _, held := holder.GetAttributeValue("nested"); !held {
		t.Fatal("the document does not hold the fixture's value")
	}
	for _, step := range []struct {
		name string
		edit func(*crdt.Transaction)
	}{
		{"an edit of another block", func(tx *crdt.Transaction) { firstPageText(t, second).Insert(tx, 0, "typed ", nil) }},
		{"an edit of the block's text", func(tx *crdt.Transaction) { firstPageText(t, holder).Insert(tx, 0, "typed ", nil) }},
		{"the value's deletion", func(tx *crdt.Transaction) { holder.DeleteAttribute(tx, "nested") }},
	} {
		update := docspeer.Transact(writer, step.edit)
		answered := len(page.statuses)
		page.sendSync(ygsync.EncodeUpdate(update))
		page.readUntil("the answer to "+step.name, func() bool { return len(page.statuses) > answered })
		if page.statuses[answered] != 1 || !pageHolds(t, s.srv.GetDoc(room), update) {
			t.Fatalf("%s was not taken: statuses %v, log %s", step.name, page.statuses, logs.Lines("dispatch: refuse"))
		}
	}
	if _, held := findElement(s.srv.GetDoc(room).GetXmlFragment(fragmentName), "paragraph").GetAttributeValue("nested"); held {
		t.Fatal("the room still holds the deleted value")
	}
}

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
	probe.SetJudgedOrigins(nil)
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
				_, open, e := s.applyRemoteBatch(room, live, u, guardedPart{}, &remoteUpdateOrigin{})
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
			return trace, live && strings.Contains(trace, " [sync.") && strings.Contains(trace, "sync.(*RWMutex).") && strings.Contains(trace, "docs.(*Service).onPeerUpdate")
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
		b.requireRefusal(true)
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

func pageCheckRoomHeld(t *testing.T) (*Service, string, *statusFramePage, *statusFramePage, *gatedAppends) {
	t.Helper()
	_, logger := testLogger(slog.LevelWarn)
	database := storetest.Open(t)
	room := createDocument(t, database, pageCheckSeed)
	tree, err := pmdoc.Parse(pageCheckSeed)
	if err != nil {
		t.Fatal(err)
	}
	update, err := encodeDocumentTreeHolding(tree, tree, nil)
	if err != nil {
		t.Fatal(err)
	}
	appendUpdates(t, NewPgVersioned(database), room, update)
	gate := newGatedAppends(database, logger)
	deps := testServiceDeps(database)
	deps.Logger = logger
	deps.Persistence = gate
	deps.StoreDeliveryLimit = time.Hour
	deps.Settle = time.Hour
	s := New(deps)
	s.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		gate.release()
		drainToGiveUp(t, s)
		if err := s.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	server := newTestServer(t, s)
	a := dialWritableStatusFramePage(t, server.URL, room)
	a.handshake()
	b := dialWritableStatusFramePage(t, server.URL, room)
	b.handshake()
	waitForLandedAppends(t, s, room)
	return s, room, a, b, gate
}

// A refused page is told what was refused even while the room holds its messages for the store.
// The refusal message names the refused items' clients and clocks alone (refusedClientClocks), so
// it carries no document content and answers no frame. Before cybermonklabs/ygo v1.55.1-legion.28
// it stayed behind held messages and the close dropped it, so the page could not mark its edits.
func TestARefusedPageIsToldWhatWasRefusedWhileTheStoreHolds(t *testing.T) {
	t.Parallel()
	s, room, a, b, gate := pageCheckRoomHeld(t)
	live := s.srv.GetDoc(room)
	instance := s.instanceOf(live)
	gate.hold()
	held := typedParagraph(t, "held while the store waits")
	a.sendSync(ygsync.EncodeUpdate(held))
	testwait.Until(t, "the store to hold page a's paragraph and the room to hold its relay", func() (string, bool) {
		instance.unstoredMu.Lock()
		relaysHeld := len(instance.delivery.waiting)
		instance.unstoredMu.Unlock()
		atGate := gate.waiting.Load()
		return fmt.Sprintf("%d appends at the gate, %d relays held", atGate, relaysHeld), atGate > 0 && relaysHeld > 0
	})
	if !pageHolds(t, live, held) {
		t.Fatal("the room does not hold page a's paragraph")
	}
	list := pageChild("requirement", "bullet_list")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(a.doc, nil), 816))
	b.refusing(list)
	b.sendSync(ygsync.EncodeUpdate(list))
	b.readToTheEnd("the refusal of page b's list")
	b.requireRefusal(true)
	if len(b.statuses)+1 != b.answered {
		t.Fatalf("the refused list was answered %v while b held an unstored relay", b.statuses)
	}
	if pageHolds(t, b.doc, held) {
		t.Fatal("page b received page a's paragraph, which the store does not hold")
	}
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
			live.SetJudgedOrigins(nil)
			live.SetApplyCheck(insertedMembershipCheck(live.GetXmlFragment(fragmentName), nil, &serviceSeams{pageCheckJudged: func(crdt.InsertedItem) { count++ }}, nil))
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
	parkedPage.readUntil("the parked value's answer", func() bool { return len(parkedPage.statuses) == answered+1 })
	if parkedPage.statuses[answered] != 0 || s.srv.GetDoc(valueRoom).PendingStats().Guarded == 0 {
		t.Fatal("the value set on a check the room lacks was not answered 0 and parked")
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

type guardedRefusalResult struct {
	won []crdt.ID
	err error
}

type refusalBeforeItsWrite struct {
	database *store.Store
	room     string
	service  *Service
	url      string
	history  guardedHistory
	want     [][2]uint64
	observed [][2]uint64
	written  chan guardedRefusalResult
	release  func()
}

func holdARefusalsWrite(t *testing.T) refusalBeforeItsWrite {
	t.Helper()
	f := makeGuardedHistory(t, true)
	const inside crdt.ClientID = 74
	writer := copyPageDocument(t, mergedEdits(t, f.base, f.predecessor, f.update), inside)
	list := elementOfType(t, writer.GetXmlFragment(fragmentName), "bullet_list")
	contained := docspeer.Transact(writer, func(tx *crdt.Transaction) { list.InsertElement(tx, 0, crdt.NewYXmlElement("list_item")) })
	frame := mergedEdits(t, f.update, contained)
	ranges, err := insertedRanges(frame)
	if err != nil {
		t.Fatal(err)
	}

	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, f.base)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	held, let := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(let) })
	testcleanup.Add(t, release)
	hold := sync.OnceFunc(func() { close(held) })
	service.beforeGuardedRefusal = func(string, []crdt.ID) {
		hold()
		<-let
	}
	written := make(chan guardedRefusalResult, 1)
	service.afterGuardedRefusal = func(_ string, won []crdt.ID, err error) { written <- guardedRefusalResult{won, err} }
	server := newTestServer(t, service)
	sender := dialWritableStatusFramePage(t, server.URL, room)
	sender.handshake()
	supplier := dialWritableStatusFramePage(t, server.URL, room)
	supplier.handshake()
	sender.sendSync(ygsync.EncodeUpdate(frame))
	testwait.Until(t, "the waiting part to be stored", func() (int, bool) {
		count := guardedMarkerCount(t, database, room)
		return count, count > 0
	})

	live := service.srv.GetDoc(room)
	observed := make(chan [][2]uint64, 1)
	live.OnAfterTransaction(func(txn *crdt.Transaction) {
		if isGuardedLanding(txn.Origin) {
			select {
			case observed <- service.instanceOf(live).refusedSuffixesOf(ranges):
			default:
			}
		}
	})
	supplier.sendSync(ygsync.EncodeUpdate(f.predecessor))
	testwait.Receive(t, "the refusal to reach its durable write", held)
	return refusalBeforeItsWrite{
		database: database, room: room, service: service, url: server.URL, history: f,
		want:     [][2]uint64{{uint64(f.client), f.clock}, {uint64(inside), 0}},
		observed: testwait.Receive(t, "the refused landing's observer", observed),
		written:  written, release: release,
	}
}

func (r refusalBeforeItsWrite) requireStoredRefusals(t *testing.T, when string, want int) {
	t.Helper()
	var stored int
	if err := r.database.Pool.QueryRow(context.Background(), `select count(*) from doc_refused_clients where artifact_id = $1`, r.room).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != want {
		t.Fatalf("%s the database holds %d refused clients, want %d", when, stored, want)
	}
}

func (r refusalBeforeItsWrite) requireNothingRefusedStored(t *testing.T) {
	t.Helper()
	for _, row := range storedRows(t, r.database, r.room) {
		for _, pair := range r.want {
			requireGuardedClient(t, row.update, crdt.ClientID(pair[0]), pair[1], false)
		}
	}
	if count := guardedMarkerCount(t, r.database, r.room); count != 0 {
		t.Fatalf("the refused part still has %d markers", count)
	}
}

func (r refusalBeforeItsWrite) requireRefusalWritten(t *testing.T, what string) {
	t.Helper()
	result := testwait.Receive(t, what, r.written)
	if got := refusedClientClocks(result.won); result.err != nil || !reflect.DeepEqual(got, r.want) {
		t.Fatalf("%s is %v, %v, want %v", what, got, result.err, r.want)
	}
}

func (r refusalBeforeItsWrite) failTheWrite(t *testing.T) {
	t.Helper()
	failTheFirstRefusalWrite(t, sizeRoom{service: r.service, room: r.room})
}

func (r refusalBeforeItsWrite) load(t *testing.T) {
	t.Helper()
	if err := r.service.warmLiveDocument(context.Background(), r.room); err != nil {
		t.Fatal(err)
	}
}

func (r refusalBeforeItsWrite) inAnotherProcess(t *testing.T) refusalBeforeItsWrite {
	t.Helper()
	service, written := newTestServiceOn(t, storetest.SecondProcess(t, r.database)), make(chan guardedRefusalResult, 1)
	service.settle = time.Hour
	service.afterGuardedRefusal = func(_ string, won []crdt.ID, err error) { written <- guardedRefusalResult{won, err} }
	r.service, r.url, r.written = service, newTestServer(t, service).URL, written
	return r
}

func TestAFrameBetweenARefusalAndItsDurableWriteIsRefused(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("the durable write fails=%t", fails), func(t *testing.T) {
			t.Parallel()
			r := holdARefusalsWrite(t)
			if !reflect.DeepEqual(r.observed, r.want) {
				t.Fatalf("the refused landing's observer found the room refusing %v, want %v", r.observed, r.want)
			}
			if fails {
				r.failTheWrite(t)
			}

			var pages [2]*statusFramePage
			var answered [len(pages)]int
			ended := make(chan struct{}, len(pages))
			for index := range pages {
				page := dialWritableStatusFramePage(t, r.url, r.room)
				page.handshake()
				pages[index], answered[index] = page, len(page.statuses)
				page.sendSync(ygsync.EncodeUpdate(r.history.update))
				go func() {
					defer func() { ended <- struct{}{} }()
					page.readToTheEnd("the refused edit sent again before the durable write")
				}()
			}
			testwait.Quiet(t, "the end of a page that sent the refused edit again before the durable write", ended, time.Second,
				"a frame that waits for the write changes nothing that a test can read")
			other := dialWritableStatusFramePage(t, r.url, r.room)
			other.handshake()
			requireSaved(t, other, "an edit of a client that nothing refused", insertedByAnotherClient(t, r.history, 73, " again"))
			r.requireStoredRefusals(t, "before the durable write was let go", 0)

			r.release()
			if fails {
				if result := testwait.Receive(t, "the failed durable refusal", r.written); result.err == nil {
					t.Fatalf("the durable refusal won %v, want its write to fail", result.won)
				}
			} else {
				r.requireRefusalWritten(t, "the durable refusal")
			}
			for range pages {
				testwait.Receive(t, "the end of each page that sent the refused edit again", ended)
			}
			for index, page := range pages {
				if fails {
					requireEditKept(t, page, answered[index])
					continue
				}
				requireRefusedUpdateClose(t, page, answered[index])
				requireRefusalMessage(t, page, r.history.client, r.history.clock)
			}
			if fails {
				r.requireStoredRefusals(t, "after the failed write", 0)
				awaitRecovered(t, r.service, r.room)
				r.load(t)
				r.requireRefusalWritten(t, "the next load's durable refusal")
			}
			waitForLandedAppends(t, r.service, r.room)
			r.requireNothingRefusedStored(t)
		})
	}
}

func TestALandingsRefusalThatIsNotStoredStartsItsRoomAgain(t *testing.T) {
	t.Parallel()
	const earlier crdt.ClientID = 75
	for _, loading := range []bool{false, true} {
		t.Run(fmt.Sprintf("the write fails while the room loads=%t", loading), func(t *testing.T) {
			t.Parallel()
			r := holdARefusalsWrite(t)
			waitForLandedAppends(t, r.service, r.room)
			if _, err := r.database.Pool.Exec(context.Background(), `
				insert into doc_refused_clients (artifact_id, client, from_clock, cause) values ($1, $2, 0, 'membership')
			`, r.room, int64(earlier)); err != nil {
				t.Fatal(err)
			}
			r.failTheWrite(t)
			var decided *crdt.Doc
			if loading {
				r = r.inAnotherProcess(t)
				ready := r.service.srv.OnRoomReady
				r.service.srv.OnRoomReady = func(room string, live *crdt.Doc) {
					if decided == nil {
						decided = live
					}
					ready(room, live)
					testwait.Pause(time.Second)
				}
				r.load(t)
			} else {
				decided = r.service.srv.GetDoc(r.room)
				r.release()
			}
			if result := testwait.Receive(t, "the failed refusal of the landing", r.written); result.err == nil {
				t.Fatalf("the landing's refusal won %v, want its write to fail", result.won)
			}
			awaitRecovered(t, r.service, r.room)
			if r.service.srv.GetDoc(r.room) == decided {
				t.Fatal("the room stays open after a refusal that no store holds")
			}
			r.requireStoredRefusals(t, "after the failed write", 1)

			r.load(t)
			r.requireRefusalWritten(t, "the next load's durable refusal")
			waitForLandedAppends(t, r.service, r.room)
			r.requireNothingRefusedStored(t)
			r.requireStoredRefusals(t, "after the next load", 1+len(r.want))
			page := dialWritableStatusFramePage(t, r.url, r.room)
			page.handshake()
			answered := len(page.statuses)
			page.sendSync(ygsync.EncodeUpdate(insertedByAnotherClient(t, r.history, earlier, " earlier")))
			page.readToTheEnd("the edit that an earlier refusal refuses")
			requireRefusedUpdateClose(t, page, answered)
			requireRefusalMessage(t, page, earlier, 0)
		})
	}
}

func TestARefusalLostBeforeItsDurableWriteIsMadeAgainByTheNextLoad(t *testing.T) {
	t.Parallel()
	r := holdARefusalsWrite(t)
	waitForLandedAppends(t, r.service, r.room)
	r.requireStoredRefusals(t, "before the next load", 0)

	next := r.inAnotherProcess(t)
	next.load(t)
	next.requireRefusalWritten(t, "the next load's durable refusal")
	r.requireNothingRefusedStored(t)

	r.release()
	if late := testwait.Receive(t, "the first process's late write", r.written); late.err != nil || len(late.won) != 0 {
		t.Fatalf("the first process's late write won %v, %v, want nothing", late.won, late.err)
	}
	r.requireStoredRefusals(t, "after both writes", len(r.want))
}

func instanceThatRefuses(t *testing.T) *roomInstance {
	t.Helper()
	clients := &roomClients{}
	testcleanup.Add(t, func() { runtime.KeepAlive(clients) })
	return &roomInstance{clients: weak.Make(clients)}
}

func TestAnAttemptThatIsTakenBackRefusesNothingLater(t *testing.T) {
	t.Parallel()
	f := makeGuardedHistory(t, false)
	frame := mergedEdits(t, f.update, insertedByAnotherClient(t, f, 73, " again"))
	open := func(t *testing.T, maxPending int, check func(origin any) error) (*crdt.Doc, func(when string, landed bool)) {
		t.Helper()
		live := newCappedDocumentCopy(maxPending, crdt.WithClientID(75))
		testcleanup.Add(t, live.Destroy)
		if err := decodeStoredState(live, f.base); err != nil {
			t.Fatal(err)
		}
		judge := textJudge(live.GetXmlFragment(fragmentName))
		judge.instance = instanceThatRefuses(t)
		live.SetGuardedParking(true)
		live.SetJudgedOrigins(func(origin any) bool { return origin == "page" || isGuardedLanding(origin) })
		live.SetApplyCheck(refusedSuffixCheck(judge, func(origin any, _ *crdt.ApplyView) error { return check(origin) }))
		live.SetGuardedRefusalNote(func(_ *crdt.ApplyView, items []crdt.ID, cause error) { judge.knowRefused(items, cause) })
		return live, func(when string, landed bool) {
			t.Helper()
			held := live.StateVector()
			if got := held[f.client] > f.clock && held[73] > 0; got != landed {
				t.Fatalf("%s the edit is in the document %t, want %t (clocks %v)", when, got, landed, held)
			}
			if judge.instance.refusesAny() {
				t.Fatalf("%s the room refuses the suffixes %v", when, judge.instance.clients.Value().refused)
			}
		}
	}
	apply := func(t *testing.T, live *crdt.Doc, update []byte, origin any) {
		t.Helper()
		if err := crdt.ApplyUpdateV1(live, update, origin); err != nil {
			t.Fatal(err)
		}
	}

	for name, attempt := range map[string]error{
		"a landing that the check holds":                      &crdt.HeldMessagesError{},
		"a landing whose refusal names nothing that it holds": &crdt.RefusedItemsError{Items: []crdt.ID{{Client: 999}}, Cause: errors.New("another edit")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			answer := attempt
			live, require := open(t, maxUpdateItems, func(origin any) error {
				if isGuardedLanding(origin) {
					return answer
				}
				return nil
			})
			apply(t, live, frame, "page")
			apply(t, live, f.predecessor, nil)
			require("after the attempt", false)
			answer = nil
			if err := live.ApplyGuardedUpdateV1(emptyUpdateV1); err != nil {
				t.Fatal(err)
			}
			require("after the next attempt", true)
		})
	}
	t.Run("a page's frame that the check refuses", func(t *testing.T) {
		t.Parallel()
		var answer error = &crdt.RefusedItemsError{Items: []crdt.ID{{Client: f.client, Clock: f.clock}}, Cause: errors.New("for now")}
		live, require := open(t, maxUpdateItems, func(any) error { return answer })
		apply(t, live, f.predecessor, nil)
		if err := crdt.ApplyUpdateV1(live, frame, "page"); !errors.Is(err, answer) {
			t.Fatalf("the frame was answered %v, want the check's refusal", err)
		}
		require("after the refused frame", false)
		answer = nil
		apply(t, live, frame, "page")
		require("after the same frame again", true)
	})
	t.Run("a page's frame over the limit of waiting items", func(t *testing.T) {
		t.Parallel()
		live, require := open(t, 1, func(any) error { return nil })
		if err := crdt.ApplyUpdateV1(live, frame, "page"); !errors.Is(err, crdt.ErrPendingCap) {
			t.Fatalf("the frame was answered %v, want ErrPendingCap", err)
		}
		require("after the refused frame", false)
		apply(t, live, f.predecessor, nil)
		apply(t, live, frame, "page")
		require("after the same frame again", true)
	})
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
	attributes, _ := pmdoc.BlockTypeAttributes("plan_task")
	if size, declared := attributes.Lookup("size"); !declared || size.CreatableSince > pmdoc.SchemaVersion() {
		t.Fatalf("this build, at block schema %d, does not create the size of a plan_task (%+v)", pmdoc.SchemaVersion(), size)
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
			live.SetJudgedOrigins(nil)
			live.SetApplyCheck(insertedMembershipCheck(fragment, holds, nil, nil))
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
	if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{setBack}}); err != nil {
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
	if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{texts}}); err != nil {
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
	if err := restoreGuardedScratch(scratch, guardedPart{updates: [][]byte{again}}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, crdt.EncodeStateAsUpdateV1(scratch, nil)) {
		t.Fatal("the second restore landed a part that writes 0 on the task whose 0 a durable row revoked; want it dropped")
	}
}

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
