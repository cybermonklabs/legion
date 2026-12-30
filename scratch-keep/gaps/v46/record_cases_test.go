package nativeclient

import (
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func pageWith(store string, through uint64, copies ...seenCopy) native.SessionMailPage {
	p := pageOf(through)
	p.MailboxID = store
	for _, c := range copies {
		whole := copyOf(c.Seq)
		whole.MessageID = c.id
		p.Copies = append(p.Copies, whole)
	}
	return p
}

func numbered(seq uint64, id string) seenCopy { return seenCopy{spotOf(seq), id} }

func (w *inboxCase) receiptHearsOf(store string) {
	w.t.Helper()
	if w.b.receipt.number == 0 {
		w.t.Fatal("no receipt is out")
	}
	w.receipt = nil
	w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalOtherMailbox, MailboxID: store,
	}}, w.now)
	w.pump()
}

func (w *inboxCase) namesNoPlaceFrom(seq uint64) {
	w.t.Helper()
	if w.receipt != nil && w.receipt.Places[me].Seq >= seq {
		w.t.Fatalf("the receipt %+v goes, want none that names %d or more", w.receipt, seq)
	}
}

func TestInbox_RI2_NoReceiptPassesACopyThatADroppedPageShowed(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1))
	w.confirms()
	w.opens()
	w.b.shuts()
	w.pump()
	w.page(pageOf(1, 1))
	w.hears("")
	w.opens()
	w.namesNoPlaceFrom(1)
	w.page(pageOf(1, 1))
	w.hears("copy 1")
	w.namesNoPlaceFrom(1)
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
}

func TestInbox_RC15_AMessageKeepsTheHigherNumberThatANewReadingNoLongerShows(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	x := nameOf(1)
	w.page(pageWith(storeOne, 2, numbered(1, x), numbered(2, x)))
	w.says(1, boxNotNow)
	w.reconnect()
	first := pageWith(storeOne, 1, numbered(1, x))
	first.RetryAfterMs = 10_000
	w.page(first)
	w.after(5 * time.Second)
	w.hears("copy 1; copy 1")
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.after(5 * time.Second)
	w.page(pageWith(storeOne, 2, numbered(2, x)))
	w.hears("copy 1; copy 1")
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_LO1_ARefusalTakesItsNewNumberAlsoFromADroppedPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxNever)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.refusals = nil
	w.getsDropped(pageWith(storeTwo, 3, numbered(3, nameOf(1))))
	w.page(pageWith(storeTwo, 4, numbered(4, nameOf(4))))
	w.says(4, boxHandled)
	w.namesNoPlaceFrom(3)
	if len(w.refusals) != 1 || w.refusals[0].MailboxID != storeTwo || w.refusals[0].Seq != 3 {
		t.Fatalf("the refusals are %+v, want one of number 3 in the new mailbox", w.refusals)
	}
	w.hears("copy 1; copy 4")
	w.endsRefusal(1)
	if w.receipt != nil && w.b.receipt.number != 0 {
		w.confirms()
	}
	if w.receipt == nil || w.receipt.Places[me].Seq != 4 {
		t.Fatalf("the receipt is %+v, want one that names 4 once the refusal is answered", w.receipt)
	}
}

func TestInbox_LO1_NoReceiptPassesAnOpenMessageThatAPageNoLongerShows(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 5, numbered(5, nameOf(1))))
	w.beats(boxBeat{store: storeOne})
	w.pump()
	w.page(pageOf(1))
	w.namesNoPlaceFrom(1)
	w.says(1, boxHandled)
	w.hears("copy 1")
	w.receiptNames(map[string]spot{me: spotOf(1)})
}

func TestInbox_HB13_AMessageThatTheHostNeverGotDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, []string{"steer"})
	x := judgeCopy(1)
	x.Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
	p := pageOf(1)
	p.Copies = []native.SessionMailCopy{x}
	w.page(p)
	r := w.b.refusals[x.MessageID]
	w.b.refusalAnswered(x.MessageID, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 3, numbered(3, x.MessageID)))
	w.hears("")
	if at := w.b.atHost(); at != 0 {
		t.Fatalf("at_host names %d, and the host has got nothing", at)
	}
}

func TestInbox_RD14_APageThatDoesNotNameTheMailboxEndsNoReading(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.reconnect()
	w.page(pageOf(2, 1, 2))
	w.says(1, boxHandled)
	w.says(2, boxNotNow)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.after(5 * time.Second)
	silent := pageOf(0)
	silent.Through, silent.RetryAfterMs = nil, 1000
	w.page(silent)
	w.after(time.Second)
	w.page(pageOf(2, 1, 2))
	w.hears("copy 1; copy 2; copy 2")
}

func TestInbox_RD14_AGapThatAnOwedReadBringsAgainIsConfirmedAndNotToldAgain(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	p := pageOf(0)
	p.Gaps, p.RetryAfterMs = pageGaps(gap), 10_000
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, gap)
	w.confirms()
	w.after(10 * time.Second)
	w.receipt = nil
	p.RetryAfterMs = 0
	w.page(p)
	w.hears(gapKey(gap.GapID))
	w.receiptNames(map[string]spot{}, gap)
}

