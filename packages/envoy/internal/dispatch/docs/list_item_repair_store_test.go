package docs

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitForRepairRecords waits until the store records count repairs of room.
func waitForRepairRecords(t *testing.T, database *store.Store, room string, count int) {
	t.Helper()
	testwait.Until(t, "the store to record the repairs", func() (int, bool) {
		records := len(storedRepairRecords(t, database, room))
		return records, records == count
	})
}

// holdsRepairedItem is whether doc's first item holds empty leading paragraphs and then the
// fixture's sublist alone, which requireRepairedItem then reads in full.
func holdsRepairedItem(doc *crdt.Doc, leading int) bool {
	for _, child := range doc.GetXmlFragment(fragmentName).Children() {
		list, ok := child.(*crdt.YXmlElement)
		if !ok || list.NodeName != "bullet_list" {
			continue
		}
		items := list.Children()
		if len(items) == 0 {
			return false
		}
		item, ok := items[0].(*crdt.YXmlElement)
		if !ok {
			return false
		}
		children := item.Children()
		if len(children) != leading+1 {
			return false
		}
		for index, child := range children {
			element, ok := child.(*crdt.YXmlElement)
			if !ok || (index < leading) != (element.NodeName == "paragraph") || (index < leading && element.Len() != 0) {
				return false
			}
		}
		return true
	}
	return false
}

// readUntilRepaired reads p's frames until its copy of the document holds the repaired item: the
// room relays a commit that holds a repair only once the repair is stored.
func readUntilRepaired(t *testing.T, p *statusFramePage, where string, checked any, leading int) {
	t.Helper()
	p.readUntil(where+" to receive the repaired item", func() bool { return holdsRepairedItem(p.doc, leading) })
	requireRepairedItem(t, where, p.doc, checked, leading)
}

// outsideTyping is a page's frame, made on a copy of state as client, that types words at the end
// of the paragraph outside the list.
func outsideTyping(t *testing.T, state []byte, client crdt.ClientID, words string) []byte {
	t.Helper()
	doc := copyPageDocument(t, state, client)
	text := doc.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
	return docspeer.Transact(doc, func(tx *crdt.Transaction) { text.Insert(tx, text.Len(), words, nil) })
}

func outsideText(doc *crdt.Doc) string {
	text, _ := elementText(doc.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement))
	return text
}

// firstItemText is the text of the first item of doc's list.
func firstItemText(t *testing.T, doc *crdt.Doc) string {
	t.Helper()
	text, _ := elementText(listItemOf(t, doc.GetXmlFragment(fragmentName), 0))
	return text
}

// awaitClosed waits for done to close, failing the test once the wait gives up.
func awaitClosed(t *testing.T, done <-chan struct{}, what string) {
	t.Helper()
	if _, ok := testwait.Received(t, done); !ok {
		t.Fatalf("waited for %s, which never came", what)
	}
}

// A follower's catch-up whose batch the room repairs and a settlement of the same document both
// finish when the settlement takes the document's lock while the repair waits to be stored, and
// catches the room up under that lock: the catch-up holds the room's catch-up mutex for its apply
// alone and waits for no append, and the repair is stored once the settlement lets the lock go.
func TestACatchUpRepairAndASettlementOfOneDocumentBothFinish(t *testing.T) {
	t.Parallel()
	r := openRepairPair(t, "")
	b := r.taskB
	r.gateB.hold()
	followed := make(chan error, 1)
	go func() {
		_, err := b.catchUpRoom(context.Background(), b.store.Pool, r.room, b.srv.GetDoc(r.room))
		followed <- err
	}()
	testwait.Until(t, "B's repair to wait at the gate", func() (int32, bool) {
		waiting := r.gateB.waiting.Load()
		return waiting, waiting > 0
	})
	sendAnswered(t, r.pageA, outsideTyping(t, crdt.EncodeStateAsUpdateV1(r.pageA.doc, nil), 917, " GOLF"))
	waitForLandedAppends(t, r.taskA, r.room)
	locked := make(chan struct{})
	var lockedOnce sync.Once
	b.afterSettleLock = func(room string) {
		if room == r.room {
			lockedOnce.Do(func() { close(locked) })
		}
	}
	settled := make(chan struct{})
	go func() {
		defer close(settled)
		settleNow(b, r.room)
	}()
	awaitClosed(t, locked, "B's settlement taking the document's lock")
	r.gateB.release()
	awaitClosed(t, settled, "B's settlement to finish beside the follower's catch-up")
	if err, ok := testwait.Received(t, followed); !ok || err != nil {
		t.Fatalf("the follower's catch-up answered %v (finished %t)", err, ok)
	}
	waitForRepairRecords(t, r.database, r.room, 1)
	catchUp(t, b, r.room)
	room := roomCopy(t, b, r.room)
	requireRepairedItem(t, "B's room", room, nil, 1)
	if text := outsideText(room); text != "Outside words. GOLF" {
		t.Fatalf("B's room's outside paragraph reads %q, want A's typing caught up", text)
	}
	requireRepairedItem(t, "the stored document", storedCopy(t, b, r.room), nil, 1)
}

