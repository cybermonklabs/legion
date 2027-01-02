package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (w *coreCase) hostGives() {
	w.t.Helper()
	w.disk.changes = []followChange{{topic: topicA, number: 30, id: "host-a", since: w.now}}
	w.c.list.hostList(slices.Clone(w.disk.changes), true, w.now)
	w.pump()
}

func (w *coreCase) recovers() {
	w.t.Helper()
	isRemembered := w.list.Base != nil
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
	if !w.disk.list.wasAsked {
		if w.save == nil || !w.save.listWasAsked || w.list != nil || w.c.list.asksHost {
			w.t.Fatalf("the host is to save %+v and %+v goes, want the mark first", w.save, w.list)
		}
		w.persist()
	}
	if !isRemembered {
		w.hostGives()
	}
	if w.list == nil || !w.list.Start || !w.list.Whole || !slices.Equal(w.list.Add, []string{topicA}) {
		w.t.Fatalf("the call is %+v, want the whole list with a start", w.list)
	}
}

func (w *coreCase) gapIsSaved(want native.SessionMailPageGap) {
	w.t.Helper()
	if w.save == nil || w.save.gap == nil || *w.save.gap != want || !w.save.followsSlept || !w.save.listAskIsOver {
		w.t.Fatalf("the host is to save %+v, want the list with the gap and the end of the mark", w.save)
	}
}

func (w *coreCase) isReadToTheEnd() {
	w.t.Helper()
	if w.save == nil || !w.save.listAskIsOver || w.save.list != nil || w.save.gap != nil || !w.disk.list.wasAsked {
		w.t.Fatalf("the host is to save %+v, want the end of the mark alone", w.save)
	}
	w.persist()
}

func (w *coreCase) laterGapNamesNoTopics() {
	w.t.Helper()
	if w.save != nil || w.disk.list.wasAsked {
		w.t.Fatalf("the host is to save %+v and has the mark %t, want neither", w.save, w.disk.list.wasAsked)
	}
	later, given := caseGap(9), len(w.given)
	w.hears(w.c.box.number.Seq + 1)
	w.page(coreGapPage(w.c.box.number.Seq, later))
	if len(w.given) != given+1 || w.given[given].key != gapKey(later.GapID) || w.given[given].slept {
		w.t.Fatalf("the host has got %+v, want the later gap without the topics of the recovery", w.given[given:])
	}
}

func TestMailCore_FO5_APageGapHasTheMarkAfterACrash(t *testing.T) {
	t.Parallel()
	for _, saved := range []followRecord{{}, coreSaved(90)} {
		t.Run(fmt.Sprint("remembered ", saved.at != nil), func(t *testing.T) {
			w := newCoreCase(t, saved)
			w.recovers()
			w.answer(coreList(native.SessionListStatusStored, 100))
			w.persist()
			if !w.disk.list.wasAsked {
				t.Fatal("the save of a list without a gap ends the mark")
			}
			w.starts()
			w.answer(coreList(native.SessionListStatusStored, 110))
			w.persist()
			gap := caseGap(1)
			w.page(coreGapPage(0, gap))
			w.hasGiven(gapKey(gap.GapID))
			if !w.given[0].slept || *w.given[0].gap != gap {
				t.Fatalf("the host has got %+v, want the gap as it came, with the topics", w.given[0])
			}
			if w.save != nil {
				t.Fatalf("the host is to save %+v before it has saved the gap", w.save)
			}
			w.handles(gapKey(gap.GapID))
			w.confirmReceipt()
			w.isReadToTheEnd()
			w.laterGapNamesNoTopics()
		})
	}
}

func TestMailCore_FO5_APageWithoutAGapEndsTheMark(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprint("the save fails ", fails), func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.recovers()
			w.answer(coreList(native.SessionListStatusStored, 100))
			w.persist()
			w.page(pageOf(0))
			if fails {
				w.cannotSave()
				gap := caseGap(8)
				w.hears(1)
				w.page(coreGapPage(1, gap))
				w.passes(5 * time.Second)
				if w.save != nil || len(w.given) != 1 || !w.given[0].slept {
					t.Fatalf("the host has got %+v and is to save %+v, want the gap with the topics before the end of the mark", w.given, w.save)
				}
				w.handles(gapKey(gap.GapID))
			}
			w.isReadToTheEnd()
			w.laterGapNamesNoTopics()
		})
	}
}

