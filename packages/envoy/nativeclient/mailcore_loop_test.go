package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (w *coreCase) ends(forGood bool) {
	w.t.Helper()
	if forGood {
		w.c.ends(w.now.Add(10*time.Second), endPauseMost)
	} else {
		w.c.stops()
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
			w.passes(5 * time.Second)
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

func TestMailCore_EN4_ASignInForAnotherLogHoldsNoPageOfTheEnd(t *testing.T) {
	t.Parallel()
	list := func(status string) *native.SessionListResult {
		r := coreList(status, 5)
		r.List.LogID = logTwo
		return &r
	}
	for name, answer := range map[string]*native.SessionListResult{
		"stored":  list(native.SessionListStatusStored),
		"changed": list(native.SessionListStatusChanged),
		"lost":    nil,
		"no list": {Status: native.SessionListStatusNoList},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			w.hears(1)
			w.page(pageOf(1, 1))
			w.c.disconnect()
			w.handles(nameOf(1))
			w.connects("ours")
			w.c.beats(followBeat{list: listNumber{logTwo, 4}, answers: w.c.list.answers, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
			w.pump()
			if w.list == nil || !w.list.Start {
				t.Fatalf("the list %+v goes, want a sign-in for the other log", w.list)
			}
			receipts := len(w.receipts)
			w.page(pageOf(1, 1))
			if len(w.receipts) != receipts || w.read != nil {
				t.Fatalf("%d receipts and the read %+v go before the end, want the page dropped for the sign-in", len(w.receipts)-receipts, w.read)
			}
			until := w.now.Add(10 * time.Second)
			w.ends(true)
			if answer != nil {
				w.answer(*answer)
			}
			if name == "no list" {
				if w.c.isBusy() || len(w.receipts) != receipts || w.list == nil || w.list.End == "" {
					t.Fatalf("the core is busy %t, %d receipts and %+v go, want the end at once", w.c.isBusy(), len(w.receipts)-receipts, w.list)
				}
				return
			}
			if w.read == nil {
				t.Fatal("no read goes for the page that was dropped, and the receipt for copy 1 waits for it")
			}
			w.page(pageOf(1, 1))
			if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me].Seq != 1 {
				t.Fatalf("after the page the receipts %+v go, want one for copy 1", w.receipts[receipts:])
			}
			w.confirmReceipt()
			for w.now.Before(until) && (w.list == nil || w.list.End == "") {
				w.passes(time.Second)
			}
			if w.list == nil || w.list.End == "" || answer != nil && !w.now.Before(until) {
				t.Fatalf("%+v goes after %s, want the end of the list within its bound", w.list, w.now.Sub(until.Add(-10*time.Second)))
			}
		})
	}
}

func TestMailCore_EN4_TheEndWaitsForNoListWhileTheHostIsAskedForItsTopics(t *testing.T) {
	t.Parallel()
	saved := coreSaved(90)
	saved.wasAsked = true
	w := newCoreCase(t, saved)
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	w.hears(2)
	first := pageOf(1, 1)
	first.More = true
	w.page(first)
	w.c.disconnect()
	w.handles(nameOf(1))
	w.connects("ours")
	w.c.beats(followBeat{list: listNumber{logTwo, 4}, answers: w.c.list.answers, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 2}, w.now)
	w.pump()
	w.page(first)
	restored := coreList(native.SessionListStatusChanged, 5)
	restored.List.LogID = logTwo
	w.answer(restored)
	if !w.c.list.asksHost || w.list != nil || len(w.receipts) != 0 {
		t.Fatalf("the host is asked %t, the list %+v and %d receipts go, want only the question to the host", w.c.list.asksHost, w.list, len(w.receipts))
	}
	w.ends(true)
	if w.read == nil || w.list != nil {
		t.Fatalf("the read %+v and the list %+v go, want the page that the receipt for copy 1 waits for", w.read, w.list)
	}
	w.page(first)
	if len(w.receipts) != 1 || w.receipts[0].Places[me].Seq != 1 {
		t.Fatalf("after the page the receipts %+v go, want one for copy 1", w.receipts)
	}
	w.confirmReceipt()
	if w.list == nil || w.list.End == "" {
		t.Fatalf("with the receipt answered %+v goes, want the end of the list at once", w.list)
	}
}

func TestMailCore_EN4_OnlyAStoredListUnderNewRightsBringsTheReceiptOfTheEnd(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]*native.SessionListResult{
		"stored":  {Status: native.SessionListStatusStored},
		"changed": {Status: native.SessionListStatusChanged},
		"no list": {Status: native.SessionListStatusNoList},
		"lost":    nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			w.hears(1)
			w.page(pageOf(1, 1))
			w.handles(nameOf(1))
			w.reconnects("other")
			receipts, until := len(w.receipts), w.now.Add(10*time.Second)
			w.ends(true)
			if answer != nil && answer.Status != native.SessionListStatusNoList {
				*answer = coreList(answer.Status, 130)
				answer.ContextID = "other"
			}
			if answer != nil {
				w.answer(*answer)
			}
			if name == "stored" {
				if w.read == nil {
					t.Fatal("no read goes, and the receipt for copy 1 waits for the first page")
				}
				w.page(pageOf(1, 1))
				if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me].Seq != 1 {
					t.Fatalf("after the page the receipts %+v go, want one for copy 1", w.receipts[receipts:])
				}
				w.confirmReceipt()
				receipts++
			}
			for answer == nil && w.now.Before(until) {
				w.passes(time.Second)
			}
			if w.c.isBusy() || w.read != nil || len(w.receipts) != receipts {
				t.Fatalf("the core is busy %t, the read %+v and the receipts %+v go, want the end without them", w.c.isBusy(), w.read, w.receipts[receipts:])
			}
		})
	}
}

