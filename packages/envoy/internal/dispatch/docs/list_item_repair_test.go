package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/encoding"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// repairSeed is the list fixture of the merged-item cases: a paragraph outside the list, an item
// of two paragraphs over an ordered sublist, and a second item. box is the items' task box: ""
// for a plain item, "[x] " or "[ ] " for a task.
func repairSeed(box string) string {
	return "Outside words.\n\n- " + box + "ALPHA\n\n  BRAVO\n\n  1. CHARLIE **DELTA**\n- " + box + "ECHO FOXTROT\n"
}

// repairBoxes are the three forms of the repaired item: plain, checked and unchecked, with the
// value of its checked attribute.
var repairBoxes = []struct {
	name, box string
	checked   any
}{
	{name: "plain", box: "", checked: nil},
	{name: "checked", box: "[x] ", checked: true},
	{name: "unchecked", box: "[ ] ", checked: false},
}

// repairRoom is one process's room of a repairSeed document with two writable pages, a and b,
// and base, the room's state as both pages loaded it.
type repairRoom struct {
	s      *Service
	room   string
	server *httptest.Server
	a, b   *statusFramePage
	base   []byte
}

func openRepairRoom(t *testing.T, seed string) *repairRoom {
	t.Helper()
	return openRepairRoomTo(t, seed, nil)
}

// openRepairRoomTo is openRepairRoom with the service writing its lines to logger; nil writes them
// where the default logger points.
func openRepairRoomTo(t *testing.T, seed string, logger *slog.Logger) *repairRoom {
	t.Helper()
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
	server := newTestServer(t, s)
	r := &repairRoom{s: s, room: room, server: server}
	r.a = dialWritableStatusFramePage(t, server.URL, room)
	r.a.handshake()
	r.b = dialWritableStatusFramePage(t, server.URL, room)
	r.b.handshake()
	waitForLandedAppends(t, s, room)
	r.base = crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)
	return r
}

// page opens another writable page on the room and loads the document into it.
func (r *repairRoom) page(t *testing.T) *statusFramePage {
	t.Helper()
	p := dialWritableStatusFramePage(t, r.server.URL, r.room)
	p.handshake()
	return p
}

// merge has page a delete the first paragraph of the first item and then page b delete its
// second, b's frame made on base, without a's deletion: the two deletions the merged-item witness
// records, which leave the item holding only its sublist, so the room repairs it, keeping its
// checked state. It answers the state the two deletions leave without any repair, as an older
// page that made the merge itself holds it.
func (r *repairRoom) merge(t *testing.T, checked any) (merged []byte) {
	t.Helper()
	first := itemChildDeletion(t, r.base, 901, 0)
	second := itemChildDeletion(t, r.base, 902, 1)
	sendAnswered(t, r.a, first)
	sendAnswered(t, r.b, second)
	waitForLandedAppends(t, r.s, r.room)
	requireRepairedItem(t, "the room the merge left", roomCopy(t, r.s, r.room), checked, 1)
	return mergedWithout(t, r.base, first, second)
}

// sendAnswered has p make update, an edit of its own, as a page's editor does - its copy of the
// document holds the edit before the page sends it - sends it in an Update frame, and reads until
// the room answers it, failing unless the room took it.
func sendAnswered(t *testing.T, p *statusFramePage, update []byte) {
	t.Helper()
	if err := crdt.ApplyUpdateV1(p.doc, update, nil); err != nil {
		t.Fatalf("make the page's edit in its own copy: %v", err)
	}
	answered := len(p.statuses)
	p.sendSync(ygsync.EncodeUpdate(update))
	p.readUntil("the room's answer to the page's frame", func() bool { return len(p.statuses) > answered })
	if p.statuses[len(p.statuses)-1] != 1 {
		t.Fatalf("the room refused the page's frame: statuses %v", p.statuses)
	}
}

// pageBarrier reads until the room has answered a later frame of p's (requirePageStillOpen): the
// room sends a page what it applied before it reads that page's next frame, so whatever the room
// sent p before has reached p's copy of the document by then.
func pageBarrier(t *testing.T, p *statusFramePage) {
	t.Helper()
	requirePageStillOpen(t, p)
}

// mergedWithout is base with updates applied in a copy that has no repair hook.
func mergedWithout(t *testing.T, base []byte, updates ...[]byte) []byte {
	t.Helper()
	doc := copyPageDocument(t, base, 990)
	for _, update := range updates {
		if err := decodeStoredState(doc, update); err != nil {
			t.Fatal(err)
		}
	}
	return crdt.EncodeStateAsUpdateV1(doc, nil)
}

// firstListOf is the first top-level element of fragment that holds a list item: the fixture's
// list.
func firstListOf(t *testing.T, fragment *crdt.YXmlFragment) *crdt.YXmlElement {
	t.Helper()
	for _, child := range fragment.Children() {
		list, ok := child.(*crdt.YXmlElement)
		if !ok {
			continue
		}
		for _, grandchild := range list.Children() {
			if item, ok := grandchild.(*crdt.YXmlElement); ok && item.NodeName == "list_item" {
				return list
			}
		}
	}
	t.Fatal("the document holds no list")
	return nil
}

// listItemOf is the item at index of the fixture's list.
func listItemOf(t *testing.T, fragment *crdt.YXmlFragment, index int) *crdt.YXmlElement {
	t.Helper()
	list := firstListOf(t, fragment)
	children := list.Children()
	if index >= len(children) {
		t.Fatalf("the list holds %d items, not %d", len(children), index+1)
	}
	item, ok := children[index].(*crdt.YXmlElement)
	if !ok || item.NodeName != "list_item" {
		t.Fatalf("the list's child %d is not a list item", index)
	}
	return item
}

