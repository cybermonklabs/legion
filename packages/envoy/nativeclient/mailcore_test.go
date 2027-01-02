package nativeclient

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

type coreRead struct {
	number  uint64
	request native.SessionMailRequest
}

type coreDisk struct {
	list    followRecord
	changes []followChange
	record  string
	missing []coverageWord
	gaps    []native.SessionMailPageGap
}

type coreCase struct {
	t        *testing.T
	c        *mailCore
	now      time.Time
	disk     coreDisk
	list     *native.SessionListRequest
	read     *coreRead
	save     *mailSave
	tokens   int
	gone     []string
	projects []string
	lists    []native.SessionListRequest
	reads    []coreRead
	receipts []native.SessionReceiptRequest
	given    []boxItem
}

func coreSaved(seq uint64) followRecord {
	base := listAt(seq)
	return followRecord{followed: followed{at: &base, topics: []string{topicA}}}
}

func coreList(status string, seq uint64) native.SessionListResult {
	return native.SessionListResult{Status: status, ContextID: "ours", List: &native.SessionList{SessionListBase: listAt(seq), ListID: fmt.Sprint("list-", seq), Topics: []string{topicA}}}
}

func coreGapPage(through uint64, gap native.SessionMailPageGap, seqs ...uint64) native.SessionMailPage {
	p := pageOf(through, seqs...)
	p.Gaps = []native.SessionMailPageGap{gap}
	return p
}

func newCoreCase(t *testing.T, saved followRecord) *coreCase {
	t.Helper()
	w := &coreCase{t: t, now: at("10:00:00"), disk: coreDisk{list: saved}}
	w.starts()
	return w
}

func signedCore(t *testing.T) *coreCase {
	t.Helper()
	w := newCoreCase(t, coreSaved(90))
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	w.page(pageOf(0))
	return w
}

func (w *coreCase) starts() {
	w.t.Helper()
	list := newFollows(me, followSearchLimits(), false, w.disk.list, slices.Clone(w.disk.changes))
	w.c = newMailCore(list, newInbox(me, searchLimits()), newCoverage(at("10:00:00"), w.disk.record))
	w.save = nil
	w.connects("ours")
}

func (w *coreCase) connects(context string) {
	w.t.Helper()
	w.list, w.read = nil, nil
	w.c.connect(context, holding(w.rights()), false, w.now)
	w.pump()
}

func (w *coreCase) rights() []string {
	if w.projects == nil {
		return []string{"P", "Q"}
	}
	return w.projects
}

func (w *coreCase) reconnects(context string) {
	w.t.Helper()
	w.c.disconnect()
	w.connects(context)
}

func (w *coreCase) pump() {
	w.t.Helper()
	for range 20 {
		due := w.c.next(w.now)
		isIdle := due.save == nil && due.list.list == nil && !due.list.token && due.box.mail == nil && due.box.receipt == nil && len(due.box.gives) == 0
		if due.save != nil {
			if w.save != nil {
				w.t.Fatalf("the host is to save %+v beside %+v", due.save, w.save)
			}
			w.save = due.save
		}
		if due.list.token {
			w.tokens++
		}
		w.gone = append(w.gone, due.gone...)
		if r := due.list.list; r != nil {
			w.list = r
			w.lists = append(w.lists, *r)
		}
		if r := due.box.mail; r != nil {
			w.read = &coreRead{w.c.box.read.number, *r}
			w.reads = append(w.reads, *w.read)
		}
		if r := due.box.receipt; r != nil {
			w.receipts = append(w.receipts, *r)
		}
		for _, g := range due.box.gives {
			w.given = append(w.given, *w.c.box.itemAt(g.key))
			w.c.box.gave(g.key, g.given, false, w.now)
		}
		if isIdle {
			return
		}
	}
	w.t.Fatal("the library finds something due without end")
}

func (w *coreCase) follows(topic string) {
	w.t.Helper()
	w.c.list.wishes(topic, false, false, w.now)
	w.pump()
}

func (w *coreCase) hears(seq uint64) {
	w.t.Helper()
	w.c.box.hears(seq)
	w.pump()
}

func (w *coreCase) answer(r native.SessionListResult) {
	w.t.Helper()
	if w.list == nil {
		w.t.Fatal("no list waits for an answer")
	}
	number := w.c.list.call.number
	w.list = nil
	w.c.listed(number, &native.SessionCallAnswer[native.SessionListResult]{RequestID: callID(number), Result: &r}, w.now)
	w.pump()
}

func (w *coreCase) page(p native.SessionMailPage) {
	w.t.Helper()
	if w.read == nil {
		w.t.Fatal("no read waits for an answer")
	}
	number := w.read.number
	w.read = nil
	w.pageOf(number, p)
}

func (w *coreCase) pageOf(number uint64, p native.SessionMailPage) {
	w.t.Helper()
	if err := w.c.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{RequestID: callID(number), Result: &p}, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.pump()
}