func TestMailCore_FO5_ARecoveryReadsAtOnceWithNothingUnread(t *testing.T) {
	t.Parallel()
	for _, open := range []uint64{0, 2} {
		for _, isTaken := range []bool{true, false} {
			t.Run(fmt.Sprintf("%d open, the whole list is taken %t", open, isTaken), func(t *testing.T) {
				t.Parallel()
				w := signedCore(t)
				if open != 0 {
					w.hears(open)
					w.page(pageOf(open, 1, 2))
				}
				w.passes(time.Minute)
				before := len(w.reads)
				w.follows(topicB)
				w.recovers()
				if isTaken {
					w.answer(coreList(native.SessionListStatusStored, 120))
				} else {
					w.answer(coreList(native.SessionListStatusChanged, 120))
					w.hostGives()
					w.persist()
					if len(w.reads) != before || w.list == nil || !w.list.Start {
						t.Fatalf("%d reads and %+v go, want the sign-in alone", len(w.reads)-before, w.list)
					}
					w.answer(coreList(native.SessionListStatusStored, 121))
				}
				if len(w.reads) != before+1 {
					t.Fatalf("%d reads go once the recovery's sign-in is stored, want one", len(w.reads)-before)
				}
				for tries := 1; tries < 4; tries++ {
					w.passes(30 * time.Second)
					if len(w.reads) != before+1+tries {
						t.Fatalf("%d reads have gone after %d without an answer, want one more", len(w.reads)-before, tries)
					}
				}
				w.persist()
				w.page(pageOf(open))
				w.isReadToTheEnd()
				w.passes(time.Hour)
				if w.save != nil || len(w.reads) != before+4 {
					t.Fatalf("the host is to save %+v, and %d reads have gone, want no more", w.save, len(w.reads)-before)
				}
			})
		}
	}
}

func TestMailCore_FO5_AGapDroppedFromAFullRowLetsALaterPageEndTheMark(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(2)
	w.page(pageOf(2, 1, 2))
	w.follows(topicB)
	w.recovers()
	w.answer(coreList(native.SessionListStatusStored, 120))
	w.persist()
	w.page(coreGapPage(2, caseGap(1)))
	w.hasGiven(nameOf(1), nameOf(2))
	w.reconnects("ours")
	w.page(pageOf(2))
	if w.save == nil || !w.save.listAskIsOver {
		t.Fatalf("the host is to save %+v, want the end of the mark", w.save)
	}
	w.persist()
	w.handles(nameOf(1))
	w.laterGapNamesNoTopics()
}

func TestMailCore_FO5_AnEarlierGapsSaveEndsNoLaterRecovery(t *testing.T) {
	t.Parallel()
	saved := coreSaved(90)
	saved.wasAsked = true
	w := newCoreCase(t, saved)
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	old, gap := caseGap(1), caseGap(2)
	w.page(coreGapPage(0, old))
	w.follows(topicB)
	w.recovers()
	w.handles(gapKey(old.GapID))
	if !w.disk.list.wasAsked || w.save != nil {
		t.Fatalf("the host is to save %+v and has the mark %t, want the mark alone", w.save, w.disk.list.wasAsked)
	}
	w.starts()
	r := coreList(native.SessionListStatusChanged, 120)
	r.Gap = &gap
	w.answer(r)
	w.gapIsSaved(gap)
}

func TestMailCore_FO29_APageFromBeforeTheSignInCountsForNothing(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"while the mark is saved", "while the host gives its list", "while the list is saved", "after the sign-in"} {
		t.Run(when, func(t *testing.T) {
			w := signedCore(t)
			w.hears(3)
			early := w.read.number
			w.follows(topicB)
			r := native.SessionListResult{Status: native.SessionListStatusNoList}
			if when == "while the host gives its list" {
				r.CameBy = 7
			}
			w.answer(r)
			arrives := func() {
				w.pageOf(early, coreGapPage(3, caseGap(1), 1, 2, 3))
				if len(w.given) != 0 || w.c.box.number.Seq != 0 || len(w.receipts) != 0 {
					t.Fatalf("the early page brings the host %+v, moves the number to %d and sends %+v", w.given, w.c.box.number.Seq, w.receipts)
				}
			}
			switch when {
			case "while the mark is saved":
				arrives()
				w.persist()
			case "while the host gives its list":
				w.persist()
				arrives()
				w.hostGives()
			default:
				w.persist()
			}
			w.answer(coreList(native.SessionListStatusStored, 120))
			if when == "while the list is saved" {
				arrives()
			}
			w.persist()
			if when == "after the sign-in" {
				arrives()
			}
			gap := caseGap(1)
			w.page(coreGapPage(3, gap, 1, 2, 3))
			w.handles(gapKey(gap.GapID))
			w.handles(nameOf(1))
			w.hasGiven(gapKey(gap.GapID), nameOf(1), nameOf(2), nameOf(3))
			if !w.given[0].slept {
				t.Fatal("the gap of the first page after the sign-in has no topics")
			}
		})
	}
}