// itemChildDeletion is a page's frame, made on a copy of state as client, that deletes the child
// at index of the fixture's first item.
func itemChildDeletion(t *testing.T, state []byte, client crdt.ClientID, index int) []byte {
	t.Helper()
	doc := copyPageDocument(t, state, client)
	item := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
	return docspeer.Transact(doc, func(tx *crdt.Transaction) { item.Delete(tx, index, 1) })
}

// itemDeletion is a page's frame, made on a copy of state as client, that deletes the fixture's
// first item with each child the copy holds, as y-prosemirror deletes an item it cannot build and
// as a person deletes one.
func itemDeletion(t *testing.T, state []byte, client crdt.ClientID) []byte {
	t.Helper()
	doc := copyPageDocument(t, state, client)
	list := firstListOf(t, doc.GetXmlFragment(fragmentName))
	return docspeer.Transact(doc, func(tx *crdt.Transaction) { list.Delete(tx, 0, 1) })
}

// elementText is the text under element, in document order, and the runs of it that carry
// strong.
func elementText(element *crdt.YXmlElement) (text string, strong []string) {
	var out strings.Builder
	var walk func(node crdt.XMLNode)
	walk = func(node crdt.XMLNode) {
		switch node := node.(type) {
		case *crdt.YXmlText:
			for _, delta := range node.ToDelta() {
				run, ok := delta.Insert.(string)
				if !ok {
					continue
				}
				out.WriteString(run)
				if _, marked := delta.Attributes["strong"]; marked {
					strong = append(strong, run)
				}
			}
		case *crdt.YXmlElement:
			for _, child := range node.Children() {
				walk(child)
			}
		}
	}
	walk(element)
	return out.String(), strong
}

// requireRepairedItem fails unless doc's first item holds leading empty paragraphs, each with a
// block ID, then the fixture's ordered sublist with its words and mark, and keeps checked.
func requireRepairedItem(t *testing.T, where string, doc *crdt.Doc, checked any, leading int) {
	t.Helper()
	item := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
	children := item.Children()
	names := make([]string, len(children))
	for index, child := range children {
		if element, ok := child.(*crdt.YXmlElement); ok {
			names[index] = element.NodeName
		} else {
			names[index] = "text"
		}
	}
	want := append(slices.Repeat([]string{"paragraph"}, leading), "ordered_list")
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Fatalf("%s: the item holds %v, want %v", where, names, want)
	}
	for index := range leading {
		paragraph := children[index].(*crdt.YXmlElement)
		if paragraph.Len() != 0 {
			t.Fatalf("%s: the item's leading paragraph %d is not empty", where, index)
		}
		if id, _ := paragraph.GetAttributeValue(pmdoc.BlockIDAttr); id == nil || id == "" {
			t.Fatalf("%s: the item's leading paragraph %d carries no block ID", where, index)
		}
	}
	text, strong := elementText(children[leading].(*crdt.YXmlElement))
	if text != "CHARLIE DELTA" || len(strong) != 1 || strong[0] != "DELTA" {
		t.Fatalf("%s: the sublist holds %q with strong %v, want CHARLIE DELTA with DELTA strong", where, text, strong)
	}
	got, _ := item.GetAttributeValue("checked")
	if got != checked {
		t.Fatalf("%s: the item's checked is %v, want %v", where, got, checked)
	}
}

// roomCopy is a private copy of the room's live document.
func roomCopy(t *testing.T, s *Service, room string) *crdt.Doc {
	t.Helper()
	return copyPageDocument(t, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil), 960)
}

// roomItemChildren is how many children the fixture's first item holds in the room's live
// document, read from a copy that is dropped at once, so a poll keeps no copy.
func roomItemChildren(t *testing.T, s *Service, room string) int {
	t.Helper()
	doc := newDocumentCopy()
	defer doc.Destroy()
	if err := decodeStoredState(doc, crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)); err != nil {
		t.Fatal(err)
	}
	return len(listItemOf(t, doc.GetXmlFragment(fragmentName), 0).Children())
}

// storedCopy is a private copy of the room's stored document.
func storedCopy(t *testing.T, s *Service, room string) *crdt.Doc {
	t.Helper()
	loaded, err := s.persistence.Load(context.Background(), room)
	if err != nil {
		t.Fatal(err)
	}
	return copyPageDocument(t, loaded.Update, 961)
}

// liveIDs is the IDs of every item state holds that is not deleted.
func liveIDs(t *testing.T, state []byte) *crdt.IDSet {
	t.Helper()
	ids, err := crdt.ContentIDsFromUpdateV1(state)
	if err != nil {
		t.Fatal(err)
	}
	return crdt.ExcludeIDSet(ids.Inserts, ids.Deletes)
}

func deletedIDs(t *testing.T, updates ...[]byte) *crdt.IDSet {
	t.Helper()
	all := crdt.NewIDSet()
	for _, update := range updates {
		ids, err := crdt.ContentIDsFromUpdateV1(update)
		if err != nil {
			t.Fatal(err)
		}
		all = crdt.MergeIDSets(all, ids.Deletes)
	}
	return all
}

func sameIDSet(a, b *crdt.IDSet) bool {
	clients := a.Clients()
	if len(clients) != len(b.Clients()) {
		return false
	}
	for index, client := range clients {
		if b.Clients()[index] != client {
			return false
		}
		left, right := a.Ranges(client), b.Ranges(client)
		if len(left) != len(right) {
			return false
		}
		for at := range left {
			if left[at] != right[at] {
				return false
			}
		}
	}
	return true
}