func TestMailCore_EN4_AnotherLogBringsNoPageOfTheEndUnderNewRights(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.handles(nameOf(1))
	w.reconnects("other")
	receipts := len(w.receipts)
	changed := func(seq uint64) native.SessionListResult {
		r := coreList(native.SessionListStatusChanged, seq)
		r.List.LogID, r.ContextID = logTwo, "other"
		return r
	}
	w.answer(changed(5))
	w.persist()
	if w.list == nil || !w.list.Start || w.list.Base.LogID != logTwo {
		t.Fatalf("the list %+v goes, want a sign-in for the other log", w.list)
	}
	w.ends(true)
	w.answer(changed(6))
	if w.c.isBusy() || w.read != nil || len(w.receipts) != receipts {
		t.Fatalf("the core is busy %t, the read %+v and the receipts %+v go, want none: no list has signed the session in under the new rights", w.c.isBusy(), w.read, w.receipts[receipts:])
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
	w.answer(coreList(native.SessionListStatusChanged, 130))
	if w.read != nil || w.c.isBusy() {
		t.Fatalf("the read %+v goes and the core is busy %t, want neither, since no list may go for the new rights", w.read, w.c.isBusy())
	}
}

func TestMailCore_EN4_WithoutASignInNoFurtherPageIsWaitedFor(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(2)
	w.page(pageOf(2, 1, 2))
	w.handles(nameOf(1))
	at := slices.IndexFunc(w.given, func(i boxItem) bool { return i.key == nameOf(2) })
	w.c.said(nameOf(2), w.given[at].given, boxNever, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}}, w.now)
	w.reconnects("ours")
	p := pageOf(1, 1)
	p.More = true
	w.page(p)
	w.confirmReceipt()
	w.c.ends(w.now.Add(20*time.Second), endPauseMost)
	w.pump()
	if !w.c.isBusy() {
		t.Fatal("the end does not wait for the page with the refused message")
	}
	w.mailSaysNoList()
	if w.c.isBusy() {
		t.Fatal("the end waits for a page that cannot come: no sign-in follows")
	}
}