// storeMergedHistory stores a repairSeed document and then each half of the merged-item witness as
// a row of its own, as a build before the repair stored them: no repair and no record. It answers
// the document's state before the halves and the halves' frames.
func storeMergedHistory(t *testing.T, database *store.Store, room, box string) (base []byte, halves [][]byte) {
	t.Helper()
	tree, err := pmdoc.Parse(repairSeed(box))
	if err != nil {
		t.Fatal(err)
	}
	if base, err = encodeDocumentTreeHolding(tree, tree, nil); err != nil {
		t.Fatal(err)
	}
	versioned := NewPgVersioned(database)
	appendUpdates(t, versioned, room, base)
	halves = [][]byte{itemChildDeletion(t, base, 901, 0), itemChildDeletion(t, base, 902, 1)}
	for _, half := range halves {
		appendUpdates(t, versioned, room, half)
	}
	return base, halves
}

// A history a build before the repair stored, holding a list item left with no leading paragraph,
// is repaired as the room loads it, before any page reads it: the first page is admitted and its
// first copy, the stored rows and the record hold the repaired item.
func TestALoadOfAHistoryWithAnItemLeftWithNoLeadingParagraphRepairsItFirst(t *testing.T) {
	t.Parallel()
	for _, box := range repairBoxes {
		t.Run(box.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			room := createDocument(t, database, repairSeed(box.box))
			base, halves := storeMergedHistory(t, database, room, box.box)
			s := newTestServiceOn(t, database)
			s.settle = time.Hour
			page := dialWritableStatusFramePage(t, newTestServer(t, s).URL, room)
			page.handshake()
			requireRepairedItem(t, "the page's first copy", page.doc, box.checked, 1)
			stored := storedCopy(t, s, room)
			requireRepairedItem(t, "the stored document", stored, box.checked, 1)
			state := crdt.EncodeStateAsUpdateV1(stored, nil)
			added := requireOnlyRepairAdded(t, base, state, 1, halves...)
			requireRecordsName(t, state, storedRepairRecords(t, database, room), added, 1)
		})
	}
}

// A document with no item left without a leading paragraph loads as before: the load repairs
// nothing and stores nothing.
func TestACleanDocumentsLoadStoresNothing(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed("[x] "))
	rows := storedRows(t, r.s.store, r.room)
	if err := r.s.srv.CloseRoom(r.room, true); err != nil {
		t.Fatal(err)
	}
	page := r.page(t)
	if got := storedRows(t, r.s.store, r.room); len(got) != len(rows) {
		t.Fatalf("the load of a well-formed document stored %d rows", len(got)-len(rows))
	}
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 0 {
		t.Fatalf("the load of a well-formed document recorded repairs %v", records)
	}
	if !sameIDSet(liveIDs(t, crdt.EncodeStateAsUpdateV1(page.doc, nil)), liveIDs(t, r.base)) {
		t.Fatal("the reload changed the document")
	}
}

// replaceRepairParagraph has page a, which holds the repair, put a paragraph of its own at the
// repaired item's start and delete the repair's: the item leads with a paragraph and its record
// names none that is live.
func replaceRepairParagraph(t *testing.T, r *repairRoom) {
	t.Helper()
	pageBarrier(t, r.a)
	doc := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 918)
	item := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
	sendAnswered(t, r.a, docspeer.Transact(doc, func(tx *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		paragraph.SetAttributeValue(tx, pmdoc.BlockIDAttr, pmdoc.MintBlockID())
		item.InsertElement(tx, 0, paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(tx, 0, text)
		text.Insert(tx, 0, "INDIA", nil)
		item.Delete(tx, 1, 1)
	}))
}

