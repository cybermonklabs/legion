package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func TestInbox_LV11_AnEntryWithoutItsHeaderHidesNoGap(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.live(liveCopy{seenCopy: seenCopy{spot: spot{Seq: 41}}, store: storeOne, isGap: true}, native.SessionMailCopy{}, w.now)
	w.pump()
	p := pageOf(41)
	p.Gaps = pageGaps(caseGap(1))
	w.page(p)
	w.hears(gapKey(caseGap(1).GapID))
}

func TestInbox_LV13_ACopyThatComesTwiceStartsNoRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.calls = nil
	w.live(40, 41)
	w.live(40, 41)
	w.after(time.Minute)
	w.sees("", "copy 41")
}

func TestInbox_RD1_NoPageIsAskedForWhileCopiesOfTheLastOneWait(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	p := pageOf(4, 1, 2, 3, 4)
	p.More = true
	w.page(p)
	for _, seq := range []uint64{1, 2} {
		if w.mail != nil {
			t.Fatalf("the read %+v goes, and the host has heard only %q of the page", w.mail, w.heard)
		}
		w.says(seq, boxHandled)
	}
	w.hears("copy 1; copy 2; copy 3; copy 4")
	w.says(3, boxHandled)
	if w.mail == nil || w.mail.After[me] != 4 {
		t.Fatalf("once the page is given the read is %+v, want one after 4", w.mail)
	}
}

func TestInbox_RD14_AnOlderPageEndsNoSearchOfANewerOne(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	first := pageOf(1)
	first.More = true
	w.page(first)
	older := w.b.read.number
	w.after(5 * time.Second)
	newer := pageOf(3, 2, 3)
	newer.More = true
	w.page(newer)
	w.answersTry(older, pageOf(2, 2))
	w.says(2, boxHandled)
	if w.mail == nil || w.mail.After[me] != 3 {
		t.Fatalf("the next read is %+v, want one after 3", w.mail)
	}
}

func TestInbox_RD14_ALateLiveCopyOfAnotherMailboxKeepsTheHigherNumber(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 2, numbered(1, nameOf(1)), numbered(2, nameOf(1))))
	w.livesAs(8, 9, "another", storeTwo)
	if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo,
	}}, w.now); err != nil {
		t.Fatal(err)
	}
	w.pump()
	if w.b.store != storeTwo || w.mail == nil || len(w.mail.After) != 0 {
		t.Fatalf("in the mailbox %s the read is %+v, want one from the start in m2", w.b.store, w.mail)
	}
	back := pageWith(storeOne, 1, numbered(1, nameOf(1)))
	back.RetryAfterMs = 1000
	w.page(back)
	w.says(1, boxHandled)
	w.receiptsAt(spotOf(1))
	w.confirms()
	w.after(5 * time.Second)
	w.page(pageWith(storeOne, 2, numbered(2, nameOf(1))))
	w.hears("copy 1")
	w.receiptsAt(spotOf(2))
}

func TestInbox_GP3_TheSecondLossKeepsItsSince(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	first, second := caseGap(7), caseGap(7)
	second.GapID = callID(8)
	p := pageOf(40)
	p.Gaps = pageGaps(first)
	w.page(p)
	w.saysKey(gapKey(first.GapID), boxHandled)
	w.confirms()
	w.confirms()
	w.beats(boxBeat{store: storeOne, gaps: true, receipts: w.b.receipts})
	w.pump()
	p.Gaps = pageGaps(second)
	w.page(p)
	if len(w.b.items) != 1 || w.b.items[0].gap == nil || *w.b.items[0].gap != second {
		t.Fatalf("the host has %+v, want the second loss as the service gave it: %+v", w.b.items, second)
	}
}