func (w *coreCase) persist() {
	w.t.Helper()
	if w.save == nil {
		w.t.Fatal("the host has nothing to save")
	}
	n := w.save
	w.save = nil
	if n.list != nil {
		w.disk.list.followed = *n.list
	}
	if n.listWasAsked {
		w.disk.list.wasAsked = true
	}
	if n.listAskIsOver {
		w.disk.list.wasAsked = false
	}
	if n.gap != nil {
		w.disk.gaps = append(w.disk.gaps, *n.gap)
	}
	w.disk.record, w.disk.missing = n.projectRecord, append(w.disk.missing, n.missing...)
	w.disk.changes = slices.DeleteFunc(slices.Concat(n.changes, w.disk.changes), func(c followChange) bool {
		return slices.ContainsFunc(n.answered, func(a followAnswer) bool { return a.number == c.number })
	})
	w.c.isSaved(n.number, w.now)
	w.pump()
}

func (w *coreCase) cannotSave() {
	w.t.Helper()
	if w.save == nil {
		w.t.Fatal("the host has nothing to save")
	}
	number := w.save.number
	w.save = nil
	w.c.isPutOff(number, w.now)
	w.pump()
}

func (w *coreCase) passes(d time.Duration) {
	w.t.Helper()
	w.now = w.now.Add(d)
	w.pump()
}

func (w *coreCase) handles(key string) {
	w.t.Helper()
	at := slices.IndexFunc(w.given, func(i boxItem) bool { return i.key == key })
	if at < 0 {
		w.t.Fatalf("the host has %+v, and not %s", w.given, key)
	}
	w.c.said(key, w.given[at].given, boxHandled, native.SessionRefuseReason{}, w.now)
	w.pump()
}

func (w *coreCase) confirmReceipt() {
	w.t.Helper()
	if len(w.receipts) == 0 || w.c.box.receipt.number == 0 {
		w.t.Fatal("no receipt waits for an answer")
	}
	r := w.receipts[len(w.receipts)-1]
	w.c.box.receipted(w.c.box.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{MailboxID: r.MailboxID, LogID: r.LogID, Places: r.Places}}, w.now)
	w.pump()
}

func (w *coreCase) beat(list native.SessionListBase, sent time.Time, listRead, gaps bool) {
	w.t.Helper()
	w.c.beats(
		followBeat{list: listNumber{list.LogID, list.ListSeq}, write: list.Write, answers: w.c.list.answers, listRead: listRead, gaps: gaps, sent: sent},
		boxBeat{at: sent, store: storeOne, newest: w.c.box.number.Seq, gaps: gaps, receipts: w.c.box.receipts},
		sent.Add(time.Minute),
	)
	w.pump()
}

func (w *coreCase) isConfirmedAt(want time.Time) {
	w.t.Helper()
	if list, box := w.c.list.confirmedAt(), w.c.box.nothingMissing; list != want || box != want {
		w.t.Fatalf("the list is confirmed at %s and nothing is missing at %s, want both at %s", list, box, want)
	}
}

func (w *coreCase) savesMissing(seq uint64, want ...coverageWord) {
	w.t.Helper()
	if w.save == nil || w.save.list == nil || w.save.list.at.ListSeq != seq || !slices.Equal(w.save.missing, want) {
		w.t.Fatalf("the host is to save %+v, want list %d with %+v", w.save, seq, want)
	}
}

func (w *coreCase) hasGiven(want ...string) {
	w.t.Helper()
	var keys []string
	for _, i := range w.given {
		keys = append(keys, i.key)
	}
	if !slices.Equal(keys, want) {
		w.t.Fatalf("the host has got %q, want %q", keys, want)
	}
}

