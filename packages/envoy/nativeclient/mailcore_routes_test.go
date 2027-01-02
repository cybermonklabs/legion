package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func coreLive(seq uint64, list listNumber) (liveCopy, native.SessionMailCopy) {
	whole := copyOf(seq)
	whole.LogID, whole.ListSeq, whole.Kind = list.logID, list.seq, native.SessionMailCopyKindMessage
	at := spot{Seq: seq, LogID: list.logID, LogSeq: whole.LogSeq}
	return liveCopy{seenCopy: seenCopy{at, whole.MessageID}, store: storeOne, before: seq - 1, list: list}, whole
}

func signedCoreAt(t *testing.T, seq uint64) *coreCase {
	t.Helper()
	w := signedCore(t)
	w.hears(seq)
	w.page(pageOf(seq))
	w.confirmReceipt()
	return w
}

func (w *coreCase) mailSaysNoList() {
	w.t.Helper()
	number := w.read.number
	w.read = nil
	answer := native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalNoList}}
	if err := w.c.paged(number, &answer, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.pump()
}

func TestMailCore_LO3_ALiveCopyOfAnotherLogStartsASignIn(t *testing.T) {
	t.Parallel()
	w := signedCoreAt(t, 40)
	lists, reads := len(w.lists), len(w.reads)
	l, whole := coreLive(41, listNumber{logTwo, 100})
	w.c.live(l, whole, w.now)
	w.pump()
	if len(w.lists) != lists+1 || w.list == nil || !w.list.Start || w.list.Whole || w.list.Base != nil || w.read != nil {
		t.Fatalf("after the copy %+v and %+v go, want one sign-in without a base", w.list, w.read)
	}
	r := coreList(native.SessionListStatusStored, 80)
	r.List.LogID = logTwo
	w.answer(r)
	if len(w.reads) != reads+1 || w.read == nil || len(w.read.request.After) != 0 {
		t.Fatalf("after the sign-in the reads are %+v, want one from the start", w.reads[reads:])
	}
	p := pageOf(41, 41)
	p.LogID, p.Copies[0].LogID, p.Through[me] = logTwo, logTwo, spot{Seq: 41, LogID: logTwo, LogSeq: 4100}
	w.page(p)
	w.hasGiven(nameOf(41))
}

func TestMailCore_LO3_ALogThatWasLeftCountsAgainOnceAnAnswerNamesIt(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		names     func(w *coreCase, page func(seq uint64, log string))
		signsIn   bool
		isPresent bool
	}{
		"the page names the present log": {func(_ *coreCase, page func(uint64, string)) { page(42, logTwo) }, false, false},
		"the page names the left log":    {func(_ *coreCase, page func(uint64, string)) { page(42, logOne) }, true, false},
		"a heartbeat names the present log": {func(w *coreCase, _ func(uint64, string)) {
			w.beat(native.SessionListBase{LogID: logTwo, ListSeq: 80, Write: callID(80)}, w.now, true, false)
		}, false, false},
		"a heartbeat names the left log": {func(w *coreCase, _ func(uint64, string)) {
			w.beat(listAt(101), w.now, true, false)
		}, true, false},
		"a list is answered while the page is on its way": {func(w *coreCase, page func(uint64, string)) {
			w.follows(topicB)
			r := coreList(native.SessionListStatusStored, 81)
			r.List.LogID, r.List.Topics = logTwo, []string{topicA, topicB}
			w.answer(r)
			page(42, logOne)
		}, false, false},
		"the page names the left log, and no copy of it has come": {func(_ *coreCase, page func(uint64, string)) { page(43, logOne) }, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCoreAt(t, 40)
			page := func(seq uint64, log string) {
				p := pageOf(seq, seq)
				p.LogID, p.Copies[0].LogID, p.Through[me] = log, log, spot{Seq: seq, LogID: log, LogSeq: 100 * seq}
				w.page(p)
			}
			comes := func(seq uint64, log string) {
				l, whole := coreLive(seq, listNumber{log, 100})
				w.c.live(l, whole, w.now)
				w.pump()
			}
			comes(41, logTwo)
			r := coreList(native.SessionListStatusStored, 80)
			r.List.LogID = logTwo
			w.answer(r)
			page(41, logTwo)
			lists, reads := len(w.lists), len(w.reads)
			if run.isPresent {
				comes(43, logTwo)
			} else {
				comes(42, logOne)
			}
			if len(w.lists) != lists || len(w.reads) != reads+1 {
				t.Fatalf("after the copy %+v and %+v go, want one read alone", w.lists[lists:], w.reads[reads:])
			}
			run.names(w, page)
			signIns := 0
			for _, q := range w.lists[lists:] {
				if q.Start && q.Base == nil {
					signIns++
				}
			}
			if want := map[bool]int{true: 1}[run.signsIn]; signIns != want {
				t.Fatalf("%d sign-ins without a base go among %+v, want %d", signIns, w.lists[lists:], want)
			}
			if !run.signsIn {
				return
			}
			w.answer(coreList(native.SessionListStatusStored, 105))
			page(42, logOne)
			w.handles(nameOf(41))
			w.handles(nameOf(42))
			reads = len(w.reads)
			l, whole := coreLive(43, listNumber{logOne, 105})
			w.c.live(l, whole, w.now)
			w.pump()
			if len(w.reads) != reads || !slices.ContainsFunc(w.given, func(i boxItem) bool { return i.key == nameOf(43) }) {
				t.Fatalf("after the sign-in %+v goes for the next live copy and the host has %+v, want the copy without a read", w.reads[reads:], w.given)
			}
		})
	}
}

