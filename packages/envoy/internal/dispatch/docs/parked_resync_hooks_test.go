//go:build testhooks

package docs

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAGuardedInsertLaterRefusedGetsTheRefusalAndNoOne(t *testing.T) {
	t.Parallel()
	s, room, a, b, f, _ := openGuardedPageRoom(t, true)
	refused := make(chan error, 1)
	s.afterGuardedRefusal = func(_ string, _ []crdt.ID, err error) { refused <- err }
	a.sendOwnEdit(f.update)
	a.awaitAnsweredZero(1, "U, whose predecessor the room lacks")
	b.sendSync(ygsync.EncodeUpdate(f.predecessor))
	b.readUntil("P's answer", func() bool { return len(b.statuses) == 2 })
	if b.statuses[1] != 1 {
		t.Fatalf("P was answered %v, want 1", b.statuses)
	}
	if err := testwait.Receive(t, "the landing's durable refusal of U", refused); err != nil {
		t.Fatal(err)
	}
	if !a.readUntilEndWithin(resyncWait) {
		t.Fatalf("the page's socket was still open %s after the refusal (statuses %v, SyncStep1 after %v answers)", resyncWait, a.statuses, a.step1At)
	}
	requireRefusedUpdateClose(t, a, 1)
	requireRefusalMessage(t, a, f.client, f.clock)
	if slices.Contains(a.statuses[1:], 1) {
		t.Fatalf("the page was answered 1 after its handshake (statuses %v): it deletes a row of U, which Postgres never holds", a.statuses)
	}
	waitForLandedAppends(t, s, room)
	for _, row := range storedRows(t, s.store, room) {
		requireGuardedClient(t, row.update, f.client, f.clock, false)
	}
	requirePageStillOpen(t, b)
}

// A sum that is too high for a text beyond ASCII decides what waiting deletions may cost, so an
// honest page's can be given up too.
func TestWaitingDeletionsPastTheBoundComeAgainOnceTheirTextIsThere(t *testing.T) {
	t.Parallel()
	const textBytes, deletions = 900_000, 700
	for _, c := range []struct {
		name, character string
		status          uint64
	}{
		{"of characters", "é", 1},
		{"inside surrogate pairs", "\U0001F600", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, room, a, b, _, logs := openGuardedPageRoom(t, false)
			inserted := docspeer.Transact(a.doc, typeParagraph(a.doc, strings.Repeat(c.character, textBytes/len(c.character))))
			run := a.doc.GetXmlFragment(fragmentName).Children()[0].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
			deletion := docspeer.Transact(a.doc, func(txn *crdt.Transaction) {
				for at := deletions - 1; at >= 0; at-- {
					run.Delete(txn, 2*at+1, 1)
				}
			})
			a.sendSync(ygsync.EncodeUpdate(deletion))
			a.awaitAnsweredZero(1, "the deletions in a text the room lacks")
			b.sendSync(ygsync.EncodeUpdate(unknownDeleteRanges(1)))
			b.awaitAnsweredZero(1, "a deletion that waits for good")

			b.sendOwnEdit(inserted)
			b.readUntil("the text's answer", func() bool { return len(b.statuses) == 3 })
			if b.statuses[2] != 1 {
				t.Fatalf("the text was answered %v, want 1", b.statuses)
			}
			if !a.readUntilWithin(resyncWait, func() bool { return len(a.statuses) > 2 }) {
				t.Fatalf("the page sent nothing again (SyncStep1 after %v answers, socket end %v)", a.step1At, a.ended)
			}
			if !strings.Contains(logs.String(), "gave up deletions that waited") || !strings.Contains(logs.String(), "ranges=700") {
				t.Fatalf("the room gave up no deletion, so nothing here is tested: %s", logs.String())
			}

			b.sendOwnEdit(docspeer.Transact(b.doc, typeParagraph(b.doc, "Later.")))
			updates := a.updates
			a.readUntil("the later edit", func() bool { return a.updates > updates })
			if !slices.Equal(a.statuses, []uint64{1, 0, c.status}) || len(a.step1At) != 2 {
				t.Fatalf("the page read the SyncStatus flags %v and the room's SyncStep1 after %v answers, want [1 0 %d] and one after the handshake's", a.statuses, a.step1At, c.status)
			}
			page := a
			if c.status == 0 {
				page = b
			}
			if got, want := markdownIn(s.srv.GetDoc(room)), markdownIn(page.doc); got != want || got == "" {
				t.Fatalf("the room holds %d bytes and the page %d, or they differ", len(got), len(want))
			}
			if got, want := replayedMarkdown(t, s.store, room), docMarkdown(s.srv.GetDoc(room)); got != want || got == "" {
				t.Fatalf("the stored document holds %d bytes and the room %d, or they differ", len(got), len(want))
			}
		})
	}
}