// A record whose paragraphs are all deleted guards its item no more: a page's deliberate deletion
// of the item applies. A later loss of the item's leading paragraph is repaired again, and
// recorded.
func TestARecordWhoseParagraphsAreAllDeletedNoLongerGuardsItsItem(t *testing.T) {
	t.Parallel()
	t.Run("a deletion of the item applies", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		r.merge(t, nil)
		replaceRepairParagraph(t, r)
		sendAnswered(t, r.a, itemDeletion(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 919))
		requirePageStillOpen(t, r.a)
		waitForLandedAppends(t, r.s, r.room)
		for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
			if text := firstItemText(t, doc); text != "ECHO FOXTROT" {
				t.Fatalf("the %s's first item reads %q, want the item deleted", where, text)
			}
		}
	})
	t.Run("a later loss of the leading paragraph is repaired again", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		r.merge(t, nil)
		replaceRepairParagraph(t, r)
		doc := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 920)
		item := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
		sendAnswered(t, r.a, docspeer.Transact(doc, func(tx *crdt.Transaction) { item.Delete(tx, 0, 1) }))
		waitForLandedAppends(t, r.s, r.room)
		requireRepairedItem(t, "the room", roomCopy(t, r.s, r.room), nil, 1)
		requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), nil, 1)
		if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 2 {
			t.Fatalf("the store records %d repairs, want the first and the one the later loss made", len(records))
		}
	})
}

// A record that names a paragraph the history does not hold - the release before this one leaves
// such a record when its prune drops the row that held the repair - guards nothing: a page's
// deliberate deletion of the item applies.
func TestARecordNamingAParagraphTheHistoryDoesNotHoldGuardsNothing(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed(""))
	doc := copyPageDocument(t, r.base, 921)
	element := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
	var item crdt.ID
	doc.View(func(view *crdt.ApplyView) { item, _ = view.ItemID(element) })
	rows := storedRows(t, r.s.store, r.room)
	if _, err := r.s.store.Pool.Exec(context.Background(), `
		insert into doc_list_item_repairs (artifact_id, version, item_client, item_clock, paragraph_client, paragraph_clock)
		values ($1, $2, $3, $4, 4242, 7)
	`, r.room, rows[len(rows)-1].version, int64(item.Client), int64(item.Clock)); err != nil {
		t.Fatal(err)
	}
	if err := r.s.srv.CloseRoom(r.room, true); err != nil {
		t.Fatal(err)
	}
	page := r.page(t)
	sendAnswered(t, page, itemDeletion(t, crdt.EncodeStateAsUpdateV1(page.doc, nil), 922))
	requirePageStillOpen(t, page)
	waitForLandedAppends(t, r.s, r.room)
	if text := firstItemText(t, roomCopy(t, r.s, r.room)); text != "ECHO FOXTROT" {
		t.Fatalf("the room's first item reads %q, want the item deleted", text)
	}
}

// A rebuild, a deletion of the stored history and a prune each delete the records of the rows
// they remove.
func TestARebuildADeletionAndAPruneClearTheRecordsOfTheRowsTheyRemove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, remove := range []struct {
		name string
		run  func(t *testing.T, r *repairRoom, rows []updateRow) error
	}{
		{"rebuild", func(t *testing.T, r *repairRoom, rows []updateRow) error {
			tx, err := r.s.store.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := NewPgVersioned(r.s.store).RebuildTx(ctx, tx, r.room, persistence.Version(rows[len(rows)-1].version), r.base); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}},
		{"deletion", func(t *testing.T, r *repairRoom, _ []updateRow) error {
			return NewPgVersioned(r.s.store).Delete(ctx, r.room)
		}},
		{"prune", func(t *testing.T, r *repairRoom, rows []updateRow) error {
			return NewPgVersioned(r.s.store).PruneAfter(ctx, r.room, persistence.Version(rows[len(rows)-2].version), nil)
		}},
	} {
		t.Run(remove.name, func(t *testing.T) {
			t.Parallel()
			r := openRepairRoom(t, repairSeed(""))
			r.merge(t, nil)
			if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 1 {
				t.Fatalf("the merge recorded %d repairs, want 1", len(records))
			}
			if err := r.s.srv.CloseRoom(r.room, true); err != nil {
				t.Fatal(err)
			}
			if err := remove.run(t, r, storedRows(t, r.s.store, r.room)); err != nil {
				t.Fatal(err)
			}
			if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 0 {
				t.Fatalf("the %s left the records %v of the rows it removed", remove.name, records)
			}
		})
	}
}

