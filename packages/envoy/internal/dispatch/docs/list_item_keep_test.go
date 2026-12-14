package docs

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// keptLine is what the room logs for each reconnect frame whose deletion of a list item it kept
// back (the keep rule).
const keptLine = "dispatch: keep a list item a reconnecting page deleted"

// requireKeptLine fails unless logs hold one keep line that says whether the room had caught up
// before it judged the frame, and no word of the document.
func requireKeptLine(t *testing.T, logs *storetest.LockedLog, caughtUp bool) {
	t.Helper()
	lines := logs.Lines(keptLine)
	if strings.Count(lines, "\n") != 1 {
		t.Fatalf("the room logged %q for the kept frame, want one line", lines)
	}
	if want := "caught_up=" + map[bool]string{true: "true", false: "false"}[caughtUp]; !strings.Contains(lines, want) {
		t.Fatalf("the keep line %q does not say %s", lines, want)
	}
	for _, word := range []string{"Outside", "ALPHA", "BRAVO", "CHARLIE", "DELTA", "ECHO", "FOXTROT"} {
		if strings.Contains(lines, word) {
			t.Fatalf("the keep line %q holds the document's word %s", lines, word)
		}
	}
}

// offlineCleanup is a page's copy of base, made as client, that deleted the first item's child at
// own while offline, took in other, another page's deletion of another of its children, and then
// deleted the item, as y-prosemirror deletes an item it cannot build once it holds both.
func offlineCleanup(t *testing.T, base []byte, client crdt.ClientID, own int, other []byte) *crdt.Doc {
	t.Helper()
	doc := copyPageDocument(t, base, client)
	item := listItemOf(t, doc.GetXmlFragment(fragmentName), 0)
	docspeer.Transact(doc, func(tx *crdt.Transaction) { item.Delete(tx, own, 1) })
	if err := decodeStoredState(doc, other); err != nil {
		t.Fatal(err)
	}
	list := firstListOf(t, doc.GetXmlFragment(fragmentName))
	docspeer.Transact(doc, func(tx *crdt.Transaction) { list.Delete(tx, 0, 1) })
	return doc
}

// reconnectStep2 is the SyncStep2 a reconnecting page holding offline sends live's room: what the
// page holds that the room lacks, with every deletion the page holds.
func reconnectStep2(offline, live *crdt.Doc) []byte {
	return encodeSyncStep2Update(crdt.EncodeStateAsUpdateV1(offline, live.StateVector()))
}

// A page that deleted an item's first paragraph offline, while another page deleted its second,
// sends its deletion alone in its reconnect's SyncStep2, as a provider answering the room's
// SyncStep1 does: the room repairs the item, and the cleanup the page makes once it holds both
// deletions, a live update, is dropped by the record's guard after the room answers it.
func TestAnOfflinePagesDeletionThatMergesIsRepairedAndItsCleanupGuarded(t *testing.T) {
	t.Parallel()
	r := openRepairRoom(t, repairSeed("[x] "))
	second := itemChildDeletion(t, r.base, 902, 1)
	sendAnswered(t, r.b, second)
	waitForLandedAppends(t, r.s, r.room)
	offline := copyPageDocument(t, r.base, 930)
	item := listItemOf(t, offline.GetXmlFragment(fragmentName), 0)
	first := docspeer.Transact(offline, func(tx *crdt.Transaction) { item.Delete(tx, 0, 1) })
	page := r.page(t)
	answered := len(page.statuses)
	page.sendSync(reconnectStep2(offline, r.s.srv.GetDoc(r.room)))
	page.readUntil("the answer to the reconnect's SyncStep2", func() bool { return len(page.statuses) > answered })
	requirePageStillOpen(t, page)
	waitForLandedAppends(t, r.s, r.room)
	requireRepairedItem(t, "the room after the reconnect", roomCopy(t, r.s, r.room), true, 1)
	sendGuarded(t, page, ygsync.EncodeUpdate(itemDeletion(t, mergedWithout(t, r.base, first, second), 931)))
	waitForLandedAppends(t, r.s, r.room)
	requireRepairedItem(t, "the room after the cleanup", roomCopy(t, r.s, r.room), true, 1)
	requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), true, 1)
}

// A reconnect's SyncStep2 that carries a page's own deletion of an item's paragraph together with
// its cleanup of the item, made once it held another page's deletion of the item's other
// paragraph, keeps the item: both deletions of the item's paragraphs apply, the room repairs the
// item in the same apply, and the page is answered and then gets the schema close.
func TestAReconnectCarryingADeletionAndItsCleanupKeepsTheItem(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	r := openRepairRoomTo(t, repairSeed("[x] "), logger)
	second := itemChildDeletion(t, r.base, 902, 1)
	sendAnswered(t, r.b, second)
	waitForLandedAppends(t, r.s, r.room)
	offline := offlineCleanup(t, r.base, 932, 0, second)
	sendGuarded(t, r.page(t), reconnectStep2(offline, r.s.srv.GetDoc(r.room)))
	waitForLandedAppends(t, r.s, r.room)
	requireRepairedItem(t, "the room", roomCopy(t, r.s, r.room), true, 1)
	requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), true, 1)
	readUntilRepaired(t, r.a, "another page", true, 1)
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 1 {
		t.Fatalf("the store records %d repairs, want the one the kept frame's apply made", len(records))
	}
	requireKeptLine(t, logs, true)
}

