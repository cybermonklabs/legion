//go:build testhooks

package docs

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/reearth/ygo/crdt"

	"bytes"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"math"
	"reflect"
	"strings"
	"sync/atomic"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/cluster"
	"github.com/reearth/ygo/encoding"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
			live.SetApplyCheck(insertedMembershipCheck(fragment, nil))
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

func TestARefusalIsLoggedOnceWithItsRoomConnectionAndCause(t *testing.T) {
	t.Parallel()
	_, room, page, _, logs := pageCheckRoom(t, "")
	u := pageChild("requirement", "bullet_list")(t, copyPageDocument(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 825))
	page.sendSync(ygsync.EncodeUpdate(u))
	page.readToTheEnd("refusal log")
	lines := logs.Lines("dispatch: refuse a page's")
	// The rule of a refusal that quotes no value keeps its words.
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