func TestInbox_RC15_TheNumbersOfAMailboxStandWhenItComesBack(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	x := nameOf(1)
	w.page(pageWith(storeOne, 2, numbered(1, x), numbered(2, x)))
	w.says(1, boxHandled)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.receiptHearsOf(storeTwo)
	w.page(pageWith(storeTwo, 0))
	w.beats(boxBeat{store: storeOne})
	w.pump()
	w.receiptHearsOf(storeOne)
	back := pageWith(storeOne, 1, numbered(1, x))
	back.RetryAfterMs = 10_000
	w.page(back)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.after(10 * time.Second)
	w.page(pageWith(storeOne, 2, numbered(2, x)))
	w.hears("copy 1")
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_RC15_AMessageKeepsANumberThatThePageHides(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	x, y := nameOf(1), nameOf(2)
	w.livesAs(2, 3, x, storeOne)
	w.page(pageWith(storeOne, 4, numbered(1, x), numbered(2, y)))
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.reconnect()
	w.page(pageWith(storeOne, 4, numbered(2, y), numbered(3, x)))
	w.says(2, boxHandled)
	w.hears("copy 1; copy 2")
	w.receiptNames(map[string]spot{me: spotOf(4)})
}

func TestInbox_RC7_ARefusedMessageIsNotGivenAgainAfterARestore(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxNever)
	w.endsRefusal(1)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.reconnect()
	w.page(pageOf(2, 1, 2))
	w.hears("copy 1; copy 2")
}

func TestInbox_GP4_ASavedGapIsToldOnceAndConfirmedEachTimeAPageNamesIt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	p := pageOf(1)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.confirms()
	if w.b.receipt.number != 0 {
		w.confirms()
	}
	w.receipt = nil
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.pump()
	w.page(p)
	w.hears(gapKey(gap.GapID))
	w.receiptNames(map[string]spot{me: spotOf(1)}, gap)
}

func TestInbox_RI2_ALateCopyBetweenTheAnsweredPlaceAndTheNumberHolds(t *testing.T) {
	t.Parallel()
	for _, isAnswered := range []bool{false, true} {
		t.Run(fmt.Sprintf("the receipt is answered %t", isAnswered), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(5))
			if isAnswered {
				w.confirms()
			} else {
				w.receiptIsRefused(1000)
			}
			w.receipt, w.calls = nil, nil
			w.live(1, 2)
			w.after(time.Second)
			if isAnswered {
				w.sees("", "")
				return
			}
			w.namesNoPlaceFrom(2)
			w.sees("mail after=map[] reach=5", "")
			w.page(pageOf(5, 2))
			w.hears("copy 2")
			w.says(2, boxHandled)
			w.receiptNames(map[string]spot{me: spotOf(5)})
		})
	}
}

func TestInbox_RI2_APageLetsGoOnlyOfWhatWasHeardBeforeItsRead(t *testing.T) {
	t.Parallel()
	t.Run("the word came while the read was out", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.confirms()
		w.b.hears(2)
		w.pump()
		w.live(2, 3)
		w.receipt = nil
		w.page(pageOf(3))
		w.namesNoPlaceFrom(2)
		w.page(pageOf(3, 3))
		w.hears("copy 3")
		w.says(3, boxHandled)
		w.receiptNames(map[string]spot{me: spotOf(3)})
	})
	t.Run("the word came before the read", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(0))
		w.live(1, 2)
		w.page(pageOf(3, 1, 3))
		w.says(1, boxHandled)
		w.says(3, boxHandled)
		if w.b.sent.Places[me].Seq != 3 {
			w.confirms()
		}
		w.receiptNames(map[string]spot{me: spotOf(3)})
	})
}

func TestInbox_RI2_TheLatePageOfATryThatWasGivenUpMovesNoReceipt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	first := w.b.read.number
	w.after(5 * time.Second)
	w.page(pageOf(1))
	w.confirms()
	w.receipt, w.calls = nil, nil
	late := pageOf(1, 1)
	if _, err := w.b.paged(first, &native.SessionCallAnswer[native.SessionMailPage]{Result: &late}, w.now); err != nil {
		t.Fatal(err)
	}
	w.pump()
	w.after(time.Minute)
	w.sees("", "")
}

func TestInbox_LV12_ALateWordForAMailboxThatWasLeftBringsOneRead(t *testing.T) {
	t.Parallel()
	for name, says := range map[string]func(w *inboxCase, receipt uint64){
		"a heartbeat from before": func(w *inboxCase, _ uint64) {
			w.b.beats(boxBeat{at: w.b.enteredAt.Add(-time.Millisecond), store: storeOne, newest: 9}, w.now)
			w.pump()
		},
		"the answer to a receipt from before": func(w *inboxCase, _ uint64) { w.receiptHearsOf(storeOne) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1))
			receipt := w.b.receipt.number
			w.after(time.Second)
			w.beats(boxBeat{store: storeTwo})
			w.b.beatAt = time.Time{}
			w.pump()
			w.page(pageWith(storeTwo, 5))
			w.calls = nil
			says(w, receipt)
			if w.b.store != storeTwo || len(w.calls) == 0 || w.calls[0] != "mail after=map[ses_a:5] reach=0" {
				t.Fatalf("the present mailbox is %s and %q goes, want m2 and one read", w.b.store, w.calls)
			}
			w.page(pageWith(storeTwo, 5))
			w.calls = nil
			w.after(time.Second)
			w.sees("", "")
		})
	}
}