func TestMailCore_FO26_EachSaveHasTheLossOfItsOwnList(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	first, second := caseGap(1), caseGap(2)
	w.now = at("10:04:00")
	r := coreList(native.SessionListStatusChanged, 110)
	r.Gap = &first
	w.answer(r)
	w.now = at("10:05:00")
	w.answer(coreList(native.SessionListStatusStored, 120))
	w.follows(topicB)
	w.now = at("10:07:00")
	r = coreList(native.SessionListStatusChanged, 130)
	r.Gap, r.Lacks = &second, lacking(true, "P")
	w.answer(r)
	w.savesMissing(110)
	w.persist()
	w.savesMissing(120)
	w.persist()
	w.savesMissing(130, coverageWord{"", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:07:00")})
}

func TestMailCore_FO26_ASignInElsewhereIsToldWithTheListThatTakesItsPlace(t *testing.T) {
	t.Parallel()
	own := coreList(native.SessionListStatusStored, 130)
	own.List.ListID = "list-120"
	for name, waiting := range map[string][]native.SessionListResult{
		"this session's list after it":  {coreList(native.SessionListStatusChanged, 120), own},
		"this session's list before it": {coreList(native.SessionListStatusStored, 120), coreList(native.SessionListStatusChanged, 130)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			w.follows(topicB)
			w.answer(coreList(native.SessionListStatusStored, 110))
			for at, r := range waiting {
				w.follows(fmt.Sprint(topicC, at))
				w.answer(r)
			}
			w.savesMissing(110)
			if w.save.signedInElsewhere {
				t.Error("the list of this session's own change says that another process has signed in")
			}
			w.persist()
			w.savesMissing(130)
			if !w.save.signedInElsewhere {
				t.Error("the list that takes the place of another process's list does not say that it has signed in")
			}
			w.persist()
			w.follows("notifications.dispatch.issue.LATER.>")
			w.answer(coreList(native.SessionListStatusStored, 140))
			w.savesMissing(140)
			if w.save.signedInElsewhere {
				t.Error("a later list says once more that another process has signed in")
			}
		})
	}
}

func TestMailCore_FO26_AFailedSaveComesAgainAsItWas(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(90))
	w.now = at("10:04:00")
	r := coreList(native.SessionListStatusChanged, 110)
	r.Lacks = lacking(false, "P")
	w.answer(r)
	failed := w.save.number
	w.cannotSave()
	w.c.isSaved(failed, w.now)
	w.now = at("10:04:01")
	r = coreList(native.SessionListStatusChanged, 120)
	r.List.Topics = []string{topicA, topicB}
	r.Lacks = lacking(false, "Q")
	w.answer(r)
	if got := w.c.wake(w.now); got != at("10:04:05") {
		t.Fatalf("the library wakes at %s, want at 10:04:05 for the save", got)
	}
	w.passes(3 * time.Second)
	if w.save != nil {
		t.Fatalf("the host is to save %+v before the pause is over", w.save)
	}
	w.passes(time.Second)
	w.savesMissing(110, coverageWord{"P", at("10:00:00"), at("10:04:00")})
	if !slices.Equal(w.save.list.topics, []string{topicA}) || w.save.projectRecord != `{"open":{},"projects":["P","Q"]}` {
		t.Fatalf("the save comes again with the topics %q and the record %s", w.save.list.topics, w.save.projectRecord)
	}
	w.persist()
	w.savesMissing(120, coverageWord{"Q", at("10:00:00"), at("10:04:01")})
	if w.save.takenOn[topicB] != ChangedElsewhere {
		t.Fatalf("the later list takes on %q, want B from elsewhere", w.save.takenOn)
	}
}

func TestMailCore_FO26_NoHeartbeatConfirmsWhileAListWaitsForItsSave(t *testing.T) {
	t.Parallel()
	for _, named := range []uint64{100, 120} {
		t.Run(fmt.Sprint(named), func(t *testing.T) {
			w := signedCore(t)
			w.beat(listAt(100), at("10:01:00"), true, false)
			w.isConfirmedAt(at("10:01:00"))
			w.follows(topicB)
			w.now = at("10:04:00")
			r := coreList(native.SessionListStatusChanged, 120)
			r.Lacks = lacking(false, "P")
			w.answer(r)
			w.cannotSave()
			w.beat(listAt(named), at("10:05:00"), true, false)
			w.isConfirmedAt(at("10:01:00"))
			w.hears(1)
			w.page(pageOf(1, 1))
			w.handles(nameOf(1))
			if len(w.receipts) == 0 || w.receipts[len(w.receipts)-1].Places[me] != spotOf(1) {
				t.Fatalf("the receipts are %+v, want one for copy 1 while the list waits", w.receipts)
			}
			w.passes(5 * time.Second)
			w.savesMissing(120, coverageWord{"P", at("10:01:00"), at("10:04:00")})
		})
	}
}

func TestMailCore_FO26_ALossOfNoListWaitsForTheNextList(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.beat(listAt(100), at("10:01:00"), true, false)
	w.follows(topicB)
	w.now = at("10:04:00")
	w.answer(native.SessionListResult{Status: native.SessionListStatusNoList, Lacks: lacking(true, "P")})
	if w.save == nil || !w.save.listWasAsked || w.save.list != nil || len(w.save.missing) != 0 || w.save.projectRecord != `{"open":{},"projects":["P","Q"]}` {
		t.Fatalf("the host is to save %+v, want the mark without the loss", w.save)
	}
	w.persist()
	w.beat(listAt(100), at("10:05:00"), true, false)
	w.isConfirmedAt(at("10:01:00"))
	w.now = at("10:07:00")
	w.answer(coreList(native.SessionListStatusStored, 120))
	w.savesMissing(120, coverageWord{"", at("10:01:00"), at("10:07:00")}, coverageWord{"P", at("10:01:00"), at("10:07:00")})
}

