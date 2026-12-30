package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func (w *coreCase) ends(forGood bool) {
	w.t.Helper()
	w.c.stops()
	if forGood {
		w.c.list.end(w.now.Add(10 * time.Second))
	}
	w.pump()
}

func TestMailCore_EN4_AReceiptThatWaitsGoesAfterOnePage(t *testing.T) {
	t.Parallel()
	for _, forGood := range []bool{false, true} {
		t.Run(fmt.Sprint("for good ", forGood), func(t *testing.T) {
			w := signedCore(t)
			w.hears(2)
			w.page(pageOf(2, 1, 2))
			w.handles(nameOf(1))
			w.reconnects("ours")
			given, receipts := len(w.given), len(w.receipts)
			w.ends(forGood)
			if w.read == nil || len(w.receipts) != receipts || !w.c.isBusy() {
				t.Fatalf("the read %+v is out, %d receipts have gone and the core is busy %t, want the page first", w.read, len(w.receipts), w.c.isBusy())
			}
			p := pageOf(4, 1, 2, 3, 4)
			p.More = true
			w.page(p)
			if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me] != spotOf(1) {
				t.Fatalf("the receipts are %+v, want one more for copy 1", w.receipts)
			}
			if len(w.given) != given || w.read != nil {
				t.Fatalf("the host has got %d items and the read %+v goes, want no more of either", len(w.given), w.read)
			}
			w.handles(nameOf(2))
			w.confirmReceipt()
			w.confirmReceipt()
			if got := w.receipts[len(w.receipts)-1].Places[me]; got != spotOf(2) || w.c.isBusy() {
				t.Fatalf("the last receipt names %+v and the core is busy %t, want copy 2 and nothing left", got, w.c.isBusy())
			}
		})
	}
}

func TestMailCore_EN5_NoCopyStartsOnceTheSessionStops(t *testing.T) {
	t.Parallel()
	for _, forGood := range []bool{false, true} {
		t.Run(fmt.Sprint("for good ", forGood), func(t *testing.T) {
			w := signedCore(t)
			w.hears(4)
			w.page(pageOf(4, 1, 2, 3, 4))
			w.hasGiven(nameOf(1), nameOf(2))
			w.ends(forGood)
			w.handles(nameOf(1))
			w.handles(nameOf(2))
			l := liveCopy{seenCopy: seenCopy{spotOf(5), nameOf(5)}, store: storeOne, before: 4, list: w.c.box.first}
			whole := copyOf(5)
			whole.Kind = native.SessionMailCopyKindMessage
			w.c.live(l, whole, w.now)
			w.passes(time.Minute)
			w.hasGiven(nameOf(1), nameOf(2))
			if !w.c.isBusy() {
				t.Fatal("nothing is left to do, and the receipt for copy 1 has no answer")
			}
			w.confirmReceipt()
			if got := w.receipts[len(w.receipts)-1].Places[me]; got != spotOf(2) || w.c.isBusy() {
				t.Fatalf("the last receipt names %+v and the core is busy %t, want copy 2 and nothing left", got, w.c.isBusy())
			}
		})
	}
}

func TestMailCore_EN4_WithoutASignInNoPageIsWaitedFor(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.handles(nameOf(1))
	w.reconnects("other")
	w.ends(true)
	w.answer(coreList(native.SessionListStatusStored, 130))
	if w.read != nil || w.c.isBusy() {
		t.Fatalf("the read %+v goes and the core is busy %t, want neither, since no list may go for the new rights", w.read, w.c.isBusy())
	}
}

func TestMailCore_EN4_AfterNoListTheEndWaitsForNoReceipt(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.handles(nameOf(1))
	w.reconnects("ours")
	w.ends(true)
	if w.read == nil || !w.c.isBusy() {
		t.Fatalf("the read %+v is out and the core is busy %t, want the page before the receipt", w.read, w.c.isBusy())
	}
	w.mailSaysNoList()
	if w.c.isBusy() {
		t.Fatal("the end waits for a receipt that cannot go: no page comes without a sign-in, and none follows")
	}
}

func TestMailCore_HB8_WhatCameLiveAndWhatByAPage(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	arrives := func(seq uint64) {
		l := liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: storeOne, before: seq - 1, list: w.c.box.first}
		whole := copyOf(seq)
		whole.Kind = native.SessionMailCopyKindMessage
		w.c.live(l, whole, w.now)
		w.pump()
		w.handles(nameOf(seq))
	}
	w.hears(1)
	p := pageOf(1, 1)
	p.More = true
	w.page(p)
	w.handles(nameOf(1))
	w.page(pageOf(2, 2))
	w.handles(nameOf(2))
	arrives(3)
	arrives(4)
	arrives(5)
	b := w.c.box
	if b.came != [2]uint64{2, 3} {
		t.Fatalf("%d copies are counted from a page and %d live, want 2 and 3", b.came[0], b.came[1])
	}
	want := readCounts{readFirst: 1, readHigher: 1, readMore: 1}
	if b.readsGone != want {
		t.Fatalf("the reads are counted as %v, want %v", b.readsGone, want)
	}
}