// landingFrames are two frames of a page, made on a copy of base as client 925: early puts a
// paragraph at the first item's start, and late, made after it, puts a bullet list of one item,
// LIMA, before that paragraph. late, sent first, waits, guarded, for the paragraph it was placed
// against; once the room holds early, late lands in a commit of its own and leaves the item
// starting with a list.
func landingFrames(t *testing.T, base []byte) (late, early []byte) {
	t.Helper()
	writer := copyPageDocument(t, base, 925)
	item := listItemOf(t, writer.GetXmlFragment(fragmentName), 0)
	early = docspeer.Transact(writer, func(tx *crdt.Transaction) {
		paragraph := crdt.NewYXmlElement("paragraph")
		paragraph.SetAttributeValue(tx, pmdoc.BlockIDAttr, pmdoc.MintBlockID())
		item.InsertElement(tx, 0, paragraph)
	})
	late = docspeer.Transact(writer, func(tx *crdt.Transaction) {
		list := crdt.NewYXmlElement("bullet_list")
		item.InsertElement(tx, 0, list)
		inner := crdt.NewYXmlElement("list_item")
		list.InsertElement(tx, 0, inner)
		paragraph := crdt.NewYXmlElement("paragraph")
		paragraph.SetAttributeValue(tx, pmdoc.BlockIDAttr, pmdoc.MintBlockID())
		inner.InsertElement(tx, 0, paragraph)
		text := crdt.NewYXmlText()
		paragraph.InsertText(tx, 0, text)
		text.Insert(tx, 0, "LIMA", nil)
	})
	return late, early
}

// landedItemRepaired is whether doc's first item starts with an empty paragraph that carries a
// block ID and then the bullet list the landing put at its start.
func landedItemRepaired(doc *crdt.Doc) bool {
	children := doc.GetXmlFragment(fragmentName).Children()
	if len(children) < 2 {
		return false
	}
	list, ok := children[1].(*crdt.YXmlElement)
	if !ok || len(list.Children()) == 0 {
		return false
	}
	item, ok := list.Children()[0].(*crdt.YXmlElement)
	if !ok || len(item.Children()) < 2 {
		return false
	}
	first, ok := item.Children()[0].(*crdt.YXmlElement)
	if !ok || first.NodeName != "paragraph" || first.Len() != 0 {
		return false
	}
	if id, _ := first.GetAttributeValue(pmdoc.BlockIDAttr); id == nil || id == "" {
		return false
	}
	second, ok := item.Children()[1].(*crdt.YXmlElement)
	return ok && second.NodeName == "bullet_list"
}

// watchRepairedLandings counts the guarded landings of live that its apply repair wrote to.
func watchRepairedLandings(t *testing.T, live *crdt.Doc) *atomic.Int32 {
	t.Helper()
	var landings atomic.Int32
	unsubscribe := live.OnGuardedCommit(func(_ []byte, origin any) {
		if landing, ok := origin.(*crdt.GuardedLanding); ok && landing.Rewritten {
			landings.Add(1)
		}
	})
	t.Cleanup(unsubscribe)
	return &landings
}

// A guarded landing that leaves an item with no leading paragraph is repaired in the landing's
// commit, which the room stores with the repair's record and relays to its pages once stored.
func TestAGuardedLandingThatLeavesAnItemWithNoLeadingParagraphIsRepaired(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed("[x] "))
	landings := watchRepairedLandings(t, r.s.srv.GetDoc(r.room))
	late, early := landingFrames(t, r.base)
	answered := len(r.a.statuses)
	r.a.sendSync(ygsync.EncodeUpdate(late))
	r.a.sendSync(ygsync.EncodeUpdate(early))
	r.a.readUntil("the room's answers to both frames", func() bool { return len(r.a.statuses) >= answered+2 })
	waitForLandedAppends(t, r.s, r.room)
	if got := landings.Load(); got != 1 {
		t.Fatalf("the room's guarded commits held %d landings its repair wrote to, want 1: the repair was not the landing's", got)
	}
	for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
		if !landedItemRepaired(doc) {
			t.Fatalf("the %s's first item does not start with the repair's paragraph and the landed list", where)
		}
	}
	r.b.readUntil("a page to receive the repaired landing", func() bool { return landedItemRepaired(r.b.doc) })
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 1 {
		t.Fatalf("the store records %d repairs, want the landing's", len(records))
	}
}