func TestInbox_GP3_TheAnswerToTheFirstReceiptEndsOnlyTheFirstLoss(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	first, second := caseGap(1), caseGap(1)
	second.GapID = callID(2)
	p := pageOf(40)
	p.Gaps = pageGaps(first)
	w.page(p)
	w.saysKey(gapKey(first.GapID), boxHandled)
	w.confirms()
	w.b.hears(41)
	w.pump()
	p.Gaps = pageGaps(second)
	w.page(p)
	w.saysKey(gapKey(second.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, first)
	w.confirms()
	w.receiptNames(map[string]spot{me: spotOf(40)}, second)
}

func TestMailCore_GP4_AListAnswerTellsAGapThatAPageHasBrought(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	gap := caseGap(1)
	w.hears(1)
	w.page(coreGapPage(0, gap))
	w.handles(gapKey(gap.GapID))
	w.follows(topicB)
	w.recovers()
	r := coreList(native.SessionListStatusStored, 120)
	r.Gap = &gap
	w.answer(r)
	if w.save == nil || w.save.gap == nil || *w.save.gap != gap {
		t.Fatalf("the host is to save %+v, want the list with the gap %+v", w.save, gap)
	}
}

func TestInbox_NF1_ABreakTellsTheHostNothingAnew(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, nil)
	p := pageOf(2)
	p.Copies = []native.SessionMailCopy{judgeCopy(1), judgeCopy(2)}
	p.Copies[0].Body = `{"format":3}`
	w.page(p)
	w.says(1, boxHandled)
	w.reconnect()
	w.page(p)
	w.hears("copy 1; copy 2")
	if len(w.refusals) != 2 || w.refusals[1].Seq != 1 {
		t.Fatalf("the refusals are %+v, want the one of copy 1 once more", w.refusals)
	}
}

func TestMailJudge_NF5_TooLargeIsNoNewerFormat(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, nil)
	p := pageOf(6)
	p.Copies = []native.SessionMailCopy{judgeCopy(6)}
	p.Copies[0].Kind = native.SessionMailCopyKindTooLarge
	w.page(p)
	if fault := w.b.items[0].fault; fault != nil {
		t.Fatalf("the host hears of the fault %+v, want the message with the service's word", fault)
	}
	w.says(6, boxHandled)
	w.receiptsAt(spotOf(6))
}

func TestInbox_RC8_HandledNamesTheHighestCopyAndNotThePlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(1, boxHandled)
	w.says(3, boxHandled)
	w.confirms()
	w.receiptsAt(spotOf(1))
	if h, want := w.receipt.Handled, (native.SessionHandled{LogID: logOne, LogSeq: 300, MessageID: nameOf(3)}); h == nil || *h != want {
		t.Fatalf("the receipt names %+v as handled, want %+v", h, want)
	}
}

func TestInbox_RC15_AnIdThatIsKeptTakesNoSlot(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	for _, seq := range []uint64{2, 3, 4} {
		w.says(seq, boxHandled)
	}
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5")
}

func TestInbox_HB4_AfterABreakTheReceiptGoesOnceAndBehindThePage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.says(1, boxHandled)
	w.calls = nil
	w.reconnect()
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
	w.page(pageOf(2, 1, 2))
	w.sees("mail after=map[] reach=2; receipt 1 gaps=0", "copy 1; copy 2")
}

func TestMailCore_HB3_LiveMailAReceiptAndAFollowShareOneOutage(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	arrives := func(seq uint64) {
		c := copyOf(seq)
		c.Kind = native.SessionMailCopyKindMessage
		w.c.live(liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: storeOne, before: seq - 1, list: w.c.box.first}, c, w.now)
		w.pump()
	}
	arrives(1)
	w.handles(nameOf(1))
	w.follows(topicB)
	for range 20 {
		w.passes(30 * time.Second)
	}
	arrives(2)
	w.hasGiven(nameOf(1), nameOf(2))
	w.answer(coreList(native.SessionListStatusStored, 110))
	w.persist()
	w.confirmReceipt()
	lists, receipts := len(w.lists), len(w.receipts)
	w.passes(time.Minute)
	if len(w.lists) != lists || len(w.receipts) != receipts {
		t.Fatalf("%d lists and %d receipts go after their answers, want none", len(w.lists)-lists, len(w.receipts)-receipts)
	}
}