func TestMailCore_FO26_ALossIsToldWithoutAListToCompare(t *testing.T) {
	t.Parallel()
	for _, run := range []string{"no saved list", "a list of another stay"} {
		t.Run(run, func(t *testing.T) {
			saved := followRecord{}
			if run == "a list of another stay" {
				saved = coreSaved(90)
				saved.cameBy = 5
			}
			w := newCoreCase(t, saved)
			w.now = at("10:04:00")
			r := coreList(native.SessionListStatusChanged, 120)
			r.List.Topics, r.List.CameBy, r.Lacks = []string{topicB}, 7, lacking(false, "P")
			w.answer(r)
			w.savesMissing(120, coverageWord{"P", at("10:00:00"), at("10:04:00")})
			if len(w.save.takenOn) != 0 || len(w.save.takenOff) != 0 {
				t.Fatalf("the host hears of %q and %q, with no list to compare", w.save.takenOn, w.save.takenOff)
			}
		})
	}
}

func TestMailCore_FO26_ARestartKeepsTheStartOfTheLoss(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, followRecord{})
	w.now = at("10:00:05")
	w.answer(coreList(native.SessionListStatusStored, 100))
	w.persist()
	w.follows(topicB)
	w.now = at("10:10:00")
	r := coreList(native.SessionListStatusChanged, 120)
	r.Lacks = lacking(false, "P")
	w.answer(r)
	w.savesMissing(120, coverageWord{"P", at("10:00:00"), at("10:10:00")})
	w.cannotSave()
	w.now = at("10:20:00")
	w.starts()
	if *w.list.Base != listAt(100) || len(w.disk.missing) != 0 {
		t.Fatalf("after the failed save the host keeps %+v, and the start names %+v", w.disk, w.list.Base)
	}
	r = coreList(native.SessionListStatusChanged, 120)
	r.Lacks = lacking(false, "P")
	w.answer(r)
	w.persist()
	if !slices.Equal(w.disk.missing, []coverageWord{{"P", at("10:00:00"), at("10:20:00")}}) || *w.disk.list.at != listAt(120) {
		t.Fatalf("the host keeps %+v, want list 120 with the loss from 10:00:00", w.disk)
	}
}

func TestMailCore_FO26_UnderOtherRightsTheLossLastsToTheOwnList(t *testing.T) {
	t.Parallel()
	for _, crash := range []bool{false, true} {
		t.Run(fmt.Sprint(crash), func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.now = at("10:04:00")
			r := coreList(native.SessionListStatusChanged, 120)
			r.ContextID, r.Lacks = "theirs", lacking(true, "P")
			w.answer(r)
			w.savesMissing(120)
			w.persist()
			if w.tokens != 1 || w.list != nil {
				t.Fatalf("%d tokens are asked for and the list %+v goes, want one token first", w.tokens, w.list)
			}
			if crash {
				w.starts()
			} else {
				w.reconnects("fresh")
			}
			if w.tokens != 1 || w.list == nil || !w.list.Start || *w.list.Base != listAt(120) {
				t.Fatalf("after the new token %d are asked for and %+v goes, want the sign-in on list 120", w.tokens, w.list)
			}
			w.now = at("10:07:00")
			w.answer(coreList(native.SessionListStatusStored, 130))
			w.savesMissing(130, coverageWord{"", at("10:00:00"), at("10:07:00")}, coverageWord{"P", at("10:00:00"), at("10:07:00")})
		})
	}
}

func TestMailCore_FO26_ALossKeepsTheRightsAndTheTimeOfItsAnswer(t *testing.T) {
	t.Parallel()
	w := newCoreCase(t, coreSaved(500))
	w.now = at("10:04:00")
	r := coreList(native.SessionListStatusChanged, 100)
	r.Lacks = lacking(false, "P")
	w.answer(r)
	if w.save != nil {
		t.Fatalf("the host is to save %+v before it has given its topics", w.save)
	}
	w.now = at("10:07:00")
	w.c.disconnect()
	w.c.connect("fresh", holding([]string{"Q"}), false, w.now)
	w.hostGives()
	w.savesMissing(100, coverageWord{"P", at("10:00:00"), at("10:04:00")}, coverageWord{project: "P", since: at("10:07:00")})
}

func TestMailCore_HB11_WhatConfirmsTheList(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name           string
		saved          bool
		listRead, gaps bool
		write          string
		want           time.Time
	}{
		{"its own list", true, true, false, callID(100), at("10:03:00")},
		{"fan-out has not read it", true, false, false, callID(100), time.Time{}},
		{"a gap stands", true, true, true, callID(100), time.Time{}},
		{"another list has its number", true, true, false, callID(999), time.Time{}},
		{"the host has not saved it", false, true, false, callID(100), time.Time{}},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.answer(coreList(native.SessionListStatusStored, 100))
			if run.saved {
				w.persist()
			}
			w.page(pageOf(0))
			list := listAt(100)
			list.Write = run.write
			w.beat(list, at("10:03:00"), run.listRead, run.gaps)
			w.isConfirmedAt(run.want)
		})
	}
}