func TestMailCore_LO3_WhatSaysNothingOfTheLogStartsNoSignIn(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		seq   uint64
		does  func(w *coreCase, l *liveCopy, whole *native.SessionMailCopy)
		reads bool
	}{
		{"the entry of a gap", 41, func(_ *coreCase, l *liveCopy, whole *native.SessionMailCopy) {
			*l, *whole = liveCopy{seenCopy: seenCopy{spot: spot{Seq: 41}}, store: storeOne, isGap: true}, native.SessionMailCopy{}
		}, true},
		{"a bad list number", 41, func(_ *coreCase, l *liveCopy, _ *native.SessionMailCopy) { l.list.seq = 0 }, true},
		{"a bad kind", 41, func(_ *coreCase, _ *liveCopy, whole *native.SessionMailCopy) { whole.Kind = "" }, true},
		{"another mailbox", 41, func(_ *coreCase, l *liveCopy, _ *native.SessionMailCopy) { l.store = storeTwo }, true},
		{"a copy that a page has passed", 40, func(*coreCase, *liveCopy, *native.SessionMailCopy) {}, true},
		{"a closed connection", 41, func(w *coreCase, _ *liveCopy, _ *native.SessionMailCopy) { w.c.disconnect() }, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := signedCoreAt(t, 40)
			lists := len(w.lists)
			l, whole := coreLive(run.seq, listNumber{logTwo, 100})
			run.does(w, &l, &whole)
			w.c.live(l, whole, w.now)
			w.pump()
			if len(w.lists) != lists || (w.read != nil) != run.reads {
				t.Fatalf("%+v and the read %+v go, want no list and a read %t", w.lists[lists:], w.read, run.reads)
			}
			w.hasGiven()
		})
	}
}

func TestMailCore_LV8_ABadKindUnderTheRightListIsReadAgain(t *testing.T) {
	t.Parallel()
	w := signedCoreAt(t, 40)
	l, whole := coreLive(41, listNumber{logOne, 100})
	whole.Kind = ""
	w.c.live(l, whole, w.now)
	w.pump()
	w.hasGiven()
	if w.read == nil || w.read.request.Reach != 41 {
		t.Fatalf("the read is %+v, want one that reaches 41", w.read)
	}
}

func TestMailCore_LO11_NoLowerListLowersTheFirstOne(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		status  string
		seq     uint64
		isGiven bool
	}{
		{native.SessionListStatusStored, 80, false},
		{native.SessionListStatusStored, 99, false},
		{native.SessionListStatusStored, 100, true},
		{native.SessionListStatusChanged, 80, false},
		{native.SessionListStatusChanged, 99, false},
		{native.SessionListStatusChanged, 100, true},
	} {
		t.Run(fmt.Sprint(run.status, " 80, a copy by ", run.seq), func(t *testing.T) {
			w := signedCoreAt(t, 40)
			w.follows(topicB)
			w.answer(coreList(run.status, 80))
			if run.status == native.SessionListStatusChanged {
				w.c.list.hostList([]followChange{{topic: topicA, number: 30, id: "host-a", since: w.now}}, true, w.now)
				w.pump()
			}
			l, whole := coreLive(41, listNumber{logOne, run.seq})
			w.c.live(l, whole, w.now)
			w.pump()
			if (len(w.given) == 1) != run.isGiven || (w.read == nil) != run.isGiven {
				t.Fatalf("the host has got %+v and the read %+v goes, want the copy at once %t", w.given, w.read, run.isGiven)
			}
		})
	}
}

func TestMailCore_FO23_NewRightsStateTheListWithoutAnotherToken(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.c.disconnect()
	w.c.list.wishes(topicB, false, false, w.now)
	w.connects("fresh")
	if w.tokens != 0 || w.list == nil || w.list.Start || len(w.list.Add) != 0 || w.read != nil {
		t.Fatalf("%d tokens are asked for, %+v and %+v go, want the rights alone", w.tokens, w.list, w.read)
	}
	w.answer(coreList(native.SessionListStatusStored, 110))
	if w.read == nil || w.list == nil || !slices.Equal(w.list.Add, []string{topicB}) {
		t.Fatalf("after the list %+v and %+v go, want a read and the follow of B", w.read, w.list)
	}
}

func TestMailCore_FO10_TheMailHasNoListForAMinute(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	for n, pause := range []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second, 30 * time.Second} {
		w.mailSaysNoList()
		w.passes(pause - time.Second)
		if w.list != nil || w.read != nil {
			t.Fatalf("%+v and %+v go before %s are over", w.list, w.read, pause)
		}
		w.passes(time.Second)
		if w.list == nil {
			t.Fatalf("no list goes after %s", pause)
		}
		w.answer(coreList(native.SessionListStatusStored, 101+uint64(n)))
		w.persist()
	}
	w.page(pageOf(1, 1))
	w.hasGiven(nameOf(1))
	w.hears(2)
	w.mailSaysNoList()
	w.passes(5 * time.Second)
	if w.list == nil {
		t.Fatal("after a page the pause does not begin at 5 seconds again")
	}
}