func TestInbox_R12_TwoThatArePutOffComeBeforeTheFourth(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(2, boxNotNow)
	w.says(3, boxNotNow)
	w.live(3, 4)
	w.after(5*time.Second - time.Nanosecond)
	w.hears("copy 1; copy 2; copy 3")
	w.after(time.Nanosecond)
	w.hears("copy 1; copy 2; copy 3; copy 2; copy 3")
	w.page(pageOf(4, 4))
	w.hears("copy 1; copy 2; copy 3; copy 2; copy 3; copy 4")
}

func TestInbox_R16_ThreeAreGivenBeforeTheFirstIsAnswered(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_R16_OfTwentySixteenAreOpen(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(20, seqs(1, 20)...))
	if len(w.heard) != 16 {
		t.Fatalf("the host has %d open calls, want 16", len(w.heard))
	}
	w.says(1, boxHandled)
	if len(w.heard) != 17 || w.heard[16] != nameOf(17) {
		t.Fatalf("the host heard %q, want copy 17 after the first answer", w.heard)
	}
}

func TestInbox_R17_AReplayWaitsForLaterCallsAndNotForEarlierCalls(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(3, boxNotNow)
	w.after(5 * time.Second)
	w.hears("copy 1; copy 2; copy 3; copy 3")
}

func TestInbox_R17_AnEarlierNotNowWaitsForTheLaterCallThatOpenedAgain(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(2, boxHandled)
	w.says(3, boxNotNow)
	w.after(5 * time.Second)
	w.says(1, boxNotNow)
	w.after(5 * time.Second)
	w.hears("copy 1; copy 2; copy 3; copy 3")
	w.says(3, boxNotNow)
	w.after(5 * time.Second)
	w.hears("copy 1; copy 2; copy 3; copy 3; copy 1; copy 3")
}

func TestInbox_R18_ARestartAsksTheHostToRefuseAgain(t *testing.T) {
	t.Parallel()
	for start := range 2 {
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.hears("copy 1")
		w.says(1, boxNever)
		w.sees("mail after=map[] reach=0; refuse 1 host_refused", "copy 1")
		if start == 1 {
			w.endsRefusal(1)
			w.receiptsAt(spotOf(1))
		}
	}
}

func TestInbox_C1_NoReceiptGoesBeforeTheHostHasAnswered(t *testing.T) {
	t.Parallel()
	for start := range 2 {
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.sees("mail after=map[] reach=0", "copy 1")
		if start == 1 {
			w.says(1, boxHandled)
			w.receiptsAt(spotOf(1))
		}
	}
}

func TestInbox_H1_FifteenGoOnBesideAnOpenCall(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(31, seqs(1, 31)...))
	for seq := uint64(2); seq <= 16; seq++ {
		w.says(seq, boxHandled)
	}
	w.reconnect()
	w.page(pageOf(31, seqs(1, 31)...))
	if len(w.heard) != 31 || slices.Contains(w.heard[1:], nameOf(1)) {
		t.Fatalf("the host heard %q, want 31 copies and the first one once", w.heard)
	}
}

func TestInbox_H2_EveryFailedCallWaitsFiveSecondsForAnHour(t *testing.T) {
	t.Parallel()
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(2, 1, 2), boxStart)
	for round := range 720 {
		now := boxStart.Add(time.Duration(round) * 5 * time.Second)
		due := b.next(now)
		if len(due.gives) != 1 || due.gives[0].key != nameOf(1) {
			t.Fatalf("in round %d %+v is given, want the first copy alone", round, due.gives)
		}
		b.gave(due.gives[0].key, due.gives[0].given, true, now)
		if due = b.next(now.Add(5*time.Second - time.Nanosecond)); len(due.gives) != 0 || due.receipt != nil {
			t.Fatalf("in round %d %+v goes before the five seconds are over", round, due)
		}
	}
}