// A reconnect's SyncStep2 that deletes a repaired item with the repair's paragraph, the item's
// one paragraph left, keeps the item as for an item never repaired: the record's paragraphs are
// all deleted by that frame, and the room repairs the item again.
func TestAReconnectDeletingARepairedItemWithItsRepairParagraphKeepsTheItem(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	r := openRepairRoomTo(t, repairSeed(""), logger)
	r.merge(t, nil)
	pageBarrier(t, r.a)
	offline := copyPageDocument(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 933)
	list := firstListOf(t, offline.GetXmlFragment(fragmentName))
	docspeer.Transact(offline, func(tx *crdt.Transaction) { list.Delete(tx, 0, 1) })
	sendGuarded(t, r.page(t), reconnectStep2(offline, r.s.srv.GetDoc(r.room)))
	waitForLandedAppends(t, r.s, r.room)
	requireRepairedItem(t, "the room", roomCopy(t, r.s, r.room), nil, 1)
	requireRepairedItem(t, "the stored document", storedCopy(t, r.s, r.room), nil, 1)
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 2 {
		t.Fatalf("the store records %d repairs, want the first and the one the kept frame's apply made", len(records))
	}
	requireKeptLine(t, logs, true)
}

// A reconnect's SyncStep2 that the room cannot judge caught up - the other process holds the other
// deletion unstored and does not answer the room's flush within the wait - keeps the item all the
// same, whichever of the item's two paragraphs the page deleted itself: both of the item's
// paragraphs stay deleted, the room repairs the item, and the page is answered and then closed.
func TestAReconnectTheRoomCannotCatchUpForKeepsTheItemAndBothDeletions(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name       string
		own, other int
	}{{"the page deleted ALPHA", 0, 1}, {"the page deleted BRAVO", 1, 0}} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			logs, logger := testLogger(slog.LevelInfo)
			pair := newSeededProcessPairTo(t, repairSeed(""), logger)
			// Each process's listener makes it a member, so A's flush asks B, whose held append
			// leaves the flush unanswered.
			pair.runRoomSync(t)
			room := pair.artifactID
			pageA := dialWritableStatusFramePage(t, pair.serverA.URL, room)
			pageA.handshake()
			pageB := dialWritableStatusFramePage(t, pair.serverB.URL, room)
			pageB.handshake()
			base := crdt.EncodeStateAsUpdateV1(pair.taskA.srv.GetDoc(room), nil)
			other := itemChildDeletion(t, base, 902, order.other)
			pair.gateB.hold()
			defer pair.gateB.release()
			pageB.sendSync(ygsync.EncodeUpdate(other))
			testwait.Until(t, "B's room to take the other deletion", func() (int, bool) {
				children := roomItemChildren(t, pair.taskB, room)
				return children, children == 2
			})
			pair.taskA.roomQueries.wait = time.Millisecond
			offline := offlineCleanup(t, base, 935, order.own, other)
			answered := len(pageA.statuses)
			pageA.sendSync(reconnectStep2(offline, pair.taskA.srv.GetDoc(room)))
			testwait.Until(t, "A's room to apply the reconnect's frame", func() (int, bool) {
				children := roomItemChildren(t, pair.taskA, room)
				return children, children == 2
			})
			// B's held flush keeps the document's lock A's store waits for.
			pair.gateB.release()
			requireAnsweredThenClosed(t, pageA, answered)
			waitForLandedAppends(t, pair.taskA, room)
			requireRepairedItem(t, "A's room", roomCopy(t, pair.taskA, room), nil, 1)
			requireRepairedItem(t, "the stored document", storedCopy(t, pair.taskA, room), nil, 1)
			requireKeptLine(t, logs, false)
		})
	}
}

// A page's deliberate deletion of a whole item in a live Update frame applies, even of an item
// another page had deleted a paragraph of: the keep rule judges a reconnect's SyncStep2 alone.
func TestADeliberateDeletionOfAWholeItemInALiveUpdateApplies(t *testing.T) {
	t.Parallel()
	logs, logger := testLogger(slog.LevelInfo)
	r := openRepairRoomTo(t, repairSeed(""), logger)
	sendAnswered(t, r.b, itemChildDeletion(t, r.base, 902, 1))
	pageBarrier(t, r.a)
	sendAnswered(t, r.a, itemDeletion(t, crdt.EncodeStateAsUpdateV1(r.a.doc, nil), 934))
	requirePageStillOpen(t, r.a)
	waitForLandedAppends(t, r.s, r.room)
	for where, doc := range map[string]*crdt.Doc{"room": roomCopy(t, r.s, r.room), "stored document": storedCopy(t, r.s, r.room)} {
		if text := firstItemText(t, doc); text != "ECHO FOXTROT" {
			t.Fatalf("the %s's first item reads %q, want the item deleted", where, text)
		}
	}
	if records := storedRepairRecords(t, r.s.store, r.room); len(records) != 0 {
		t.Fatalf("a deliberate deletion recorded repairs %v", records)
	}
	if lines := logs.Lines(keptLine); lines != "" {
		t.Fatalf("the room kept a live frame's deletion: %s", lines)
	}
}
