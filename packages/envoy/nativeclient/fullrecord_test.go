package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (w *coreCase) refusesTheList(isFull bool) {
	w.t.Helper()
	if w.list == nil {
		w.t.Fatal("no list waits for an answer")
	}
	number := w.c.list.call.number
	w.list = nil
	w.c.listed(number, &native.SessionCallAnswer[native.SessionListResult]{RequestID: callID(number), Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1000, GapsFull: isFull,
	}}, w.now)
	w.pump()
}

func fullPage(gaps ...native.SessionMailPageGap) native.SessionMailPage {
	return native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Gaps: pageGaps(gaps...), GapsFull: true, RetryAfterMs: 5000}
}

func movedGap(n uint64) native.SessionMailPageGap {
	g := caseGap(n)
	g.Kind = native.SessionMailGapKindWentTo
	return g
}

func (w *coreCase) savesGap(g native.SessionMailPageGap) {
	w.t.Helper()
	w.handles(gapKey(g.GapID))
}

func (w *coreCase) confirmsGapsAlone(store string, gaps ...native.SessionMailPageGap) {
	w.t.Helper()
	r := w.receipts[len(w.receipts)-1]
	var named []string
	for _, g := range r.Gaps {
		named = append(named, g.GapID)
	}
	var want []string
	for _, g := range gaps {
		want = append(want, g.GapID)
	}
	if r.MailboxID != store || r.LogID != logOne || len(r.Places) != 0 || r.Handled != nil || !slices.Equal(named, want) {
		w.t.Fatalf("the receipt is %+v, want one in %s for the gaps %q alone", r, store, want)
	}
}

func TestFullRecord_GP2_OnlyARefusalForWantOfRoomStartsARead(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	for range 10 {
		w.refusesTheList(false)
		w.passes(time.Second)
	}
	if len(w.reads) != 0 {
		t.Fatalf("%d reads go out before the list is stored", len(w.reads))
	}
	w.refusesTheList(true)
	if len(w.reads) != 1 {
		t.Fatalf("%d reads go out for a full record, want one", len(w.reads))
	}
	w.page(fullPage(caseGap(1)))
	w.passes(time.Second)
	w.refusesTheList(false)
	w.passes(10 * time.Second)
	if len(w.reads) != 1 {
		t.Fatalf("%d reads go out, and only the first refusal spoke of the record", len(w.reads))
	}
	w.refusesTheList(true)
	if len(w.reads) != 2 {
		t.Fatalf("%d reads go out after the second refusal for want of room, want two", len(w.reads))
	}
	w.page(fullPage(caseGap(1)))
	w.passes(time.Second)
	w.refusesTheList(true)
	w.passes(3 * time.Second)
	if len(w.reads) != 2 {
		t.Fatal("a read shortens the wait that the page has named")
	}
	w.passes(time.Second)
	if len(w.reads) != 3 {
		t.Fatalf("%d reads go out after the wait, want three", len(w.reads))
	}
}

func TestFullRecord_GP2_ReceiptsForTheGapsAloneMakeRoom(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.refusesTheList(true)
	p := fullPage(caseGap(1), movedGap(2))
	p.MailboxID = storeTwo
	w.page(p)
	w.hasGiven(gapKey(callID(1)), gapKey(callID(2)))
	w.savesGap(caseGap(1))
	w.confirmsGapsAlone(storeTwo, caseGap(1))
	w.confirmReceipt()
	w.savesGap(movedGap(2))
	w.confirmsGapsAlone(storeTwo, movedGap(2))
	w.confirmReceipt()
	w.passes(time.Second)
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	w.passes(5 * time.Second)
	first := pageOf(1, 1)
	first.MailboxID = storeTwo
	w.page(first)
	w.hasGiven(gapKey(callID(1)), gapKey(callID(2)), nameOf(1))
	if len(w.receipts) != 2 {
		t.Fatalf("%d receipts go out, want two", len(w.receipts))
	}
}

func TestFullRecord_GP2_APageWithoutTheFlagCountsOnlyWhereNoListIsOwed(t *testing.T) {
	t.Parallel()
	p := pageOf(1, 1)
	p.Gaps = pageGaps(caseGap(1))
	w := newCoreCase(t, coreSaved(90))
	w.refusesTheList(true)
	w.page(p)
	w.hasGiven()
	w.passes(time.Second)
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	w.page(p)
	w.hasGiven(gapKey(callID(1)), nameOf(1))

	running := signedCore(t)
	running.follows(topicB)
	running.refusesTheList(true)
	running.page(p)
	running.hasGiven(gapKey(callID(1)), nameOf(1))
}