func TestMailCore_FO29_ARestoredTopicItsGapAndTheMarkAreOneSaveBeforeTheSignIn(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.recovers()
	gap := caseGap(1)
	r := coreList(native.SessionListStatusChanged, 80)
	r.List.LogID, r.List.Topics, r.Gap = logTwo, nil, &gap
	w.answer(r)
	w.hostGives()
	w.gapIsSaved(gap)
	if w.save.takenOn[topicA] != changedElsewhere || len(w.save.takenOff) != 0 {
		t.Fatalf("the host hears of %q and %q, want A taken on again", w.save.takenOn, w.save.takenOff)
	}
	w.cannotSave()
	w.passes(5 * time.Second)
	w.gapIsSaved(gap)
	if w.list != nil || w.read != nil || !w.disk.list.wasAsked || *w.disk.list.at != listAt(90) {
		t.Fatalf("before the save %+v and %+v go, and the host keeps %+v", w.list, w.read, w.disk.list)
	}
	w.persist()
	if w.list == nil || !w.list.Start || w.list.Base.LogID != logTwo || len(w.list.Add) != 0 || w.read != nil {
		t.Fatalf("after the save %+v and %+v go, want the sign-in on the new list alone", w.list, w.read)
	}
	r = coreList(native.SessionListStatusStored, 81)
	r.List.LogID = logTwo
	w.answer(r)
	if w.read == nil || w.list == nil || !slices.Equal(w.list.Add, []string{topicA}) {
		t.Fatalf("after the sign-in %+v and %+v go, want a read and the follow of A", w.read, w.list)
	}
}

func TestMailCore_FO30_TheGapOfAnAnswerIsSavedWithItsList(t *testing.T) {
	t.Parallel()
	for _, saves := range []bool{false, true} {
		t.Run(fmt.Sprint("the host saves ", saves), func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.recovers()
			gap := caseGap(1)
			gap.OpenStart = true
			r := coreList(native.SessionListStatusStored, 100)
			r.List.Topics, r.Gap, r.Later = nil, &gap, &native.SessionTopicsLater{Topics: []string{topicA}, RetryAfterMs: 30_000}
			w.answer(r)
			w.gapIsSaved(gap)
			w.cannotSave()
			w.page(coreGapPage(1, gap, 1))
			w.hasGiven(nameOf(1))
			w.handles(nameOf(1))
			if r := w.receipts[len(w.receipts)-1]; len(r.Gaps) != 0 {
				t.Fatalf("the receipt %+v names the gap before its save", r)
			}
			w.passes(5 * time.Second)
			w.gapIsSaved(gap)
			if !saves {
				w.starts()
				if *w.list.Base != listAt(90) || !w.disk.list.wasAsked || len(w.disk.gaps)+len(w.disk.changes) != 0 {
					t.Fatalf("without the save the host keeps %+v, and the start names %+v", w.disk, w.list.Base)
				}
				return
			}
			w.persist()
			w.confirmReceipt()
			if r := w.receipts[len(w.receipts)-1]; !slices.Equal(r.Gaps, idsOf(gap)) {
				t.Fatalf("after the save the receipt is %+v, want one with the gap", r)
			}
			w.now = at("10:10:00")
			w.starts()
			if *w.list.Base != listAt(100) || w.disk.list.wasAsked || !slices.Equal(w.disk.gaps, []native.SessionMailPageGap{gap}) {
				t.Fatalf("after the save the host keeps %+v, and the start names %+v", w.disk, w.list.Base)
			}
			w.answer(coreList(native.SessionListStatusStored, 110))
			if w.list == nil || !slices.Equal(w.list.Add, []string{topicA}) {
				t.Fatalf("after the start %+v goes, want the follow that was put off", w.list)
			}
		})
	}
}