// requireOnlyRepairAdded fails unless after holds every item of before that frames did not delete,
// and adds to it only the repairs' structs: for each repair, one paragraph and its block ID, of a
// client none of the pages wrote as. It answers the IDs the repairs added.
func requireOnlyRepairAdded(t *testing.T, before, after []byte, repairs int, frames ...[]byte) *crdt.IDSet {
	t.Helper()
	was, is := liveIDs(t, before), liveIDs(t, after)
	gone := crdt.ExcludeIDSet(was, is)
	if want := crdt.IntersectIDSets(deletedIDs(t, frames...), was); !sameIDSet(gone, want) {
		t.Fatalf("the room lost items the frames did not delete, or kept ones they did: gone %v, the frames deleted %v", idSetText(gone), idSetText(want))
	}
	added := crdt.ExcludeIDSet(is, was)
	var length uint64
	for _, client := range added.Clients() {
		if client == 901 || client == 902 {
			t.Fatalf("the repair wrote as a page's client %d", client)
		}
		for _, span := range added.Ranges(client) {
			length += span.Len
		}
	}
	if length != uint64(2*repairs) {
		t.Fatalf("the room added %s, want %d repair paragraphs with their block IDs and nothing else", idSetText(added), repairs)
	}
	return added
}

func idSetText(set *crdt.IDSet) string {
	var spans []string
	for _, client := range set.Clients() {
		for _, span := range set.Ranges(client) {
			spans = append(spans, fmt.Sprintf("%d:%d+%d", client, span.Clock, span.Len))
		}
	}
	return "[" + strings.Join(spans, " ") + "]"
}

// repairRecord is one row of a document's repair record: the repaired item and the paragraph the
// repair inserted, by Yjs ID.
type repairRecord struct {
	item, paragraph crdt.ID
}