// A guarded landing whose repair the room cannot store reaches no page: its commit, which the
// repair wrote to, is relayed only once stored, and the failed append fails the room. The page's
// guarded frame is stored; another process stores the frame it waits for, and the room's catch-up
// of that row, which it stores no row for, lands it. The page holds the catch-up's batch and
// nothing of the landing, and the store records no repair.
func TestAGuardedLandingWhoseRepairCannotBeStoredReachesNoPage(t *testing.T) {
	t.Parallel()
	r := openFailingRepairRoom(t)
	landings := watchRepairedLandings(t, r.s.srv.GetDoc(r.room))
	late, early := landingFrames(t, r.base)
	answered := len(r.page.statuses)
	r.page.sendSync(ygsync.EncodeUpdate(late))
	r.page.readUntil("the answer to the guarded frame", func() bool { return len(r.page.statuses) > answered })
	waitForLandedAppends(t, r.s, r.room)
	appendUpdates(t, NewPgVersioned(storetest.SecondProcess(t, r.database)), r.room, early)
	r.appends.fail.Store(true)
	catchUp(t, r.s, r.room)
	r.page.readToTheEnd("the close of the room whose landing could not be stored")
	if got := landings.Load(); got != 1 {
		t.Fatalf("the room's guarded commits held %d landings its repair wrote to, want 1", got)
	}
	added := crdt.ExcludeIDSet(liveIDs(t, crdt.EncodeStateAsUpdateV1(r.page.doc, nil)), liveIDs(t, r.base))
	for _, client := range added.Clients() {
		if client != 925 {
			t.Fatalf("the page holds %s, structs no page wrote: the room relayed a landing's repair it could not store", idSetText(added))
		}
	}
	if records := storedRepairRecords(t, r.database, r.room); len(records) != 0 {
		t.Fatalf("the store records repairs %v it does not hold", records)
	}
}

// An older page's deletion of the whole list that holds a repaired item keeps the list and the
// item, and deletes the list's other item, which no record guards; the page is answered and then
// gets the schema close.
func TestTheGuardKeepsARepairedItemWhoseListAnOlderPageDeletes(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed(""))
	merged := r.merge(t, nil)
	doc := copyPageDocument(t, merged, 923)
	fragment := doc.GetXmlFragment(fragmentName)
	listDeletion := docspeer.Transact(doc, func(tx *crdt.Transaction) { fragment.Delete(tx, 1, 1) })
	sendGuarded(t, r.page(t), ygsync.EncodeUpdate(listDeletion))
	waitForLandedAppends(t, r.s, r.room)
	for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
		requireRepairedItem(t, "the "+where, doc, nil, 1)
		if items := len(firstListOf(t, doc.GetXmlFragment(fragmentName)).Children()); items != 1 {
			t.Fatalf("the %s's list holds %d items, want the repaired item alone", where, items)
		}
	}
}

// A deliberate deletion of a repaired item through the API applies, and so does a page's deletion
// of text inside a repaired item: the guard judges only a page's deletion of a whole item.
func TestAnAPIDeletionOfARepairedItemAndADeletionOfTextInsideOneApply(t *testing.T) {
	t.Parallel()
	t.Run("API", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		r.merge(t, nil)
		tree, err := r.s.liveTree(r.s.srv.GetDoc(r.room))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := joinedApplyOps(r.s, r.room, []model.EditOp{{Op: "delete", Block: listItemNode(t, tree).ID()}}, model.Actor{Kind: "user", ID: "alice"}, nil); err != nil {
			t.Fatal(err)
		}
		waitForLandedAppends(t, r.s, r.room)
		text, err := r.s.Text(context.Background(), r.room)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text, "CHARLIE") || !strings.Contains(text, "ECHO") {
			t.Fatalf("the document reads %q, want the repaired item deleted", text)
		}
		requirePageStillOpen(t, r.a)
	})
	t.Run("text inside", func(t *testing.T) {
		t.Parallel()
		r := openRepairRoom(t, repairSeed(""))
		r.merge(t, nil)
		pageBarrier(t, r.a)
		doc := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 924)
		item := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
		sublist := item.Children()[1].(*crdt.YXmlElement)
		charlie := sublist.Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
		sendAnswered(t, r.a, docspeer.Transact(doc, func(tx *crdt.Transaction) { charlie.Delete(tx, 0, len("CHARLIE ")) }))
		requirePageStillOpen(t, r.a)
		waitForLandedAppends(t, r.s, r.room)
		for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
			if text := firstItemText(t, doc); text != "DELTA" {
				t.Fatalf("the %s's repaired item reads %q, want the page's deletion of CHARLIE applied", where, text)
			}
		}
	})
}