func TestMailCore_RC8_TheLastHandledCopyOfTheFirstPageAlone(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.answer(coreList(native.SessionListStatusStored, 100))
	handled := &native.SessionHandled{LogID: logOne, LogSeq: 700, MessageID: nameOf(7)}
	p := pageOf(6, 6)
	p.HostHandled = handled
	number := w.read.number
	w.read = nil
	if err := w.c.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
		t.Fatal(err)
	}
	if due := w.c.next(w.now); due.lastHandled == nil || *due.lastHandled != *handled {
		t.Fatalf("after the first page %+v is due, want the word of the last handled copy", due)
	}
	w.reconnects("ours")
	number = w.read.number
	if err := w.c.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
		t.Fatal(err)
	}
	if due := w.c.next(w.now); due.lastHandled != nil {
		t.Fatalf("on the next connection %+v is told once more", due.lastHandled)
	}
}

func TestMailCore_EN6_AReceiptAndARefusalGoWhileNoListStands(t *testing.T) {
	t.Parallel()
	for _, forGood := range []bool{false, true} {
		w := signedCore(t)
		w.hears(2)
		w.page(pageOf(2, 1, 2))
		w.hasGiven(nameOf(1), nameOf(2))
		w.c.list.beats(followBeat{list: listNumber{listAt(100).LogID, 0}, answers: w.c.list.answers}, w.now)
		w.pump()
		w.recovers()
		receipts := len(w.receipts)
		w.handles(nameOf(1))
		at := slices.IndexFunc(w.c.box.items, func(i *boxItem) bool { return i.key == nameOf(2) })
		w.c.said(nameOf(2), w.c.box.items[at].given, boxNever, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}}, w.now)
		due := w.c.next(w.now)
		if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me] != spotOf(1) || len(due.box.refusals) != 1 || due.box.refusals[0].Seq != 2 {
			t.Fatalf("while no list stands the receipts %+v and the refusals %+v go, want one receipt for copy 1 and the refusal of copy 2", w.receipts[receipts:], due.box.refusals)
		}
		if !forGood {
			continue
		}
		w.c.stops()
		w.c.list.held = true
		w.c.list.end(w.now.Add(20 * time.Second))
		w.pump()
		w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
		if !w.c.isBusy() {
			t.Fatal("the end waits neither for the receipt nor for the refusal")
		}
		w.confirmReceipt()
		if !w.c.isBusy() {
			t.Fatal("the end does not wait for the refusal")
		}
		w.c.box.refusalAnswered(nameOf(2), w.c.box.refusals[nameOf(2)].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
		w.pump()
		if w.c.isBusy() {
			w.confirmReceipt()
		}
		if w.c.isBusy() || w.list != nil {
			t.Fatalf("both have their answers, the end waits %t and %+v has gone before it may", w.c.isBusy(), w.list)
		}
		w.c.list.letsEnd(w.now, time.Second)
		w.pump()
		if w.list == nil || w.list.End == "" {
			t.Fatalf("after both answers %+v goes, want the end of the list", w.list)
		}
	}
}

func TestMailCore_EN6_OnAConnectionWithoutAPageTheEndWaitsForNoReceipt(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.c.disconnect()
	w.handles(nameOf(1))
	receipts := len(w.receipts)
	w.connects("ours")
	w.c.list.beats(followBeat{list: listNumber{listAt(100).LogID, 0}, answers: w.c.list.answers}, w.now)
	w.pump()
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	w.c.stops()
	w.c.list.end(w.now.Add(20 * time.Second))
	w.pump()
	if w.c.isBusy() || len(w.receipts) != receipts {
		t.Fatalf("the end waits %t and %d receipts go, want neither: no page has come, and none will", w.c.isBusy(), len(w.receipts)-receipts)
	}
}

func TestMailCore_RC8_OnlyAPageThatCountsBringsTheLastHandledMessage(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	w.c.box.beats(boxBeat{store: storeTwo, at: w.now}, w.now)
	for _, store := range []string{storeOne, storeTwo} {
		p := pageOf(1)
		p.MailboxID = store
		p.HostHandled = &native.SessionHandled{LogID: logOne, LogSeq: 1, MessageID: "in " + store}
		if err := w.c.paged(w.c.box.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
			t.Fatal(err)
		}
		due := w.c.next(w.now)
		if told := due.lastHandled != nil; told != (store == storeTwo) {
			t.Fatalf("after the page of mailbox %s the last handled message is %+v, want only that of the present mailbox", store, due.lastHandled)
		}
	}
}