func TestMailCore_RD3_AFullRecordPageIsNoFirstPage(t *testing.T) {
	t.Parallel()
	saved := coreSaved(90)
	saved.wasAsked = true
	w := newCoreCase(t, saved)
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	gap := caseGap(1)
	p := coreGapPage(3, gap, 1, 2, 3)
	p.GapsFull, p.RetryAfterMs = true, 1000
	w.page(p)
	w.hasGiven(gapKey(gap.GapID))
	if !w.given[0].slept || w.save != nil || w.c.box.number.Seq != 0 {
		t.Fatalf("the page gives %+v, saves %+v and moves the number to %d", w.given[0], w.save, w.c.box.number.Seq)
	}
	w.passes(time.Second)
	w.page(pageOf(0))
	if w.save != nil {
		t.Fatalf("the host is to save %+v before it has saved the gap", w.save)
	}
	w.handles(gapKey(gap.GapID))
	w.isReadToTheEnd()
}

func TestMailCore_RI1_RightsThatChangeThereAndBack(t *testing.T) {
	t.Parallel()
	t.Run("a list has gone out under the narrower rights", func(t *testing.T) {
		t.Parallel()
		w := signedCore(t)
		lists := len(w.lists)
		w.reconnects("narrower")
		if len(w.lists) != lists+1 {
			t.Fatalf("%d lists go under the narrower rights, want one", len(w.lists)-lists)
		}
		w.reconnects("ours")
		if len(w.lists) != lists+2 || w.read != nil {
			t.Fatalf("%d lists go and the read %+v is out, want one more list before any read", len(w.lists)-lists, w.read)
		}
	})
	t.Run("no connection has stood under the narrower rights", func(t *testing.T) {
		t.Parallel()
		w := signedCore(t)
		lists := len(w.lists)
		w.reconnects("ours")
		if len(w.lists) != lists || w.read == nil {
			t.Fatalf("%d lists go and the read %+v is out, want a read alone", len(w.lists)-lists, w.read)
		}
	})
	t.Run("a sign-in was owed before", func(t *testing.T) {
		t.Parallel()
		w := newCoreCase(t, coreSaved(90))
		for _, context := range []string{"narrower", "ours"} {
			w.reconnects(context)
			if w.list == nil || !w.list.Start || w.read != nil {
				t.Fatalf("under %q goes the list %+v and the read %+v, want the sign-in alone", context, w.list, w.read)
			}
		}
	})
}

func TestMailCore_FO24_NoConnectionEndsAPauseAfterChanged(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		changes          int
		context          string
		isRenewed, waits bool
	}{
		"the token for the first changed, the same rights":    {1, "ours", true, false},
		"the token for the first changed, other rights":       {1, "narrow", true, false},
		"the token for a later changed, the same rights":      {3, "ours", true, true},
		"the token for a later changed, other rights":         {3, "narrow", true, true},
		"the host has new rights, and no token was asked for": {0, "narrow", true, false},
		"the connection breaks, and no token was asked for":   {0, "ours", false, false},
		"the connection breaks while the token is on its way": {3, "ours", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			at := listAt(120)
			w.c.beats(followBeat{list: listNumber{at.LogID, at.ListSeq}, write: at.Write, answers: w.c.list.answers, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: 1}, w.now)
			w.pump()
			theirs := func(seq uint64) native.SessionListResult {
				a := coreList(native.SessionListStatusChanged, seq)
				a.ContextID = fmt.Sprint("theirs ", seq)
				return a
			}
			for seq := uint64(120); seq < 120+uint64(run.changes); seq++ {
				for w.list == nil {
					if w.c.list.tokenAsked {
						w.c.list.renewed("ours", w.now)
					} else {
						w.now = w.c.wake(w.now)
					}
					w.pump()
				}
				w.answer(theirs(seq))
				if w.save != nil {
					w.persist()
				}
			}
			if w.c.list.tokenAsked != (run.changes > 0) {
				t.Fatalf("a token is asked for %t after %d changed", w.c.list.tokenAsked, run.changes)
			}
			w.list = nil
			w.c.disconnect()
			w.c.connect(run.context, holding([]string{"P", "Q"}), run.isRenewed, w.now)
			w.pump()
			if waits := w.list == nil; waits != run.waits {
				t.Fatalf("on the new connection %+v goes, want the list to wait %t", w.list, run.waits)
			}
		})
	}
}

func TestMailCore_RI1_ATokenThatNobodyAskedForBringsNoList(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.list = nil
	w.c.disconnect()
	w.c.connect("ours", holding([]string{"P", "Q"}), true, w.now)
	w.pump()
	if w.list != nil {
		t.Fatalf("under the same rights %+v goes for a token that nobody asked for", w.list)
	}
}