func TestMailCore_FO5_AGapThatAStopLeavesInTheRowHoldsTheMark(t *testing.T) {
	t.Parallel()
	for _, breaks := range []bool{false, true} {
		t.Run(fmt.Sprintf("the connection breaks %t", breaks), func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.recovers()
			w.answer(coreList(native.SessionListStatusStored, 100))
			w.persist()
			one, two := caseGap(1), caseGap(2)
			p := pageOf(0)
			p.Gaps = []native.SessionMailPageGap{one, two}
			number := w.read.number
			w.read = nil
			if err := w.c.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(number), Result: &p}, w.now); err != nil {
				t.Fatal(err)
			}
			first := w.c.next(w.now).box.gives
			w.c.stops()
			if len(first) != 1 || first[0].key != gapKey(one.GapID) {
				t.Fatalf("the host is given %+v, want the first gap", first)
			}
			w.c.box.gave(first[0].key, first[0].given, false, w.now)
			w.c.said(first[0].key, first[0].given, boxHandled, native.SessionRefuseReason{}, w.now)
			w.pump()
			if breaks {
				w.reconnects("ours")
				if w.read != nil {
					p.Gaps = []native.SessionMailPageGap{two}
					w.page(p)
				}
			}
			w.passes(time.Second)
			if len(w.given) != 0 {
				t.Fatalf("after the stop the host is given %+v, want nothing", w.given)
			}
			if w.save != nil && w.save.listAskIsOver {
				t.Fatal("the recovery is saved as over, and the host has not been given the second gap")
			}
		})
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
		w.c.ends(w.now.Add(20*time.Second), endPauseMost)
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
		if w.c.isBusy() {
			t.Fatal("both have their answers, and the end still waits")
		}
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
	w.c.ends(w.now.Add(20*time.Second), endPauseMost)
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