func storedRepairRecords(t *testing.T, database *store.Store, room string) []repairRecord {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select item_client, item_clock, paragraph_client, paragraph_clock
		from doc_list_item_repairs where artifact_id = $1 order by version, paragraph_client, paragraph_clock
	`, room)
	if err != nil {
		t.Fatalf("read the document's repair record: %v", err)
	}
	defer rows.Close()
	var records []repairRecord
	for rows.Next() {
		var itemClient, itemClock, paragraphClient, paragraphClock int64
		if err := rows.Scan(&itemClient, &itemClock, &paragraphClient, &paragraphClock); err != nil {
			t.Fatal(err)
		}
		records = append(records, repairRecord{
			item:      crdt.ID{Client: crdt.ClientID(itemClient), Clock: uint64(itemClock)},
			paragraph: crdt.ID{Client: crdt.ClientID(paragraphClient), Clock: uint64(paragraphClock)},
		})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return records
}

// deletionOf is a Yjs update that holds no struct and deletes the one clock of id.
func deletionOf(id crdt.ID) []byte {
	return encoding.EncodeBytes(func(e *encoding.Encoder) {
		e.WriteVarUint(0)
		e.WriteVarUint(1)
		e.WriteVarUint(uint64(id.Client))
		e.WriteVarUint(1)
		e.WriteVarUint(id.Clock)
		e.WriteVarUint(1)
	})
}

// requireRecordsName fails unless records hold one row for each of the IDs added names, each
// naming the fixture's first item of state and a leading paragraph the repair added to it:
// deleting the row's paragraph from a copy takes one leading paragraph off the item, and deleting
// its item takes the item out of the list.
func requireRecordsName(t *testing.T, state []byte, records []repairRecord, added *crdt.IDSet, repairs int) {
	t.Helper()
	if len(records) != repairs {
		t.Fatalf("the repair record holds %d rows, want %d: %v", len(records), repairs, records)
	}
	for _, record := range records {
		if !added.HasID(record.paragraph) {
			t.Fatalf("the record names paragraph %v, which no repair added (%s)", record.paragraph, idSetText(added))
		}
		withoutParagraph := copyPageDocument(t, state, 962)
		before := len(listItemOf(t, withoutParagraph.GetXmlFragment(fragmentName), 0).Children())
		if err := decodeStoredState(withoutParagraph, deletionOf(record.paragraph)); err != nil {
			t.Fatal(err)
		}
		if after := len(listItemOf(t, withoutParagraph.GetXmlFragment(fragmentName), 0).Children()); after != before-1 {
			t.Fatalf("deleting the recorded paragraph %v left the item %d children, from %d", record.paragraph, after, before)
		}
		withoutItem := copyPageDocument(t, state, 963)
		if err := decodeStoredState(withoutItem, deletionOf(record.item)); err != nil {
			t.Fatal(err)
		}
		if text, _ := elementText(listItemOf(t, withoutItem.GetXmlFragment(fragmentName), 0)); text != "ECHO FOXTROT" {
			t.Fatalf("deleting the recorded item %v left the list's first item %q, want the second item", record.item, text)
		}
	}
}

// sendGuarded sends message, a frame the guard narrows, and reads p to its socket's end, failing
// as requireAnsweredThenClosed does.
func sendGuarded(t *testing.T, p *statusFramePage, message []byte) {
	t.Helper()
	answered := len(p.statuses)
	p.sendSync(message)
	requireAnsweredThenClosed(t, p, answered)
}

// requireAnsweredThenClosed reads p to its socket's end and fails unless the room answered the one
// frame p sent after it held answered answers as taken, and only then closed the socket with the
// schema close: the answer has the page drop the edit it holds, so it never sends the deletion
// again, and the close has it read the document again, the item it deleted with it.
func requireAnsweredThenClosed(t *testing.T, p *statusFramePage, answered int) {
	t.Helper()
	p.readToTheEnd("the guard's close")
	var closed *gws.CloseError
	if !errors.As(p.ended, &closed) || closed.Code != contracts.DocumentSchemaCloseCode {
		t.Fatalf("the page's socket ended with %v, want the schema close %d", p.ended, contracts.DocumentSchemaCloseCode)
	}
	if got := p.statuses[answered:]; len(got) != 1 || got[0] != 1 {
		t.Fatalf("the room answered the page's narrowed frame %v before the close, want one answer of 1", got)
	}
}

func catchUp(t *testing.T, s *Service, room string) {
	t.Helper()
	if _, err := s.catchUpRoom(context.Background(), s.store.Pool, room, s.srv.GetDoc(room)); err != nil {
		t.Fatal(err)
	}
}

// A page frame that leaves an item with no leading paragraph is repaired in the same apply: the
// item gets one empty paragraph with a block ID, every child the frames left keeps its Yjs item,
// and both pages, the sender included, the stored rows, a reload and the record hold the repair.
func TestAPageFrameThatLeavesAnItemWithNoLeadingParagraphIsRepaired(t *testing.T) {
	t.Parallel()
	for _, box := range repairBoxes {
		t.Run(box.name, func(t *testing.T) {
			t.Parallel()
			r := openRepairRoom(t, repairSeed(box.box))
			first := itemChildDeletion(t, r.base, 901, 0)
			second := itemChildDeletion(t, r.base, 902, 1)
			sendAnswered(t, r.a, first)
			sendAnswered(t, r.b, second)
			waitForLandedAppends(t, r.s, r.room)
			after := crdt.EncodeStateAsUpdateV1(r.s.srv.GetDoc(r.room), nil)
			requireRepairedItem(t, "the room", copyPageDocument(t, after, 964), box.checked, 1)
			added := requireOnlyRepairAdded(t, r.base, after, 1, first, second)
			pageBarrier(t, r.b)
			requireRepairedItem(t, "the page that sent the merging frame", r.b.doc, box.checked, 1)
			pageBarrier(t, r.a)
			requireRepairedItem(t, "the other page", r.a.doc, box.checked, 1)
			requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), box.checked, 1)
			requireRecordsName(t, after, storedRepairRecords(t, r.s.store, r.room), added, 1)
			if err := r.s.srv.CloseRoom(r.room, true); err != nil {
				t.Fatal(err)
			}
			if err := r.s.warmLiveDocument(context.Background(), r.room); err != nil {
				t.Fatal(err)
			}
			requireRepairedItem(t, "the reloaded room", roomCopy(t, r.s, r.room), box.checked, 1)
		})
	}
}

// repairPair is a repairSeed document on two processes, each with a room loaded at the same head
// and one writable page in it.
type repairPair struct {
	processPair
	room     string
	pageA    *statusFramePage
	pageB    *statusFramePage
	base     []byte
	first    []byte
	second   []byte
	merged   []byte
	services map[string]*Service
	pages    map[string]*statusFramePage
	servers  map[string]*httptest.Server
}

// openRepairPair loads the document on both processes and has process a's page delete the first
// item's first paragraph and process b's page delete its second, neither process having caught up
// the other's: each room holds a well-formed item, and the stored rows merge into an item that
// has none.
func openRepairPair(t *testing.T, box string) *repairPair {
	t.Helper()
	pair := newSeededProcessPair(t, repairSeed(box))
	r := &repairPair{processPair: pair, room: pair.artifactID}
	r.pageA = dialWritableStatusFramePage(t, pair.serverA.URL, r.room)
	r.pageA.handshake()
	r.pageB = dialWritableStatusFramePage(t, pair.serverB.URL, r.room)
	r.pageB.handshake()
	r.base = crdt.EncodeStateAsUpdateV1(pair.taskA.srv.GetDoc(r.room), nil)
	r.first = itemChildDeletion(t, r.base, 901, 0)
	r.second = itemChildDeletion(t, r.base, 902, 1)
	sendAnswered(t, r.pageA, r.first)
	sendAnswered(t, r.pageB, r.second)
	waitForLandedAppends(t, pair.taskA, r.room)
	waitForLandedAppends(t, pair.taskB, r.room)
	r.merged = mergedWithout(t, r.base, r.first, r.second)
	r.services = map[string]*Service{"a": pair.taskA, "b": pair.taskB}
	r.pages = map[string]*statusFramePage{"a": r.pageA, "b": r.pageB}
	r.servers = map[string]*httptest.Server{"a": pair.serverA, "b": pair.serverB}
	return r
}

// A catch-up batch that leaves an item with no leading paragraph is repaired by the process that
// applies it, in the same apply: the repair reaches that process's page and is stored with its
// record. The other process takes the repair in with its own catch-up, repairs nothing more, and
// guards the item by the record that catch-up read.
func TestACatchUpThatLeavesAnItemWithNoLeadingParagraphIsRepairedOnEitherProcess(t *testing.T) {
	t.Parallel()
	for _, order := range [][2]string{{"a", "b"}, {"b", "a"}} {
		t.Run("repaired on "+order[0], func(t *testing.T) {
			t.Parallel()
			r := openRepairPair(t, "[x] ")
			repairer, other := r.services[order[0]], r.services[order[1]]
			catchUp(t, repairer, r.room)
			waitForLandedAppends(t, repairer, r.room)
			after := crdt.EncodeStateAsUpdateV1(repairer.srv.GetDoc(r.room), nil)
			requireRepairedItem(t, "the repairing room", copyPageDocument(t, after, 965), true, 1)
			added := requireOnlyRepairAdded(t, r.base, after, 1, r.first, r.second)
			readUntilRepaired(t, r.pages[order[0]], "the repairing process's page", true, 1)
			requireRepairedItem(t, "the stored document", storedCopy(t, repairer, r.room), true, 1)
			requireRecordsName(t, after, storedRepairRecords(t, r.database, r.room), added, 1)

			catchUp(t, other, r.room)
			waitForLandedAppends(t, other, r.room)
			requireRepairedItem(t, "the other room after its catch-up", roomCopy(t, other, r.room), true, 1)
			if records := storedRepairRecords(t, r.database, r.room); len(records) != 1 {
				t.Fatalf("the other process repaired again: %d records", len(records))
			}
			older := dialWritableStatusFramePage(t, r.servers[order[1]].URL, r.room)
			older.handshake()
			sendGuarded(t, older, ygsync.EncodeUpdate(itemDeletion(t, r.merged, 903)))
			requireRepairedItem(t, "the other room after an older page's cleanup", roomCopy(t, other, r.room), true, 1)
		})
	}
}

// Two processes that each apply the other's half of one merge before either's repair is stored
// each repair it: the item holds two empty leading paragraphs on both, its words, mark and checked
// state as they were, and both repairs are recorded. B's catch-up waits for no append, so its
// repair waits at B's gate while A's catch-up reads the store without it.
func TestTwoProcessesEachRepairOneMerge(t *testing.T) {
	t.Parallel()
	r := openRepairPair(t, "[ ] ")
	r.gateB.hold()
	catchUp(t, r.taskB, r.room)
	testwait.Until(t, "B's repair to wait at the gate", func() (int32, bool) {
		waiting := r.gateB.waiting.Load()
		return waiting, waiting > 0
	})
	catchUp(t, r.taskA, r.room)
	waitForRepairRecords(t, r.database, r.room, 1)
	r.gateB.release()
	waitForRepairRecords(t, r.database, r.room, 2)
	catchUp(t, r.taskA, r.room)
	catchUp(t, r.taskB, r.room)
	for name, s := range r.services {
		requireRepairedItem(t, "room "+name, roomCopy(t, s, r.room), false, 2)
	}
	stored := storedCopy(t, r.taskA, r.room)
	requireRepairedItem(t, "the stored document", stored, false, 2)
	state := crdt.EncodeStateAsUpdateV1(stored, nil)
	added := requireOnlyRepairAdded(t, r.base, state, 2, r.first, r.second)
	records := storedRepairRecords(t, r.database, r.room)
	requireRecordsName(t, state, records, added, 2)
	if records[0].item != records[1].item || records[0].paragraph == records[1].paragraph {
		t.Fatalf("the two repairs' records %v name two items or one paragraph", records)
	}
}

// The room's apply of the server's own committed write repairs an item the write and a page's
// deletion, which the room applied first, leave with no leading paragraph: an API delete of the
// item's first paragraph meets a page's delete of its second.
func TestTheRoomRepairsAnItemWhenItAppliesTheServersOwnWrite(t *testing.T) {
	t.Parallel()
	for _, box := range repairBoxes {
		t.Run(box.name, func(t *testing.T) {
			t.Parallel()
			r := openRepairRoom(t, repairSeed(box.box))
			tree, err := r.s.liveTree(r.s.srv.GetDoc(r.room))
			if err != nil {
				t.Fatal(err)
			}
			alpha := listItemNode(t, tree).Children[0].ID()
			if alpha == "" {
				t.Fatal("the item's first paragraph has no block ID to delete it by")
			}
			pageDeletion := itemChildDeletion(t, r.base, 902, 1)
			published := false
			r.s.beforePublish = func(write *liveWrite) {
				if write.artifactID != r.room || published {
					return
				}
				published = true
				r.a.sendSync(ygsync.EncodeUpdate(pageDeletion))
				testwait.Until(t, "the room to apply the page's deletion before the write", func() (int, bool) {
					children := roomItemChildren(t, r.s, r.room)
					return children, children == 2
				})
			}
			if _, err := joinedApplyOps(r.s, r.room, []model.EditOp{{Op: "delete", Block: alpha}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
				t.Fatal(err)
			}
			if !published {
				t.Fatal("the write published nothing into the room, so nothing here is tested")
			}
			r.a.readUntil("the page's answer", func() bool { return len(r.a.statuses) == 2 })
			waitForLandedAppends(t, r.s, r.room)
			after := crdt.EncodeStateAsUpdateV1(r.s.srv.GetDoc(r.room), nil)
			requireRepairedItem(t, "the room", copyPageDocument(t, after, 966), box.checked, 1)
			readUntilRepaired(t, r.b, "a page", box.checked, 1)
			requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), box.checked, 1)
			stored := crdt.EncodeStateAsUpdateV1(storedCopy(t, r.s, r.room), nil)
			added := crdt.ExcludeIDSet(liveIDs(t, stored), liveIDs(t, r.base))
			requireRecordsName(t, stored, storedRepairRecords(t, r.s.store, r.room), added, 1)
		})
	}
}

// listItemNode is the fixture's first item in tree.
func listItemNode(t *testing.T, tree *pmdoc.Node) *pmdoc.Node {
	t.Helper()
	for _, block := range tree.Children {
		for _, child := range block.Children {
			if child.Type == "list_item" {
				return child
			}
		}
	}
	t.Fatal("the tree holds no list item")
	return nil
}

// The record of a repair holds across a compaction, a reload and a restart: an older page's
// cleanup of the repaired item is dropped by the room that reads the record each time.
func TestARepairRecordHoldsAcrossACompactionAReloadAndARestart(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed(""))
	merged := r.merge(t, nil)
	if _, err := NewPgVersioned(r.s.store).Compact(context.Background(), r.room, 1); err != nil {
		t.Fatal(err)
	}
	if rows := storedRows(t, r.s.store, r.room); len(rows) != 1 {
		t.Fatalf("the compaction left %d rows, want the one it folded", len(rows))
	}
	if err := r.s.srv.CloseRoom(r.room, true); err != nil {
		t.Fatal(err)
	}
	reloaded := r.page(t)
	sendGuarded(t, reloaded, ygsync.EncodeUpdate(itemDeletion(t, merged, 904)))
	requireRepairedItem(t, "the reloaded room", roomCopy(t, r.s, r.room), nil, 1)

	if err := r.s.srv.CloseRoom(r.room, true); err != nil {
		t.Fatal(err)
	}
	restarted := newTestServiceOn(t, storetest.SecondProcess(t, r.s.store))
	restarted.settle = time.Hour
	server := newTestServer(t, restarted)
	page := dialWritableStatusFramePage(t, server.URL, r.room)
	page.handshake()
	sendGuarded(t, page, ygsync.EncodeUpdate(itemDeletion(t, merged, 905)))
	waitForLandedAppends(t, restarted, r.room)
	requireRepairedItem(t, "the restarted room", roomCopy(t, restarted, r.room), nil, 1)
	requireRepairedItem(t, "the stored document", storedCopy(t, restarted, r.room), nil, 1)
}

// An older page's cleanup of a repaired item, sent live, is dropped: the stored document and the
// other page keep the item and its words, and the page that sent it gets the schema close.
func TestTheGuardDropsAnOlderPagesCleanupOfARepairedItem(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed("[x] "))
	merged := r.merge(t, true)
	older := r.page(t)
	sendGuarded(t, older, ygsync.EncodeUpdate(itemDeletion(t, merged, 906)))
	waitForLandedAppends(t, r.s, r.room)
	requireRepairedItem(t, "the room", roomCopy(t, r.s, r.room), true, 1)
	requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), true, 1)
	pageBarrier(t, r.a)
	requireRepairedItem(t, "the other page", r.a.doc, true, 1)
}

// A reconnecting page's SyncStep2 that carries its cleanup of a repaired item with an unrelated
// edit and a deliberate deletion of text in another item applies all but the cleanup, and a
// resend of the same delete set on the next reconnect is dropped again.
func TestTheGuardJudgesAReconnectsSyncStep2AndItsResend(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed(""))
	merged := r.merge(t, nil)
	offline := copyPageDocument(t, merged, 907)
	fragment := offline.GetXmlFragment(fragmentName)
	list := firstListOf(t, fragment)
	outside := fragment.Children()[0].(*crdt.YXmlElement)
	docspeer.Transact(offline, func(tx *crdt.Transaction) {
		list.Delete(tx, 0, 1)
		outsideText := outside.Children()[0].(*crdt.YXmlText)
		outsideText.Insert(tx, outsideText.Len(), " GOLF HOTEL", nil)
		echo := list.Children()[0].(*crdt.YXmlElement)
		echoText := echo.Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
		echoText.Delete(tx, len("ECHO"), len(" FOXTROT"))
	})
	for _, attempt := range []string{"reconnect", "resend"} {
		page := r.page(t)
		sendGuarded(t, page, encodeSyncStep2Update(crdt.EncodeStateAsUpdateV1(offline, r.s.srv.GetDoc(r.room).StateVector())))
		waitForLandedAppends(t, r.s, r.room)
		for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
			requireRepairedItem(t, attempt+": the "+where, doc, nil, 1)
			text, _ := elementText(doc.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement))
			if text != "Outside words. GOLF HOTEL" {
				t.Fatalf("%s: the %s's unrelated paragraph reads %q", attempt, where, text)
			}
			if echo, _ := elementText(listItemOf(t, doc.GetXmlFragment(fragmentName), 1)); echo != "ECHO" {
				t.Fatalf("%s: the %s's second item reads %q, want the page's deletion of its text applied", attempt, where, echo)
			}
		}
	}
}

// A deliberate deletion of a repaired item applies from a page that holds the repair, whose
// deletion names the repair's paragraph; one from a page that never saw the repair keeps the item,
// and that page gets the schema close.
func TestADeliberateDeletionOfARepairedItem(t *testing.T) {
	t.Parallel()
	t.Run("from a page that saw the repair", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		r.merge(t, nil)
		pageBarrier(t, r.a)
		requireRepairedItem(t, "the page", r.a.doc, nil, 1)
		sendAnswered(t, r.a, itemDeletion(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 908))
		requirePageStillOpen(t, r.a)
		waitForLandedAppends(t, r.s, r.room)
		for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
			if text, _ := elementText(listItemOf(t, doc.GetXmlFragment(fragmentName), 0)); text != "ECHO FOXTROT" {
				t.Fatalf("the %s's first item reads %q, want the repaired item deleted", where, text)
			}
		}
	})
	t.Run("from a page before the repair", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		r.merge(t, nil)
		early := r.page(t)
		sendGuarded(t, early, ygsync.EncodeUpdate(itemDeletion(t, r.base, 909)))
		waitForLandedAppends(t, r.s, r.room)
		requireRepairedItem(t, "the room", roomCopy(t, r.s, r.room), nil, 1)
		requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), nil, 1)
	})
}

// Ordinary single-writer edits and merges that leave every item well formed make no repair: one
// stored row for each frame and no record.
func TestOrdinaryEditsAndValidMergesMakeNoRepair(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed("[x] "))
	rows := len(storedRows(t, r.s.store, r.room))
	typed := copyPageDocument(t, r.base, 911)
	alpha := listItemOf(t, typed.GetXmlFragment(fragmentName), 0).Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	typing := docspeer.Transact(typed, func(tx *crdt.Transaction) { alpha.Insert(tx, alpha.Len(), " more", nil) })
	sendAnswered(t, r.a, typing)
	deletion := itemChildDeletion(t, crdt.EncodeStateAsUpdateV1(typed, nil), 912, 0)
	concurrent := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(typed, nil), 913)
	bravo := listItemOf(t, concurrent.GetXmlFragment(fragmentName), 0).Children()[1].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	typingBravo := docspeer.Transact(concurrent, func(tx *crdt.Transaction) { bravo.Insert(tx, 0, "NEW ", nil) })
	sendAnswered(t, r.a, deletion)
	sendAnswered(t, r.b, typingBravo)
	waitForLandedAppends(t, r.s, r.room)
	if got := len(storedRows(t, r.s.store, r.room)); got != rows+3 {
		t.Fatalf("three frames stored %d rows, want 3", got-rows)
	}
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 0 {
		t.Fatalf("well-formed edits recorded repairs %v", records)
	}
	after := crdt.EncodeStateAsUpdateV1(r.s.srv.GetDoc(r.room), nil)
	if added := crdt.ExcludeIDSet(liveIDs(t, after), liveIDs(t, mergedWithout(t, r.base, typing, deletion, typingBravo))); !added.IsEmpty() {
		t.Fatalf("the room added %s to the pages' edits", idSetText(added))
	}
	item := listItemOf(t, roomCopy(t, r.s, r.room).GetXmlFragment(fragmentName), 0)
	if text, _ := elementText(item.Children()[0].(*crdt.YXmlElement)); text != "NEW BRAVO" {
		t.Fatalf("the item's first paragraph reads %q", text)
	}
}

// A deliberate deletion of an item, and of text inside one, applies through a page and through
// the API: no record guards an item nothing repaired.
func TestADeliberateDeletionOfAnItemOrItsTextApplies(t *testing.T) {
	t.Parallel()
	t.Run("page", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		sendAnswered(t, r.a, itemDeletion(t, r.base, 914))
		textDeletion := copyPageDocument(t, r.base, 915)
		echo := listItemOf(t, textDeletion.GetXmlFragment(fragmentName), 1).Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
		sendAnswered(t, r.b, docspeer.Transact(textDeletion, func(tx *crdt.Transaction) { echo.Delete(tx, len("ECHO"), len(" FOXTROT")) }))
		requirePageStillOpen(t, r.a)
		requirePageStillOpen(t, r.b)
		waitForLandedAppends(t, r.s, r.room)
		for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
			if text, _ := elementText(listItemOf(t, doc.GetXmlFragment(fragmentName), 0)); text != "ECHO" {
				t.Fatalf("the %s's list reads %q first, want the first item deleted and FOXTROT with it", where, text)
			}
		}
	})
	t.Run("API", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		tree, err := r.s.liveTree(r.s.srv.GetDoc(r.room))
		if err != nil {
			t.Fatal(err)
		}
		alice := model.Actor{Kind: "user", ID: "alice"}
		if _, err := joinedApplyOps(r.s, r.room, []model.EditOp{{Op: "delete", Block: listItemNode(t, tree).ID()}}, alice, nil); err != nil {
			t.Fatal(err)
		}
		if _, err := joinedApplyOps(r.s, r.room, []model.EditOp{{Op: "delete", Find: "FOXTROT"}}, alice, nil); err != nil {
			t.Fatal(err)
		}
		waitForLandedAppends(t, r.s, r.room)
		text, err := r.s.Text(context.Background(), r.room)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "ALPHA") || strings.Contains(text, "CHARLIE") || strings.Contains(text, "FOXTROT") || !strings.Contains(text, "ECHO") {
			t.Fatalf("the document reads %q, want the first item and FOXTROT deleted", text)
		}
		if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 0 {
			t.Fatalf("deliberate deletions recorded repairs %v", records)
		}
	})
}

// The page update check still refuses a node the schema never admits inside an item: the repair
// runs only after an apply that stands.
func TestTheTypeRefusalStillRefusesInsideAnItem(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed(""))
	writer := copyPageDocument(t, r.base, 916)
	item := listItemOf(t, writer.GetXmlFragment(fragmentName), 0)
	update := docspeer.Transact(writer, func(tx *crdt.Transaction) {
		item.Delete(tx, 0, 2)
		item.InsertText(tx, 0, crdt.NewYXmlText())
	})
	r.a.sendSync(ygsync.EncodeUpdate(update))
	r.a.readToTheEnd("the type refusal")
	var closed *gws.CloseError
	if !errors.As(r.a.ended, &closed) || closed.Code != contracts.DocumentTooLargeCloseCode || closed.Text != contracts.DocumentUpdateRefusedCloseReason {
		t.Fatalf("the page's socket ended with %v, want the type refusal's close", r.a.ended)
	}
	if after := crdt.EncodeStateAsUpdateV1(r.s.srv.GetDoc(r.room), nil); !sameIDSet(liveIDs(t, after), liveIDs(t, r.base)) {
		t.Fatal("the refused frame, or a repair of it, changed the room")
	}
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 0 {
		t.Fatalf("a refused frame recorded repairs %v", records)
	}
}

// failingAppends is the store over the database whose room appends fail while fail is set.
type failingAppends struct {
	VersionedStore
	fail atomic.Bool
}

func (f *failingAppends) AppendRoomFlush(ctx context.Context, room string, flush *RoomFlush, through uint64, credit *UpdateCredit) (persistence.Version, error) {
	if f.fail.Load() {
		return 0, errors.New("the test's store refuses the room's append")
	}
	return f.VersionedStore.AppendRoomFlush(ctx, room, flush, through, credit)
}

// failingRepairRoom is a repairSeed document whose room's appends fail while appends.fail is set,
// with one writable page, and base, the room's state as the page loaded it.
type failingRepairRoom struct {
	s        *Service
	database *store.Store
	room     string
	server   *httptest.Server
	page     *statusFramePage
	appends  *failingAppends
	base     []byte
}

func openFailingRepairRoom(t *testing.T) *failingRepairRoom {
	t.Helper()
	seed := repairSeed("")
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
	appends := &failingAppends{VersionedStore: NewPgVersioned(database)}
	deps := testServiceDeps(database)
	deps.Persistence, deps.Settle = appends, time.Hour
	s := New(deps)
	s.SetFormGate(formKept)
	testcleanup.Add(t, func() {
		if err := s.Shutdown(context.Background()); err != nil {
			t.Errorf("shutdown the document service: %v", err)
		}
	})
	r := &failingRepairRoom{s: s, database: database, room: room, server: newTestServer(t, s), appends: appends}
	r.page = dialWritableStatusFramePage(t, r.server.URL, room)
	r.page.handshake()
	waitForLandedAppends(t, s, room)
	r.base = crdt.EncodeStateAsUpdateV1(s.srv.GetDoc(room), nil)
	return r
}

// deleteFirstParagraph has the page delete the first item's first paragraph, which the room
// stores.
func (r *failingRepairRoom) deleteFirstParagraph(t *testing.T) {
	t.Helper()
	sendAnswered(t, r.page, itemChildDeletion(t, r.base, 901, 0))
	waitForLandedAppends(t, r.s, r.room)
}

// requireNothingOfTheRepair reads the page to its socket's end, which the room's failure brings,
// and fails unless the page never received the commit that held the repair the room could not
// store - its item still starts with the paragraph first, the one the page itself kept - and the
// store holds neither the repair nor a record of it.
func (r *failingRepairRoom) requireNothingOfTheRepair(t *testing.T, first string) {
	t.Helper()
	r.page.readToTheEnd("the close of the room whose repair could not be stored")
	item := listItemOf(t, r.page.doc.GetXmlFragment(fragmentName), 0)
	if text, _ := elementText(item.Children()[0].(*crdt.YXmlElement)); text != first {
		t.Fatalf("the page's item starts with %q, want %s: the room relayed a commit whose repair it could not store", text, first)
	}
	if children := len(listItemOf(t, storedCopy(t, r.s, r.room).GetXmlFragment(fragmentName), 0).Children()); children != 1 {
		t.Fatalf("the store holds %d children of the item, want the sublist alone: no repair it could not store", children)
	}
	if records := storedRepairRecords(t, r.database, r.room); len(records) != 0 {
		t.Fatalf("the store records repairs %v it does not hold", records)
	}
}

// requireReloadRepairs lets the room's appends through again and fails unless a page that
// connects once the failed room is gone reads the item repaired, the repair the reload made stored
// with its record.
func (r *failingRepairRoom) requireReloadRepairs(t *testing.T) {
	t.Helper()
	r.appends.fail.Store(false)
	if err := r.s.awaitRoomRecovery(context.Background(), r.room); err != nil {
		t.Fatal(err)
	}
	reloaded := dialWritableStatusFramePage(t, r.server.URL, r.room)
	reloaded.handshake()
	requireRepairedItem(t, "the page of the reloaded room", reloaded.doc, nil, 1)
	stored := storedCopy(t, r.s, r.room)
	requireRepairedItem(t, "the stored document after the reload", stored, nil, 1)
	state := crdt.EncodeStateAsUpdateV1(stored, nil)
	added := crdt.ExcludeIDSet(liveIDs(t, state), liveIDs(t, r.base))
	requireRecordsName(t, state, storedRepairRecords(t, r.database, r.room), added, 1)
}

// A catch-up's repair the room cannot store is relayed to no page: the room relays the batch only
// once the repair is stored, and the append's failure fails the room, as the failure of any of
// its appends does. The catch-up itself waits for no append. The store then holds the merged item
// with no repair, which the reloaded room repairs before any page reads it.
func TestARepairTheRoomCannotStoreIsRelayedToNoPage(t *testing.T) {
	t.Parallel()
	r := openFailingRepairRoom(t)
	r.deleteFirstParagraph(t)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, r.database)), r.room, itemChildDeletion(t, r.base, 902, 1))
	r.appends.fail.Store(true)
	if _, err := r.s.catchUpRoom(context.Background(), r.s.store.Pool, r.room, r.s.srv.GetDoc(r.room)); err != nil {
		t.Fatalf("the catch-up answered %v: it waits for no append of its repair", err)
	}
	r.requireNothingOfTheRepair(t, "BRAVO")
	r.requireReloadRepairs(t)
}

// A catch-up a settlement runs under the document's lock relays its batch's repair only once the
// repair is stored, too: the settlement does not store it, since a catch-up of another process's
// rows moves the room's generation and the settlement commits nothing, and a repair whose store
// then fails reaches no page.
func TestACatchUpInsideASettlementRelaysNoRepairTheRoomCannotStore(t *testing.T) {
	t.Parallel()
	r := openFailingRepairRoom(t)
	r.deleteFirstParagraph(t)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, r.database)), r.room, itemChildDeletion(t, r.base, 902, 1))
	r.appends.fail.Store(true)
	settleNow(r.s, r.room)
	r.requireNothingOfTheRepair(t, "BRAVO")
	r.requireReloadRepairs(t)
}

// A published write's repair the room cannot store is relayed to no page either: an API delete
// of the item's first paragraph meets the page's delete of its second, which the room applied and
// stored first, and the reloaded room repairs the merged item the two left in the store.
func TestAPublishedWritesRepairTheRoomCannotStoreIsRelayedToNoPage(t *testing.T) {
	t.Parallel()
	r := openFailingRepairRoom(t)
	tree, err := r.s.liveTree(r.s.srv.GetDoc(r.room))
	if err != nil {
		t.Fatal(err)
	}
	alpha := listItemNode(t, tree).Children[0].ID()
	if alpha == "" {
		t.Fatal("the item's first paragraph has no block ID to delete it by")
	}
	published := false
	r.s.beforePublish = func(write *liveWrite) {
		if write.artifactID != r.room || published {
			return
		}
		published = true
		sendAnswered(t, r.page, itemChildDeletion(t, r.base, 902, 1))
		r.appends.fail.Store(true)
	}
	if _, err := joinedApplyOps(r.s, r.room, []model.EditOp{{Op: "delete", Block: alpha}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
		t.Fatal(err)
	}
	if !published {
		t.Fatal("the write published nothing into the room, so nothing here is tested")
	}
	r.requireNothingOfTheRepair(t, "ALPHA")
	r.requireReloadRepairs(t)
}