func TestFullRecord_GP2_AfterAReconnectOnlyTheGapGoesBeforeTheFirstPage(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(coreGapPage(1, caseGap(9), 1))
	w.savesGap(caseGap(9))
	w.reconnects("ours")
	w.handles(nameOf(1))
	before := len(w.receipts)
	w.page(fullPage(caseGap(1)))
	w.savesGap(caseGap(1))
	w.confirmsGapsAlone(storeOne, caseGap(1))
	w.confirmReceipt()
	w.passes(5 * time.Second)
	if len(w.receipts) != before+1 {
		t.Fatalf("%d receipts go out before the first page, want the one for the gap", len(w.receipts)-before)
	}
	w.page(pageOf(1))
	last := w.receipts[len(w.receipts)-1]
	if len(last.Gaps) != 1 || last.Gaps[0].GapID != callID(9) || last.Handled == nil || last.Handled.MessageID != nameOf(1) || !maps.Equal(last.Places, map[string]native.SessionPlace{me: spotOf(1)}) {
		t.Fatalf("the receipt is %+v, want the place of the handled message and the older gap", last)
	}
}

func TestFullRecord_GP2_OnlyAnOwnLossOfARecoveryNamesTheTopics(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		starts func(*coreCase)
		slept  bool
	}{
		"before the sign-in is stored":                       {func(w *coreCase) { w.refusesTheList(true) }, true},
		"on a later connection, which sends no list":         {func(w *coreCase) { w.signs(); w.reconnects("ours") }, true},
		"once the sign-in of this connection is stored":      {(*coreCase).signs, false},
		"once another sign-in is stored after a reconnect":   {func(w *coreCase) { w.signs(); w.reconnects("ours"); w.signsForNames() }, false},
		"once it is stored on a connection under new rights": {func(w *coreCase) { w.signs(); w.reconnects("other"); w.answer(coreList("stored", 101)); w.persist() }, false},
	} {
		t.Run(name, func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.c.box.limits.open = 3
			run.starts(w)
			other := caseGap(3)
			other.Session = sessionA
			w.page(fullPage(caseGap(1), movedGap(2), other))
			w.hasGiven(gapKey(callID(1)), gapKey(callID(2)), gapKey(callID(3)))
			if w.given[0].slept != run.slept || w.given[1].slept || w.given[2].slept {
				t.Fatalf("the gaps are given as %+v, want the topics named for the first one %t and for no other", w.given, run.slept)
			}
		})
	}
}

func (w *coreCase) signs() {
	w.t.Helper()
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
}

func (w *coreCase) signsForNames() {
	w.t.Helper()
	w.c.beats(followBeat{list: listNumber{logOne, 100}, answers: w.c.list.answers, listRead: true, names: true, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: w.c.box.number.Seq, receipts: w.c.box.receipts}, w.now)
	w.pump()
	if w.list == nil || !w.list.Start {
		w.t.Fatalf("the service asks for names, and %+v goes, want a sign-in", w.list)
	}
	w.answer(coreList(native.SessionListStatusStored, 101))
	if w.save != nil {
		w.persist()
	}
}

func TestFullRecord_GP2_ThePageThatComesOnceThereIsRoomWaitsForTheSignIn(t *testing.T) {
	t.Parallel()
	for _, isStored := range []bool{false, true} {
		t.Run(fmt.Sprintf("the sign-in is stored before it comes %t", isStored), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.says(1, boxHandled)
			w.settles(nil)
			w.b.listDue = true
			w.b.needsRoom()
			w.after(time.Second)
			p := pageOf(2, 2)
			p.Gaps = pageGaps(caseGap(7))
			w.b.listDue = !isStored
			w.page(p)
			w.hears("copy 1")
			w.b.listDue = false
			w.after(time.Second)
			w.page(p)
			w.hears("copy 1; " + gapKey(callID(7)) + "; copy 2")
		})
	}
}

func TestFullRecord_FO29_OnlyTheOrdinaryPageAfterTheListEndsTheMark(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	w.persist()
	w.refusesTheList(true)
	w.page(fullPage(caseGap(1)))
	if !w.given[0].slept {
		t.Fatal("the gap of a recovery does not name the topics")
	}
	w.savesGap(caseGap(1))
	w.confirmsGapsAlone(storeOne, caseGap(1))
	w.confirmReceipt()
	if !w.disk.list.wasAsked || w.save != nil {
		t.Fatalf("the page of a full record ends the mark: %t, %+v", w.disk.list.wasAsked, w.save)
	}
	w.passes(time.Second)
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	if !w.disk.list.wasAsked {
		t.Fatal("the list alone ends the mark")
	}
	w.passes(5 * time.Second)
	w.page(pageOf(1, 1))
	w.persist()
	if w.disk.list.wasAsked {
		t.Fatal("the ordinary page does not end the mark")
	}
	w.hasGiven(gapKey(callID(1)), nameOf(1))
}