func TestMailCore_HB2_BothHalvesTakeTheSameAnswers(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	lists := len(w.lists)
	sent := at("10:03:00")
	w.c.beats(followBeat{answers: w.c.list.answers}, boxBeat{at: sent, unknown: true}, sent)
	w.pump()
	w.beat(listAt(100), sent, true, false)
	w.isConfirmedAt(time.Time{})
	w.beat(listAt(130), sent, true, false)
	if len(w.lists) != lists {
		t.Fatalf("a heartbeat that says unknown, or its second answer, starts %+v", w.lists[lists:])
	}
	w.beat(listAt(100), at("10:04:00"), true, false)
	w.isConfirmedAt(at("10:04:00"))
}

func TestMailCore_EN3_ASaveThatSucceedsAfterTheEndLeavesTheEndAlone(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.follows(topicB)
	w.answer(coreList(native.SessionListStatusChanged, 120))
	w.c.ends(w.now.Add(10*time.Second), endPauseMost)
	w.persist()
	if w.save != nil || w.list == nil || w.list.End != "list-120" {
		t.Fatalf("after the end the host is to save %+v and the call is %+v, want the end of list-120 alone", w.save, w.list)
	}
}

func TestMailCore_EN3_AFailedSaveDoesNotComeAfterTheEnd(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.follows(topicB)
	w.answer(coreList(native.SessionListStatusChanged, 120))
	w.cannotSave()
	w.c.ends(w.now.Add(10*time.Second), endPauseMost)
	w.hears(1)
	if w.read != nil {
		t.Fatalf("after the end the read %+v goes, want none", w.read)
	}
	w.passes(5 * time.Second)
	if w.save != nil || w.list == nil || w.list.End == "" {
		t.Fatalf("after the end the host is to save %+v and the call is %+v, want the end alone", w.save, w.list)
	}
}

func (w *coreCase) refuses(code string) {
	w.t.Helper()
	if w.read == nil {
		w.t.Fatal("no read waits for an answer")
	}
	number := w.read.number
	w.read = nil
	if err := w.c.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: code}}, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.pump()
}

func TestMailCore_FO23_AnotherConnectionIsNoNewToken(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.follows(topicB)
	r := coreList(native.SessionListStatusChanged, 120)
	r.ContextID = "theirs"
	w.answer(r)
	w.persist()
	if w.tokens != 1 || w.list != nil {
		t.Fatalf("%d tokens are asked for and the list %+v goes, want one token first", w.tokens, w.list)
	}
	w.reconnects("ours")
	if w.tokens != 1 || w.list != nil {
		t.Fatalf("on the next connection %d tokens are asked for and the list %+v goes, want it to wait for the token still", w.tokens, w.list)
	}
	w.c.list.renewed("ours", w.now)
	w.pump()
	if w.list == nil || len(w.list.Add) != 0 || *w.list.Base != listAt(120) {
		t.Fatalf("with the new token %+v goes, want the rights alone on list 120", w.list)
	}
	w.answer(coreList(native.SessionListStatusStored, 130))
	if w.list == nil || !slices.Equal(w.list.Add, []string{topicB}) {
		t.Fatalf("after the rights %+v goes, want the follow of B", w.list)
	}
}

func TestMailCore_RD8_ARefusedCallGoesWithTheNextHeartbeatWhateverItSaysOfTheMail(t *testing.T) {
	t.Parallel()
	for _, call := range []string{"mail", "list"} {
		t.Run(call, func(t *testing.T) {
			w := signedCore(t)
			lists, reads := len(w.lists), len(w.reads)
			if call == "mail" {
				w.hears(1)
				w.refuses(native.SessionCallRefusalBadRequest)
				reads++
			} else {
				w.follows(topicB)
				w.c.listed(w.c.list.call.number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}}, w.now)
				lists++
			}
			w.passes(80 * time.Second)
			if len(w.lists) != lists || len(w.reads) != reads {
				t.Fatalf("before the heartbeat %d lists and %d reads have gone, want %d and %d", len(w.lists), len(w.reads), lists, reads)
			}
			w.beat(listAt(100), w.now.Add(-time.Minute), true, false)
			if len(w.lists) != lists || len(w.reads) != reads {
				t.Fatalf("after the answer to an older heartbeat %d lists and %d reads have gone, want %d and %d", len(w.lists), len(w.reads), lists, reads)
			}
			w.c.beatGoes(w.now)
			w.pump()
			if got := len(w.lists) + len(w.reads); got != lists+reads+1 {
				t.Fatalf("after the heartbeat %d lists and %d reads have gone, want one %s more than %d and %d", len(w.lists), len(w.reads), call, lists, reads)
			}
		})
	}
}