func TestMailCore_EN4_OnANewConnectionAStopWaitsForAReceiptThatNamesOnlyAPlace(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(3)
	w.page(pageOf(3))
	w.reconnects("ours")
	w.ends(false)
	if !w.c.isBusy() {
		t.Fatal("the stop does not wait, and the service has not answered place 3")
	}
	receipts := len(w.receipts)
	w.page(pageOf(3))
	if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me].Seq != 3 {
		t.Fatalf("after the page the receipts %+v go, want one that names 3", w.receipts[receipts:])
	}
	w.confirmReceipt()
	if w.c.isBusy() {
		t.Fatal("the stop still waits, and the receipt is answered")
	}
}

func TestInbox_LV12_AWordOfAnotherMailboxHoldsThereAndOwesOneRead(t *testing.T) {
	t.Parallel()
	inTwo := func(t *testing.T) *inboxCase {
		t.Helper()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.confirms()
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.page(pageWith(storeTwo, 0))
		w.beats(boxBeat{store: storeOne})
		w.pump()
		w.livesAs(0, 1, "another", storeTwo)
		w.receipt, w.calls = nil, nil
		return w
	}
	t.Run("the server of the page is behind", func(t *testing.T) {
		t.Parallel()
		w := inTwo(t)
		w.page(pageWith(storeTwo, 0))
		w.sees("mail after=map[ses_a:0] reach=0", "")
		w.page(pageWith(storeTwo, 0))
		w.after(time.Minute)
		w.sees("mail after=map[ses_a:0] reach=0", "")
		w.beats(boxBeat{store: storeTwo, newest: 1})
		w.pump()
		w.page(pageWith(storeTwo, 1, numbered(1, "another")))
		w.hears("another")
	})
	t.Run("the page has gone past the number", func(t *testing.T) {
		t.Parallel()
		w := inTwo(t)
		w.page(pageWith(storeTwo, 3))
		w.namesNoPlaceFrom(1)
		w.sees("mail after=map[] reach=3", "")
		w.page(pageWith(storeTwo, 3, numbered(1, "another")))
		w.hears("another")
	})
}

func TestInbox_LV11_TheLateEntryOfAGapHoldsNoPlace(t *testing.T) {
	t.Parallel()
	entry := func(seq uint64, store string, w *inboxCase) {
		w.b.live(liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: store, before: seq - 1, list: w.b.first, isGap: true}, copyOf(seq), w.now)
		w.pump()
	}
	t.Run("in the present mailbox", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(5))
		w.receiptIsRefused(1000)
		w.receipt, w.calls = nil, nil
		entry(3, storeOne, w)
		w.after(time.Second)
		w.sees("receipt 5 gaps=0", "")
	})
	t.Run("in the next one", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.confirms()
		w.reconnect()
		entry(2, storeTwo, w)
		w.receipt, w.calls = nil, nil
		w.page(pageWith(storeTwo, 3))
		w.sees("mail after=map[ses_a:3] reach=0; receipt 3 gaps=0", "")
	})
}

func TestInbox_RI2_TheReadForALateCopyWaitsForTheOneThatIsOut(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(5))
	w.receiptIsRefused(60_000)
	w.b.hears(6)
	w.pump()
	w.calls = nil
	w.after(time.Second)
	w.live(1, 2)
	w.after(4*time.Second - time.Nanosecond)
	w.sees("", "")
	w.page(pageOf(6, 6))
	w.sees("mail after=map[] reach=6", "")
	w.page(pageOf(6, 2, 6))
	w.hears("copy 2; copy 6")
}

func TestInbox_RC7_ARefusedMessageThatComesLiveUnderAHigherNumberIsNotGivenAgain(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		body string
		word boxWord
	}{
		"the host refuses it": {judgeBody, boxNever},
		"it cannot be read":   {"{", boxHandled},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.b.limits.judge = mailJudge(me, nil)
			x := judgeCopy(41)
			x.Body = run.body
			p := pageOf(41)
			p.Copies = []native.SessionMailCopy{x}
			w.page(p)
			w.says(41, run.word)
			w.endsRefusal(41)
			w.confirms()
			w.receipt, w.refusals = nil, nil
			w.livesAs(41, 43, x.MessageID, storeOne)
			w.hears("copy 41")
			w.receiptNames(map[string]spot{me: spotOf(43)})
			if len(w.refusals) != 0 {
				t.Fatalf("the refusals %+v go again, and the service has answered", w.refusals)
			}
		})
	}
}