func TestInbox_P4_ANewConnectionKeepsANamedWait(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, isPage := range []bool{false, true} {
		for _, run := range []struct {
			named uint64
			waits time.Duration
		}{{60_000, 75 * time.Second}, {86_400_000, day}, {30 * 86_400_000, day}} {
			t.Run(fmt.Sprintf("a page names it %t, %d ms", isPage, run.named), func(t *testing.T) {
				t.Parallel()
				w := newInboxCase(t, 16)
				w.b.limits.spread = mostSpread
				if isPage {
					p := pageOf(0)
					p.RetryAfterMs = run.named
					w.page(p)
				} else {
					w.isRefused(native.SessionCallRefusalUnavailable, run.named)
				}
				w.after(10 * time.Second)
				w.calls = nil
				w.reconnect()
				w.after(run.waits - 10*time.Second - time.Nanosecond)
				if len(w.calls) != 0 {
					t.Fatalf("%q goes before %s are over", w.calls, run.waits)
				}
				w.after(time.Nanosecond)
				if len(w.calls) != 1 {
					t.Fatalf("%q goes after %s, want one read", w.calls, run.waits)
				}
			})
		}
	}
}

func TestInbox_P12_AHiddenFirstPageReturnsNoCopyFromMemory(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.reconnect()
	w.page(pageOf(6, 5, 6))
	w.says(5, boxNotNow)
	w.says(6, boxNotNow)
	w.after(5 * time.Second)
	hidden := pageOf(4)
	hidden.More = true
	w.page(hidden)
	w.hears("copy 5; copy 6")
	if w.mail == nil || w.mail.After[me] != 4 {
		t.Fatalf("behind the hidden copies the read is %+v, want one after 4", w.mail)
	}
	w.page(pageOf(6, 5, 6))
	w.hears("copy 5; copy 6; copy 5; copy 6")
}

func ordersOf(seqs []uint64) (orders [][]uint64) {
	if len(seqs) == 0 {
		return [][]uint64{nil}
	}
	for i, seq := range seqs {
		for _, rest := range ordersOf(slices.Delete(slices.Clone(seqs), i, i+1)) {
			orders = append(orders, append([]uint64{seq}, rest...))
		}
	}
	return orders
}

func TestBox_RC1_EveryOrderOfFiveWithACrashAfterEachReceipt(t *testing.T) {
	t.Parallel()
	orders, stops := ordersOf(seqs(1, 5)), 0
	if len(orders) != 120 {
		t.Fatalf("%d orders, want 120", len(orders))
	}
	for _, order := range orders {
		handled, place := map[uint64]bool{}, uint64(0)
		starts := func() *inboxCase {
			w := newInboxCase(t, 16)
			w.page(pageOf(5, seqs(place+1, 5)...))
			for _, seq := range seqs(place+1, 5) {
				if handled[seq] {
					w.says(seq, boxHandled)
				}
			}
			return w
		}
		confirms := func(w *inboxCase) (moves bool) {
			at := w.receipt.Places[me].Seq
			for _, seq := range seqs(1, at) {
				if !handled[seq] {
					t.Fatalf("%d: a receipt names %d, and the host has not handled %d", order, at, seq)
				}
			}
			moves, place = at > place, max(place, at)
			w.confirms()
			return moves
		}
		w := starts()
		for _, seq := range order {
			handled[seq] = true
			w.says(seq, boxHandled)
			for w.receipt != nil {
				moves := confirms(w)
				w = starts()
				if stops++; !moves {
					break
				}
			}
		}
		for w.receipt != nil {
			confirms(w)
		}
		if place != 5 {
			t.Errorf("%s: the place is %d after the last answer, want 5", strings.Trim(fmt.Sprint(order), "[]"), place)
		}
	}
	t.Logf("%d orders, with %d stops", len(orders), stops)
}