func TestMailCore_FO30_NoHeartbeatReadsForAGapThatWaitsForItsSave(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.follows(topicB)
	gap := caseGap(1)
	r := coreList(native.SessionListStatusChanged, 120)
	r.Gap = &gap
	w.answer(r)
	w.beat(listAt(120), at("10:03:00"), true, true)
	if w.read != nil {
		t.Fatalf("the heartbeat starts the read %+v for a gap that the host has", w.read)
	}
	w.hears(1)
	if w.read == nil {
		t.Fatal("no read goes for a copy while the gap waits")
	}
}

func TestMailCore_FO31_AnAnswerWarnsOnceAlthoughAPageHadTheGap(t *testing.T) {
	t.Parallel()
	for _, status := range []string{native.SessionListStatusStored, native.SessionListStatusChanged} {
		t.Run(status, func(t *testing.T) {
			w := signedCore(t)
			gap := caseGap(1)
			w.hears(1)
			w.page(coreGapPage(0, gap))
			w.handles(gapKey(gap.GapID))
			w.follows(topicB)
			w.recovers()
			r := coreList(status, 120)
			r.Gap = &gap
			w.answer(r)
			w.gapIsSaved(gap)
			if status == native.SessionListStatusChanged {
				w.answer(coreList(native.SessionListStatusStored, 130))
			}
			w.cannotSave()
			w.page(coreGapPage(0, gap))
			w.hasGiven(gapKey(gap.GapID))
			if !w.disk.list.wasAsked || len(w.receipts) != 1 {
				t.Fatalf("the page ends the mark or sends %+v before the save", w.receipts)
			}
			w.passes(5 * time.Second)
			if len(w.receipts) != 1 {
				t.Fatalf("the receipts %+v confirm the gap again before its list is saved", w.receipts[1:])
			}
			w.persist()
			if len(w.receipts) != 2 || !slices.Equal(w.receipts[1].Gaps, idsOf(gap)) {
				t.Fatalf("after the save the receipts are %+v, want one more with the gap", w.receipts[1:])
			}
			w.confirmReceipt()
			if status == native.SessionListStatusChanged {
				w.persist()
			}
			w.laterGapNamesNoTopics()
		})
	}
}

func TestMailCore_FO31_AFirstPageWithASavedGapEndsTheMark(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	gap := caseGap(1)
	w.hears(1)
	w.page(coreGapPage(0, gap))
	w.handles(gapKey(gap.GapID))
	w.follows(topicB)
	w.recovers()
	w.answer(coreList(native.SessionListStatusStored, 120))
	w.persist()
	w.page(coreGapPage(1, gap))
	if w.save == nil || !w.save.listAskIsOver {
		t.Fatalf("the host is to save %+v, want the end of the mark", w.save)
	}
	w.persist()
	w.hasGiven(gapKey(gap.GapID))
	w.laterGapNamesNoTopics()
}

func TestMailCore_FO31_TheSameListTwiceWarnsOnce(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	gap := caseGap(1)
	for range 2 {
		w.follows(topicB)
		r := coreList(native.SessionListStatusChanged, 120)
		r.Gap, r.Lacks = &gap, lacking(false, "P")
		w.answer(r)
		w.passes(5 * time.Second)
	}
	w.savesMissing(120, coverageWord{"P", at("10:00:00"), at("10:00:00")})
	w.persist()
	w.savesMissing(120)
	if w.save.gap != nil {
		t.Fatalf("the same list brings its gap again: %+v", w.save.gap)
	}
	w.persist()
	if w.c.lost.waits() {
		t.Fatal("a coverage answer remains after the last list save")
	}
}

func TestMailCore_GP8_AListAndItsGapAreSavedTogetherOrNotAtAll(t *testing.T) {
	t.Parallel()
	for _, saves := range []bool{false, true} {
		t.Run(fmt.Sprint("the host saves ", saves), func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			gap := caseGap(1_798_387_190_000)
			gap.OpenStart = true
			r := coreList(native.SessionListStatusChanged, 120)
			r.Gap = &gap
			w.answer(r)
			wantList, wantGaps := listAt(90), []native.SessionMailPageGap(nil)
			if saves {
				w.persist()
				wantList, wantGaps = listAt(120), []native.SessionMailPageGap{gap}
			}
			w.now = w.now.Add(8 * 24 * time.Hour)
			w.starts()
			if *w.list.Base != wantList || *w.disk.list.at != wantList || !slices.Equal(w.disk.gaps, wantGaps) {
				t.Fatalf("the host keeps %+v and the start names %+v, want list %+v with the gaps %+v", w.disk, w.list.Base, wantList, wantGaps)
			}
			w.isConfirmedAt(time.Time{})
		})
	}
}