// The room offers everything that is ready in one attempt, so without the messages' names one page's
// cuts would refuse another page's edit.
func TestALandingThatCutsPastTheBoundRefusesItsOwnPageAlone(t *testing.T) {
	t.Parallel()
	const pairs, cuts = 225_000, 310
	database := storetest.Open(t)
	room := createDocument(t, database, "Earlier.")
	appendUpdates(t, NewPgVersioned(database), room, makeGuardedHistory(t, false).base)
	service := newTestServiceOn(t, database)
	service.settle = time.Hour
	server := newTestServer(t, service)
	pages := make([]*statusFramePage, 3)
	for i := range pages {
		pages[i] = dialWritableStatusFramePage(t, server.URL, room)
		pages[i].handshake()
	}
	cutter, other, late := pages[0], pages[1], pages[2]
	held := docspeer.Transact(late.doc, typeParagraph(late.doc, strings.Repeat("\U0001F600", pairs)))
	late.sendOwnEdit(held)
	late.readUntil("the held text's answer", func() bool { return len(late.statuses) == 2 })
	missing := docspeer.Transact(late.doc, typeParagraph(late.doc, "Late."))
	texts := func(page *statusFramePage) (missingText, heldText *crdt.YXmlText) {
		page.readUntil("the held text", func() bool { return page.doc.StateVector()[late.doc.ClientID()] > 0 })
		if err := crdt.ApplyUpdateV1(page.doc, missing, nil); err != nil {
			t.Fatal(err)
		}
		blocks := page.doc.GetXmlFragment(fragmentName).Children()
		textOf := func(index int) *crdt.YXmlText {
			return blocks[index].(*crdt.YXmlElement).Children()[0].(*crdt.YXmlText)
		}
		return textOf(0), textOf(1)
	}
	missingText, heldText := texts(cutter)
	cutter.sendSync(ygsync.EncodeUpdate(docspeer.Transact(cutter.doc, func(txn *crdt.Transaction) {
		missingText.Insert(txn, 0, "Cutter. ", nil)
		for at := range cuts {
			heldText.Insert(txn, 3*at+1, "x", nil)
		}
	})))
	cutter.awaitAnsweredZero(1, "the edit that cuts")
	missingText, _ = texts(other)
	other.sendSync(ygsync.EncodeUpdate(docspeer.Transact(other.doc, func(txn *crdt.Transaction) {
		missingText.Insert(txn, 0, "Other. ", nil)
	})))
	other.awaitAnsweredZero(1, "the edit beside it")

	late.sendSync(ygsync.EncodeUpdate(missing))

	other.requireResyncedTo1(1, "the missing paragraph's arrival")
	if !cutter.readUntilEndWithin(resyncWait) {
		t.Fatalf("the page whose edit cuts too much was not refused (statuses %v)", cutter.statuses)
	}
	requireRefusedUpdateClose(t, cutter, 1)
	requireRefusalMessage(t, cutter, cutter.doc.ClientID(), 0)
	live := service.srv.GetDoc(room)
	if got, want := markdownIn(live), markdownIn(other.doc); got != want || !strings.Contains(got, "Other. Late.") || strings.Contains(got, "Cutter.") {
		t.Fatalf("the room holds %d bytes and the other page %d, want the same with that page's edit alone", len(got), len(want))
	}
	if pending := live.PendingStats(); pending.Guarded != 0 {
		t.Fatalf("the refused edit still waits: %+v", pending)
	}
}