func TestMailCore_EN4_AHeartbeatAfterTheEndStopsNoWaiting(t *testing.T) {
	t.Parallel()
	for _, wantsNames := range []bool{false, true} {
		t.Run(fmt.Sprintf("the names are wanted %t", wantsNames), func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			w.hears(1)
			w.page(pageOf(1, 1))
			w.handles(nameOf(1))
			w.reconnects("ours")
			w.c.ends(w.now.Add(20*time.Second), endPauseMost)
			w.pump()
			at := listAt(100)
			w.c.beats(followBeat{list: listNumber{at.LogID, at.ListSeq}, write: at.Write, answers: w.c.list.answers, names: wantsNames, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
			w.pump()
			if !w.c.isBusy() {
				t.Fatal("the core is not busy, and the receipt for copy 1 has not gone")
			}
			reads := len(w.reads)
			w.passes(5 * time.Second)
			if len(w.reads) != reads+1 {
				t.Fatalf("%d reads have gone since, want one repeat of the page that is lost", len(w.reads)-reads)
			}
		})
	}
}

func TestMailCore_EN4_NothingOfTheMailboxGoesAfterTheEnd(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.handles(nameOf(1))
	w.c.ends(w.now.Add(4*time.Second), time.Second)
	w.pump()
	w.passes(4 * time.Second)
	lists, receipts, reads := len(w.lists), len(w.receipts), len(w.reads)
	for range 6 {
		w.passes(time.Second)
	}
	if len(w.lists) != lists+6 || len(w.receipts) != receipts || len(w.reads) != reads {
		t.Fatalf("after the end %d lists, %d receipts and %d reads go, want the end six times more and nothing else", len(w.lists)-lists, len(w.receipts)-receipts, len(w.reads)-reads)
	}
}

func TestMailCore_EN4_ASignInThatIsStoredAfterTheEndLetsTheReceiptGo(t *testing.T) {
	t.Parallel()
	for name, signsIn := range map[string]func(w *coreCase){
		"for the names": func(w *coreCase) {
			w.reconnects("ours")
			at := listAt(100)
			w.c.beats(followBeat{list: listNumber{at.LogID, at.ListSeq}, write: at.Write, answers: w.c.list.answers, names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
			w.passes(5 * time.Second)
			if w.list == nil || !w.list.Start {
				w.t.Fatalf("the list %+v goes, want a sign-in for the names", w.list)
			}
		},
		"under new rights": func(w *coreCase) { w.reconnects("other") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			w.hears(1)
			w.page(pageOf(1, 1))
			w.handles(nameOf(1))
			receipts := len(w.receipts)
			signsIn(w)
			if w.list == nil {
				t.Fatal("no list goes")
			}
			w.ends(true)
			w.answer(coreList(native.SessionListStatusStored, 130))
			w.passes(5 * time.Second)
			if w.read == nil || !w.c.isBusy() {
				t.Fatalf("the read %+v goes and the core is busy %t, want a page for the receipt that waits", w.read, w.c.isBusy())
			}
			w.page(pageOf(1, 1))
			if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me] != spotOf(1) {
				t.Fatalf("the receipts are %+v, want one more for copy 1", w.receipts)
			}
			w.confirmReceipt()
			if w.c.isBusy() {
				t.Fatal("the receipt is answered, and the core is still busy")
			}
		})
	}
}

func TestMailCore_EN4_OnceTheEndIsOutNothingElseCounts(t *testing.T) {
	t.Parallel()
	isOut := func(t *testing.T) *coreCase {
		w := signedCore(t)
		w.hears(1)
		w.page(pageOf(1, 1))
		w.handles(nameOf(1))
		w.ends(true)
		w.passes(10 * time.Second)
		if w.list == nil || w.list.End == "" {
			t.Fatalf("the list %+v goes, want the end", w.list)
		}
		return w
	}
	t.Run("the receipt that was out is answered", func(t *testing.T) {
		t.Parallel()
		w := isOut(t)
		receipts := len(w.receipts)
		w.confirmReceipt()
		if w.c.box.answered() != 1 || len(w.receipts) != receipts || w.c.isBusy() {
			t.Fatalf("the answered place is %+v, %d receipts have gone since, the core is busy %t, want place 1 and nothing more", w.c.box.answered(), len(w.receipts)-receipts, w.c.isBusy())
		}
	})
	t.Run("the host stops the program", func(t *testing.T) {
		t.Parallel()
		w := isOut(t)
		lists, receipts := len(w.lists), len(w.receipts)
		w.c.stops()
		w.passes(time.Second)
		if len(w.lists) != lists+1 || w.list.End == "" || len(w.receipts) != receipts || w.c.isBusy() {
			t.Fatalf("%d lists and %d receipts go, the core is busy %t, want the end once more and nothing else", len(w.lists)-lists, len(w.receipts)-receipts, w.c.isBusy())
		}
	})
	t.Run("a late first page", func(t *testing.T) {
		t.Parallel()
		w := newCoreCase(t, coreSaved(90))
		w.answer(coreList(native.SessionListStatusStored, 100))
		w.persist()
		if w.read == nil {
			t.Fatal("no read goes")
		}
		w.ends(true)
		w.passes(10 * time.Second)
		p := pageOf(1, 1)
		p.HostHandled = &native.SessionHandled{}
		w.page(p)
		if w.c.hadPage || w.c.lastHandled != nil || len(w.given) != 0 {
			t.Fatalf("the page counts %t, hands on %+v and gives %d copies, want none of it", w.c.hadPage, w.c.lastHandled, len(w.given))
		}
	})
}

func TestMailCore_EN4_ASignInThatNeverGoesHoldsNoPage(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.handles(nameOf(1))
	receipts := len(w.receipts)
	w.reconnects("ours")
	at := listAt(100)
	w.c.beats(followBeat{list: listNumber{at.LogID, at.ListSeq}, write: at.Write, answers: w.c.list.answers, names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
	w.c.settles()
	w.ends(true)
	if w.list != nil && w.list.Start {
		t.Fatalf("the sign-in %+v has gone, want one that is due and does not go", w.list)
	}
	w.read = nil
	w.passes(5 * time.Second)
	if w.read == nil {
		t.Fatal("no page is read for the receipt that waits")
	}
	w.page(pageOf(1, 1))
	if len(w.receipts) != receipts+1 {
		t.Fatalf("%d receipts have gone, want one more", len(w.receipts)-receipts)
	}
}

func TestMailCore_EN6_TheEndWaitsForNoReceiptThatCannotGo(t *testing.T) {
	t.Parallel()
	hasAReceipt := func(t *testing.T) *coreCase {
		w := signedCore(t)
		w.hears(1)
		w.page(pageOf(1, 1))
		w.handles(nameOf(1))
		w.reconnects("ours")
		return w
	}
	t.Run("a follow is out that cannot sign the session in", func(t *testing.T) {
		t.Parallel()
		w := hasAReceipt(t)
		w.follows(topicB)
		w.mailSaysNoList()
		w.ends(true)
		if w.c.isBusy() || w.list == nil || w.list.End == "" {
			t.Fatalf("the core is busy %t and %+v goes, want the end at once", w.c.isBusy(), w.list)
		}
	})
	t.Run("a follow hears after the end that no list is there", func(t *testing.T) {
		t.Parallel()
		w := hasAReceipt(t)
		w.follows(topicB)
		w.ends(true)
		w.answer(noList())
		w.read = nil
		w.passes(5 * time.Second)
		if w.c.isBusy() || w.list == nil || w.list.End == "" {
			t.Fatalf("the core is busy %t and %+v goes, want the end", w.c.isBusy(), w.list)
		}
	})
	t.Run("the sign-in hears that no list is there", func(t *testing.T) {
		t.Parallel()
		w := hasAReceipt(t)
		at := listAt(100)
		w.c.beats(followBeat{list: listNumber{at.LogID, at.ListSeq}, write: at.Write, answers: w.c.list.answers, names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1, confirms: true}, w.now)
		w.pump()
		w.ends(true)
		w.answer(noList())
		w.read = nil
		w.passes(5 * time.Second)
		if w.c.isBusy() || w.list == nil || w.list.End == "" {
			t.Fatalf("the core is busy %t and %+v goes, want the end", w.c.isBusy(), w.list)
		}
	})
}

func TestMailCore_EN1_TheEndOfTheListWaitsForTheRoles(t *testing.T) {
	t.Parallel()
	ends := func(t *testing.T, copies uint64) *coreCase {
		w := signedCore(t)
		if copies > 0 {
			w.hears(copies)
			w.page(pageOf(copies, copies))
		}
		w.list, w.c.awaitsRoles = nil, true
		w.c.ends(w.now.Add(10*time.Second), time.Second)
		w.pump()
		w.passes(4 * time.Second)
		return w
	}
	want := func(t *testing.T, w *coreCase, goes bool, when string) {
		t.Helper()
		if isOut := w.list != nil && w.list.End != ""; isOut != goes {
			t.Fatalf("%s the list %+v is out, want its end %t", when, w.list, goes)
		}
	}
	t.Run("they are through", func(t *testing.T) {
		t.Parallel()
		w := ends(t, 0)
		want(t, w, false, "while a role is open")
		w.c.awaitsRoles = false
		w.pump()
		want(t, w, true, "after the roles")
	})
	t.Run("a role is open at the bound", func(t *testing.T) {
		t.Parallel()
		w := ends(t, 0)
		w.passes(6*time.Second - time.Millisecond)
		want(t, w, false, "just before the bound")
		w.passes(time.Millisecond)
		want(t, w, true, "at the bound")
	})
	t.Run("the own mail is open longer", func(t *testing.T) {
		t.Parallel()
		w := ends(t, 1)
		w.c.awaitsRoles = false
		w.pump()
		want(t, w, false, "while the own message is open")
		w.handles(nameOf(1))
		want(t, w, false, "while its receipt has no answer")
		w.confirmReceipt()
		want(t, w, true, "after both")
	})
	t.Run("the own mail is through first", func(t *testing.T) {
		t.Parallel()
		w := ends(t, 1)
		w.handles(nameOf(1))
		w.confirmReceipt()
		want(t, w, false, "while a role is open")
		w.c.awaitsRoles = false
		w.pump()
		want(t, w, true, "after both")
	})
}

func TestMailCore_EN6_TheEndWaitsForTheReceiptOfAGapThatAnUnsavedListNamesToo(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	gap := caseGap(1)
	w.page(coreGapPage(1, gap))
	w.confirmReceipt()
	w.handles(gapKey(gap.GapID))
	w.c.box.receipted(w.c.box.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 5000}}, w.now)
	w.pump()
	w.follows(topicB)
	a := coreList(native.SessionListStatusStored, 110)
	a.Gap = &gap
	w.answer(a)
	receipts := len(w.receipts)
	w.c.ends(w.now.Add(20*time.Second), endPauseMost)
	w.pump()
	if !w.c.isBusy() || w.list != nil && w.list.End != "" {
		t.Fatalf("the core is busy %t and %+v goes, want the end to wait for the receipt of the gap", w.c.isBusy(), w.list)
	}
	w.passes(5 * time.Second)
	if len(w.receipts) != receipts+1 {
		t.Fatalf("%d receipts go once the wait is over, want one", len(w.receipts)-receipts)
	}
}