func TestMailCore_LO13_AHeartbeatThatNamesTheListOnItsWayStartsNoOther(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name   string
		named  uint64
		answer native.SessionListResult
		more   bool
	}{
		{"the own list is stored", 100, coreList(native.SessionListStatusStored, 100), false},
		{"a newer one is stored meanwhile", 110, coreList(native.SessionListStatusStored, 100), true},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			w.beat(listAt(run.named), w.now, true, false)
			w.answer(run.answer)
			w.persist()
			if more := w.list != nil; more != run.more {
				t.Fatalf("after the answer %+v goes, want another list %t", w.list, run.more)
			}
		})
	}
	t.Run("another program's list is taken in", func(t *testing.T) {
		w := signedCore(t)
		w.follows(topicB)
		w.beat(listAt(120), w.now, true, false)
		w.answer(coreList(native.SessionListStatusChanged, 120))
		w.answer(coreList(native.SessionListStatusStored, 121))
		if w.list != nil {
			t.Fatalf("after the own change is stored %+v goes, want no list more", w.list)
		}
	})
}

func otherLogAt(seq uint64, answers uint64, now time.Time) followBeat {
	return followBeat{list: listNumber{logTwo, seq}, write: callID(seq), answers: answers, sent: now}
}

func TestMailCore_FO22_AHeartbeatOfAnotherLogLeavesTheStartItsSavedBase(t *testing.T) {
	t.Parallel()
	for _, tries := range []int{1, 2} {
		t.Run(fmt.Sprint(tries, " tries"), func(t *testing.T) {
			w := newCoreCase(t, coreSaved(90))
			if tries == 2 {
				w.c.listed(w.c.list.call.number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1000}}, w.now)
				w.passes(time.Second)
			}
			w.c.beats(otherLogAt(0, w.c.list.answers, w.now), boxBeat{at: w.now, store: storeOne}, w.now)
			w.pump()
			if len(w.lists) != tries {
				t.Fatalf("the lists are %+v, want no other one for the heartbeat", w.lists)
			}
			w.answer(native.SessionListResult{Status: native.SessionListStatusNoList})
			if w.save == nil || !w.save.listWasAsked {
				t.Fatalf("the host is to save %+v, want that its list was asked for", w.save)
			}
			w.persist()
			if q := w.list; q == nil || !q.Whole || !q.Start || q.Base == nil || *q.Base != listAt(90) || !slices.Equal(q.Add, []string{topicA}) || w.c.list.asksHost {
				t.Fatalf("the list %+v goes and the host is asked %t, want the saved list whole on its own base", q, w.c.list.asksHost)
			}
		})
	}
}

func TestMailCore_LO2_ARunningProgramTakesInTheListOfAnotherLog(t *testing.T) {
	t.Parallel()
	for _, names := range []bool{false, true} {
		w := signedCore(t)
		b := otherLogAt(5, w.c.list.answers, w.now)
		b.names = names
		w.c.beats(b, boxBeat{at: w.now, store: storeOne}, w.now)
		w.pump()
		if q := w.list; q == nil || q.Base != nil || q.Whole || !q.Start {
			t.Errorf("with the names wanted %t the list %+v goes, want a sign-in without a base", names, q)
		}
	}
}

func TestMailCore_RC4_NoReceiptPassesAGapThatOnlyADroppedPageHasNamed(t *testing.T) {
	t.Parallel()
	const at = 41
	for name, run := range map[string]struct {
		log   string
		drops func(w *coreCase)
	}{
		"the list is lost": {logOne, func(w *coreCase) {
			w.follows(topicC)
			w.recovers()
		}},
		"the log is another one": {logTwo, func(w *coreCase) {
			w.c.beats(followBeat{list: listNumber{logTwo, 4}, answers: w.c.list.answers, sent: w.now}, boxBeat{at: w.now, store: storeOne, newest: at - 1}, w.now)
			w.pump()
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCoreAt(t, at-1)
			w.c.box.readWanted = true
			w.pump()
			run.drops(w)
			g := caseGap(1)
			g.LastLost = at
			w.page(coreGapPage(at, g))
			stored := coreList(native.SessionListStatusStored, 110)
			stored.List.LogID = run.log
			w.answer(stored)
			w.persist()
			w.page(pageOf(at - 1))
			l, whole := coreLive(at, w.c.box.first)
			l.before = at - 1
			w.c.live(l, whole, w.now)
			w.pump()
			w.handles(nameOf(at))
			if last := w.receipts[len(w.receipts)-1]; last.Places[me].Seq >= at {
				t.Fatalf("the receipt %+v goes, and no page has gone over the number of the gap", last)
			}
			w.confirmReceipt()
			w.page(coreGapPage(at, g))
			w.handles(gapKey(g.GapID))
			if last := w.receipts[len(w.receipts)-1]; last.Places[me].Seq != at {
				t.Fatalf("the last receipt is %+v, want %d after a page has gone over it", last, at)
			}
		})
	}
}

func TestMailCore_HB12_TheSignInForTheNamesKeepsTheReading(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(2)
	w.page(pageOf(2, 1, 2))
	w.handles(nameOf(1))
	w.handles(nameOf(2))
	w.confirmReceipt()
	w.confirmReceipt()
	reads, receipts := len(w.reads), len(w.receipts)
	base := listAt(100)
	w.c.beats(followBeat{list: listNumber{base.LogID, base.ListSeq}, write: base.Write, answers: w.c.list.answers, names: true, gaps: true, sent: w.now},
		boxBeat{at: w.now, store: storeOne, newest: 2, gaps: true, receipts: w.c.box.receipts}, w.now)
	w.pump()
	if w.list == nil || !w.list.Start || len(w.reads) != reads {
		t.Fatalf("the list %+v goes and %d reads more, want the sign-in and no read beside it", w.list, len(w.reads)-reads)
	}
	whole := copyOf(3)
	whole.Kind = native.SessionMailCopyKindMessage
	w.c.live(liveCopy{seenCopy: seenCopy{spotOf(3), nameOf(3)}, store: storeOne, before: 2, list: w.c.box.first}, whole, w.now)
	w.pump()
	w.hasGiven(nameOf(1), nameOf(2), nameOf(3))
	w.answer(coreList(native.SessionListStatusStored, 110))
	if len(w.reads) != reads+1 || w.read.request.After[me] != 3 {
		t.Fatalf("the reads are %+v, want one more, from copy 3", w.reads)
	}
	gap := caseGap(1)
	w.page(coreGapPage(3, gap))
	w.handles(gapKey(gap.GapID))
	w.hasGiven(nameOf(1), nameOf(2), nameOf(3), gapKey(gap.GapID))
	if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me] != spotOf(2) || len(w.receipts[receipts].Gaps) != 1 {
		t.Fatalf("the receipts are %+v, want one more with the gap and the place 2", w.receipts)
	}
}

func TestMailCore_HB11_ARefusedListTakesNothingFromTheHeartbeatBesideIt(t *testing.T) {
	t.Parallel()
	for _, code := range []string{native.SessionCallRefusalUnavailable, native.SessionCallRefusalBadRequest, native.SessionCallRefusalListTooLarge} {
		t.Run(code, func(t *testing.T) {
			w := signedCore(t)
			w.follows(topicB)
			sent, answers := w.now, w.c.list.answers
			w.c.listed(w.c.list.call.number, &native.SessionCallAnswer[native.SessionListResult]{Refusal: &native.SessionCallRefusal{Code: code, RetryAfterMs: 1000}}, w.now)
			w.pump()
			for w.save != nil {
				w.persist()
			}
			w.c.beats(followBeat{list: listNumber{logOne, 100}, write: callID(100), answers: answers, listRead: true, sent: sent, takenOff: map[string][]string{closedWord: {topicA}}},
				boxBeat{at: sent, store: storeOne}, w.now)
			w.pump()
			w.isConfirmedAt(sent)
			if w.save == nil || w.save.takenOff[topicA] != closedWord {
				t.Fatalf("the host is to save %+v, want that A is gone", w.save)
			}
		})
	}
}

func TestMailCore_RD11_TheReadAfterARecoveryWaitsForNoOlderPause(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.passes(5 * time.Second)
	w.passes(10 * time.Second)
	w.refuses(native.SessionCallRefusalNoList)
	w.passes(5 * time.Second)
	w.recovers()
	before := len(w.reads)
	w.answer(coreList(native.SessionListStatusStored, 120))
	if len(w.reads) != before+1 {
		t.Fatalf("%d reads go once the recovery's sign-in is stored, want one", len(w.reads)-before)
	}
}

func TestMailCore_RD8_AnAnswerOfAnyKindSetsThePausesBack(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.passes(5 * time.Second)
	w.passes(10 * time.Second)
	w.refuses(native.SessionCallRefusalBadRequest)
	w.c.beatGoes(w.now)
	w.pump()
	before := len(w.reads)
	w.passes(5 * time.Second)
	if len(w.reads) != before+1 {
		t.Fatalf("%d reads go five seconds after one without an answer, want one", len(w.reads)-before)
	}
}

func TestMailCore_EN4_AStopBeforeTheConnectionStandsStillReadsOnePageForTheReceipt(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(2)
	w.page(pageOf(2, 1, 2))
	w.handles(nameOf(1))
	w.c.disconnect()
	w.ends(false)
	w.connects("ours")
	if w.read == nil {
		t.Fatal("no read goes on the new connection, and the receipt for copy 1 waits for its page")
	}
	receipts := len(w.receipts)
	w.page(pageOf(2, 1, 2))
	if len(w.receipts) != receipts+1 || w.receipts[receipts].Places[me] != spotOf(1) {
		t.Fatalf("the receipts are %+v, want one more for copy 1", w.receipts[receipts:])
	}
}

func TestMailCore_EN1_TheStopWaitsForARefusalThatHasNoAnswer(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.c.said(nameOf(1), w.given[0].given, boxNever, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}}, w.now)
	w.ends(false)
	if !w.c.isBusy() {
		t.Fatal("nothing is left to do, and the refusal of copy 1 has no answer")
	}
	refusal := w.c.box.refusals[nameOf(1)]
	w.c.box.refusalAnswered(nameOf(1), refusal.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.pump()
	w.confirmReceipt()
	if w.c.isBusy() {
		t.Fatal("the refusal and the receipt for copy 1 are answered, and the core is still busy")
	}
}

func TestMailCore_LO3_ALiveCopyOfAnotherLogDropsWhatWasPutOff(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.c.said(nameOf(1), w.given[0].given, boxNotNow, native.SessionRefuseReason{}, w.now)
	w.pump()
	l, whole := coreLive(2, listNumber{"l9", 5})
	w.c.live(l, whole, w.now)
	w.pump()
	w.answer(native.SessionListResult{Status: native.SessionListStatusStored, List: listIn("l9", 6, 0, topicA)})
	w.passes(5 * time.Second)
	if len(w.c.box.items) != 0 || w.read == nil || len(w.read.request.After) != 0 || w.read.request.Reach != 2 {
		t.Fatalf("%d copies wait in memory and the read is %+v, want none and one from the confirmed place up to 2", len(w.c.box.items), w.read)
	}
}

func TestMailCore_RD11_TheReadAfterARecoveryWaitsForNoNotNow(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(1)
	w.page(pageOf(1, 1))
	w.c.said(nameOf(1), w.given[0].given, boxNotNow, native.SessionRefuseReason{}, w.now)
	w.c.list.beats(followBeat{list: listNumber{listAt(100).LogID, 0}, answers: w.c.list.answers}, w.now)
	w.pump()
	w.recovers()
	before := len(w.reads)
	w.answer(coreList(native.SessionListStatusStored, 120))
	if len(w.reads) != before+1 {
		t.Fatalf("%d reads go once the recovery's sign-in is stored, want one", len(w.reads)-before)
	}
	w.page(pageOf(1, 1))
	w.hasGiven(nameOf(1))
	w.passes(5 * time.Second)
	w.hasGiven(nameOf(1), nameOf(1))
}

func TestMailCore_RD11_TheReadAfterARecoveryWaitsForNoFreeSlot(t *testing.T) {
	t.Parallel()
	w := signedCore(t)
	w.hears(2)
	w.page(pageOf(2, 1, 2))
	w.hasGiven(nameOf(1), nameOf(2))
	w.c.list.beats(followBeat{list: listNumber{listAt(100).LogID, 0}, answers: w.c.list.answers}, w.now)
	w.pump()
	w.recovers()
	before := len(w.reads)
	w.answer(coreList(native.SessionListStatusStored, 120))
	if len(w.reads) != before+1 {
		t.Fatalf("%d reads go once the recovery's sign-in is stored and the row is full, want one", len(w.reads)-before)
	}
	w.page(pageOf(3, 1, 2, 3))
	w.hasGiven(nameOf(1), nameOf(2))
	w.handles(nameOf(1))
	w.hasGiven(nameOf(1), nameOf(2), nameOf(3))
}

func TestMailCore_RD4_OnlyTheMessageThatWasPutOffAndWhatStandsBehindItWait(t *testing.T) {
	t.Parallel()
	for name, readsAgain := range map[string]func(w *coreCase){
		"after a new connection": func(w *coreCase) { w.reconnects("ours") },
		"after a recovery": func(w *coreCase) {
			w.c.list.beats(followBeat{list: listNumber{listAt(100).LogID, 0}, answers: w.c.list.answers}, w.now)
			w.pump()
			w.recovers()
			w.answer(coreList(native.SessionListStatusStored, 120))
			w.persist()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := signedCore(t)
			w.hears(2)
			w.page(pageOf(2, 2))
			w.c.said(nameOf(2), w.given[0].given, boxNotNow, native.SessionRefuseReason{}, w.now)
			w.pump()
			readsAgain(w)
			gap := caseGap(1)
			w.page(coreGapPage(3, gap, 1, 2, 3))
			atOnce := []string{nameOf(2), gapKey(gap.GapID), nameOf(1)}
			w.hasGiven(atOnce...)
			w.handles(gapKey(gap.GapID))
			w.handles(nameOf(1))
			w.passes(5*time.Second - time.Nanosecond)
			w.hasGiven(atOnce...)
			w.passes(time.Nanosecond)
			w.hasGiven(append(atOnce, nameOf(2), nameOf(3))...)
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
