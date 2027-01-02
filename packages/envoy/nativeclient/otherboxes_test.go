package nativeclient

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

type pageText struct {
	native.SessionMailPage
}

func pageFor(through map[string]uint64) *pageText {
	p := &pageText{native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{}}}
	for session, seq := range through {
		p.Through[session] = spotOf(seq)
		if seq == 0 {
			p.Through[session] = spot{LogID: logOne}
		}
	}
	return p
}

func (p *pageText) with(session string, seqs ...uint64) *pageText {
	for _, seq := range seqs {
		c := copyOf(seq)
		c.Session, c.MessageID = session, inheritedName(session, seq)
		p.Copies = append(p.Copies, c)
	}
	return p
}

func (p *pageText) waits() native.SessionMailPage {
	p.RetryAfterMs = 1000
	return p.SessionMailPage
}

func inheritedName(session string, seq uint64) string {
	if session == me {
		return nameOf(seq)
	}
	return fmt.Sprintf("%s %d", shortSessions(session)[0], seq)
}

func (w *inboxCase) readNames(want map[string]uint64) {
	w.t.Helper()
	if w.mail == nil || !maps.Equal(w.mail.After, want) {
		w.t.Fatalf("the read is %+v, want one after %v", w.mail, want)
	}
}

func (w *inboxCase) answers(names ...string) {
	w.t.Helper()
	for _, name := range names {
		w.saysKey(name, boxHandled)
	}
}

func (w *inboxCase) settles(last map[string]spot) {
	w.t.Helper()
	sent := map[string]spot{}
	for range 20 {
		if w.receipt == nil {
			break
		}
		sent = w.receipt.Places
		places := map[string]native.SessionPlace{}
		for m := range w.b.boxes() {
			places[m.session] = m.stands
		}
		maps.Copy(places, sent)
		w.receipt = nil
		w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{MailboxID: w.b.store, LogID: w.b.log, Places: places}}, w.now)
		w.pump()
	}
	if last != nil && !maps.Equal(sent, last) {
		w.t.Fatalf("the last receipt names %+v, want %+v", sent, last)
	}
}

func (w *inboxCase) beatNames(newest map[string]uint64) {
	w.beats(boxBeat{store: storeOne, newest: newest[me], others: newest, words: w.b.words, receipts: w.b.receipts})
	w.pump()
}

func TestInbox_SU1_TheMailOfAReplacedSessionComesBeforeTheOwn(t *testing.T) {
	t.Parallel()
	t.Run("it is there", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageFor(map[string]uint64{sessionA: 3}).with(sessionA, 1, 2, 3).waits())
		w.live(0, 1)
		w.hears("A 1; A 2; A 3")
		w.answers("A 1", "A 2", "A 3")
		w.settles(map[string]spot{sessionA: spotOf(3)})
		w.after(time.Second)
		w.readNames(map[string]uint64{sessionA: 3})
		w.page(pageFor(map[string]uint64{sessionA: 3, me: 1}).with(me, 1).SessionMailPage)
		w.hears("A 1; A 2; A 3; copy 1")
		w.live(1, 2)
		w.hears("A 1; A 2; A 3; copy 1; copy 2")
	})
	t.Run("it comes late", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageFor(map[string]uint64{sessionA: 0}).waits())
		w.live(0, 1)
		w.hears("")
		w.after(time.Second)
		w.page(pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2).waits())
		w.after(time.Second)
		w.hears("A 1; A 2")
		w.page(pageFor(map[string]uint64{sessionA: 2, me: 1}).with(me, 1).SessionMailPage)
		w.hears("A 1; A 2; copy 1")
	})
}

func TestInbox_SU2_AHeartbeatNamesAReplacedSessionWhileOwnCopiesWait(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	w.page(pageOf(4, 1, 2, 3, 4))
	w.hears("copy 1; copy 2")
	w.beatNames(map[string]uint64{me: 4, sessionA: 2})
	w.readNames(map[string]uint64{})
	w.page(pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2).waits())
	w.after(2 * time.Minute)
	w.hears("copy 1; copy 2")
	w.answers(nameOf(1), nameOf(2))
	w.hears("copy 1; copy 2; A 1; A 2")
	w.answers("A 1", "A 2")
	w.settles(nil)
	w.page(pageFor(map[string]uint64{sessionA: 2, me: 4}).with(me, 1, 2, 3, 4).SessionMailPage)
	w.hears("copy 1; copy 2; A 1; A 2; copy 3; copy 4")
}

func TestInbox_SU20_EachMailboxHasItsOwnPlaceAndItsHandledCopiesKeepTheirSlots(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 3)
	w.page(pageFor(map[string]uint64{sessionA: 14}).with(sessionA, 10, 11, 12, 13, 14).waits())
	w.hears("A 10; A 11; A 12")
	w.answers("A 10", "A 12")
	w.hears("A 10; A 11; A 12")
	w.settles(map[string]spot{sessionA: spotOf(10)})
	w.hears("A 10; A 11; A 12; A 13")
	w.answers("A 11", "A 13")
	w.hears("A 10; A 11; A 12; A 13")
	w.settles(map[string]spot{sessionA: spotOf(13)})
	w.hears("A 10; A 11; A 12; A 13; A 14")
	w.answers("A 14")
	w.settles(nil)
	w.after(time.Second)
	w.page(pageFor(map[string]uint64{sessionA: 14, me: 50}).with(me, 50).SessionMailPage)
	w.answers(nameOf(50))
	w.settles(map[string]spot{sessionA: spotOf(14), me: spotOf(50)})
}

func TestInbox_SU3_AMailboxThatIsReadNoMoreGivesItsSlotsBack(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 4)
	w.page(pageFor(map[string]uint64{sessionA: 6}).with(sessionA, 1, 2, 3, 4, 5, 6).waits())
	w.answers("A 2", "A 3")
	w.hears("A 1; A 2; A 3; A 4")
	w.beatNames(map[string]uint64{me: 3})
	w.readNames(map[string]uint64{})
	w.page(pageOf(3, 1, 2, 3))
	w.hears("A 1; A 2; A 3; A 4; copy 1; copy 2")
	w.saysKey("A 4", boxNotNow)
	w.hears("A 1; A 2; A 3; A 4; copy 1; copy 2; copy 3")
	w.after(time.Minute)
	w.answers("A 1", nameOf(1), nameOf(2), nameOf(3))
	w.settles(map[string]spot{me: spotOf(3)})
	w.after(time.Hour)
	w.hears("A 1; A 2; A 3; A 4; copy 1; copy 2; copy 3")
}

func TestInbox_SU4_OnlyAnAnswerToALaterCallSaysWhoseMailIsRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	old := w.b.words
	w.page(pageFor(map[string]uint64{sessionA: 3}).with(sessionA, 1, 2, 3).waits())
	w.beats(boxBeat{store: storeOne, newest: 9, others: map[string]uint64{me: 9}, words: old})
	w.beats(boxBeat{unknown: true})
	w.answers("A 1")
	w.receiptIsRefused(0)
	w.after(10 * time.Second)
	w.settles(nil)
	w.hears("A 1; A 2")
	w.answers("A 2")
	w.settles(nil)
	w.hears("A 1; A 2; A 3")
}

func TestInbox_SU5_APutOffInheritedMessageHoldsTheOwnMail(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageFor(map[string]uint64{sessionA: 1, me: 1}).with(sessionA, 1).with(me, 1).SessionMailPage)
	w.saysKey("A 1", boxNotNow)
	w.after(4 * time.Second)
	w.hears("A 1")
	w.after(time.Second)
	w.hears("A 1; A 1")
	w.answers("A 1")
	w.settles(nil)
	w.hears("A 1; A 1; copy 1")
}

func TestInbox_SU11_AMailboxThatComesBackGoesOnFromItsPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	w.page(pageFor(map[string]uint64{sessionA: 4}).with(sessionA, 1, 2, 3, 4).waits())
	w.hears("A 1; A 2")
	w.beatNames(map[string]uint64{me: 0})
	before := w.b.words
	w.page(pageOf(0))
	w.beatNames(map[string]uint64{me: 0, sessionA: 4})
	w.beats(boxBeat{store: storeOne, others: map[string]uint64{me: 0}, words: before})
	w.readNames(map[string]uint64{})
	w.page(pageFor(map[string]uint64{sessionA: 4}).with(sessionA, 1, 2, 3, 4).waits())
	w.hears("A 1; A 2")
	w.answers("A 1", "A 2")
	w.settles(nil)
	w.hears("A 1; A 2; A 3; A 4")
}

func TestInbox_SU11_APageFromBeforeTheMailboxWentGivesNothingOfIt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	w.page(pageFor(map[string]uint64{sessionA: 1}).with(sessionA, 1).waits())
	w.answers("A 1")
	w.settles(nil)
	w.after(time.Second)
	w.readNames(map[string]uint64{sessionA: 1})
	w.beatNames(map[string]uint64{me: 2})
	w.page(pageFor(map[string]uint64{sessionA: 60}).with(sessionA, 2, 3, 4).waits())
	w.hears("A 1")
	w.after(5 * time.Second)
	w.page(pageOf(2, 1, 2))
	w.hears("A 1; copy 1; copy 2")
}

func TestInbox_SU12_OneMailboxGoesAndTheOtherStays(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageFor(map[string]uint64{sessionA: 2, sessionB: 2}).with(sessionB, 1, 2).with(sessionA, 1, 2).waits())
	w.hears("B 1")
	w.beatNames(map[string]uint64{me: 0, sessionB: 2})
	w.answers("B 1")
	w.settles(nil)
	w.hears("B 1; B 2")
	w.answers("B 2")
	w.settles(nil)
	w.after(time.Minute)
	w.hears("B 1; B 2")
}

func TestInbox_SU28_APutOffAfterAReconnectReadsEveryMailboxAgain(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	p := pageFor(map[string]uint64{sessionA: 14, me: 51}).with(sessionA, 11, 12, 13, 14).with(me, 50, 51).SessionMailPage
	w.page(p)
	w.hears("A 11; A 12")
	w.answers("A 12")
	w.reconnect()
	w.readNames(map[string]uint64{})
	w.page(p)
	w.saysKey("A 11", boxNotNow)
	w.after(5 * time.Second)
	w.readNames(map[string]uint64{})
	w.page(pageFor(map[string]uint64{sessionA: 13}).with(sessionA, 11, 12, 13).waits())
	w.hears("A 11; A 12; A 11")
	w.answers("A 11")
	w.settles(map[string]spot{sessionA: spotOf(12)})
	w.answers("A 13")
	w.settles(nil)
	w.after(time.Second)
	w.readNames(map[string]uint64{sessionA: 13})
	w.page(pageFor(map[string]uint64{sessionA: 14, me: 51}).with(sessionA, 14).with(me, 50, 51).SessionMailPage)
	w.hears("A 11; A 12; A 11; A 13; A 14; copy 50")
}

func TestInbox_SU29_ARefusalAndAGapNameTheMailboxThatTheyBelongTo(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(7)
	gap.Session = sessionA
	p := pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2)
	p.Gaps = pageGaps(gap)
	w.page(p.waits())
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.settles(map[string]spot{})
	w.saysKey("A 1", boxNever)
	if len(w.refusals) != 1 || w.refusals[0].Session != sessionA || w.refusals[0].Seq != 1 || w.refusals[0].MailboxID != storeOne {
		t.Fatalf("the refusals are %+v, want one of A's 1", w.refusals)
	}
	w.b.refusalAnswered("A 1", w.b.refusals["A 1"].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.answers("A 2")
	w.settles(map[string]spot{sessionA: spotOf(2)})
}

func TestInbox_SU35_APageThatLeavesMailboxesOutTakesNoneAway(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2).waits())
	w.answers("A 1")
	w.settles(nil)
	w.hears("A 1; A 2")
	w.answers("A 2")
	w.settles(nil)
	w.after(time.Second)
	partial := pageFor(map[string]uint64{sessionB: 1}).with(sessionB, 1)
	partial.MoreMailboxes = 1
	w.page(partial.waits())
	if w.b.others[sessionA] == nil {
		t.Fatal("a page that leaves mailboxes out has taken A away")
	}
	w.answers("B 1")
	w.settles(nil)
	w.after(time.Second)
	w.readNames(map[string]uint64{sessionA: 2, sessionB: 1})
	w.page(pageFor(map[string]uint64{sessionB: 1, me: 0}).SessionMailPage)
	if w.b.others[sessionA] != nil || w.b.others[sessionB] == nil {
		t.Fatalf("after a whole page the mailboxes of %v are read, want B's alone", slices.Collect(maps.Keys(w.b.others)))
	}
}

func TestInbox_AMessageInTwoMailboxesComesOnce(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageFor(map[string]uint64{sessionA: 1, me: 2}).with(sessionA, 1).with(me, 1, 2).SessionMailPage
	p.Copies[1].MessageID = p.Copies[0].MessageID
	w.page(p)
	w.hears("A 1; copy 2")
	w.answers("A 1", nameOf(2))
	w.settles(map[string]spot{sessionA: spotOf(1), me: spotOf(2)})
}

func TestInbox_AWordOnAProjectInAReplacedSessionsMailboxIsConfirmedAndNotShown(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2)
	p.Copies[0].Kind = native.SessionMailCopyKindProjectRemoved
	w.page(p.waits())
	w.hears("A 2")
	w.answers("A 2")
	w.settles(map[string]spot{sessionA: spotOf(2)})
}

func TestInbox_APageOfOthersAloneThatGoesNoFurtherCountsAsUnreadable(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageFor(map[string]uint64{sessionA: 1}).with(sessionA, 1).SessionMailPage
	w.page(p)
	w.answers("A 1")
	w.settles(nil)
	w.readNames(map[string]uint64{sessionA: 1})
	p.Copies = nil
	_, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now)
	if err == nil || !strings.Contains(err.Error(), "does not name the session's mailbox") {
		t.Errorf("a page that names A's mailbox alone, no further than before, gives %v", err)
	}
}

func TestInbox_SU14_OnlyTheMailOfAnUnknownSessionShowsThatItIsReplaced(t *testing.T) {
	t.Parallel()
	empty := pageFor(map[string]uint64{sessionA: 7}).SessionMailPage
	empty.More = true
	for _, run := range []struct {
		name   string
		page   native.SessionMailPage
		knows  bool
		counts bool
	}{
		{"nobody has named it, and nothing of it comes", empty, false, false},
		{"the host has named it", empty, true, true},
		{"its mail comes", pageFor(map[string]uint64{sessionA: 7}).with(sessionA, 7).waits(), false, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(0))
			w.b.isReplaced = func(string) bool { return run.knows }
			w.b.readsAgain(w.now)
			w.pump()
			if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &run.page}, w.now); (err == nil) != run.counts {
				t.Errorf("the page is taken with %v, want it to count %t", err, run.counts)
			}
			if has := w.b.others[sessionA] != nil; has != run.counts {
				t.Errorf("the mailbox of that session is read %t, want %t", has, run.counts)
			}
		})
	}
}

func (w *inboxCase) refusalIsTaken(id string) {
	w.t.Helper()
	r := w.b.refusals[id]
	if r == nil || r.number == 0 {
		w.t.Fatalf("no refusal of %s is out", id)
	}
	w.b.refusalAnswered(id, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.pump()
}

func TestInbox_SU11_ARefusedMessageIsNotShownAgainWhenItsMailboxComesBack(t *testing.T) {
	t.Parallel()
	for _, isAnswered := range []bool{true, false} {
		t.Run(fmt.Sprint("answered while it was away ", isAnswered), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2).waits())
			w.answers("A 2")
			w.saysKey("A 1", boxNever)
			w.beatNames(map[string]uint64{me: 0})
			if isAnswered {
				w.refusalIsTaken("A 1")
			}
			w.page(pageOf(0))
			w.beatNames(map[string]uint64{me: 0, sessionA: 2})
			w.page(pageFor(map[string]uint64{sessionA: 2}).with(sessionA, 1, 2).waits())
			if !isAnswered {
				w.after(time.Minute)
				w.refusalIsTaken("A 1")
			}
			w.hears("A 1; A 2")
			w.settles(map[string]spot{sessionA: spotOf(2)})
		})
	}
}

func TestInbox_SU3_ANewMailboxIdentityStartsEachMailboxAgain(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 4)
	w.page(pageFor(map[string]uint64{sessionA: 6}).with(sessionA, 1, 2, 3, 4, 5, 6).waits())
	w.answers("A 2", "A 3")
	w.beats(boxBeat{store: storeTwo, newest: 1, others: map[string]uint64{me: 1, sessionA: 5}, words: w.b.words})
	w.pump()
	moved := pageFor(map[string]uint64{sessionA: 5, me: 1}).with(sessionA, 1, 2, 3, 4, 5).with(me, 1)
	moved.MailboxID = storeTwo
	w.pageElsewhere(moved.SessionMailPage)
	w.hears("A 1; A 2; A 3; A 4")
	w.answers("A 1")
	w.settles(nil)
	w.hears("A 1; A 2; A 3; A 4; A 5; copy 1")
	w.answers("A 4", "A 5", nameOf(1))
	w.settles(map[string]spot{sessionA: spotOf(5), me: spotOf(1)})
}

func TestInbox_SU22_TheGapOfAMailboxThatWentStillReachesTheHost(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 3)
	w.page(pageFor(map[string]uint64{sessionA: 10}).with(sessionA, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10).waits())
	w.hears("A 1; A 2; A 3")
	back := caseGap(7)
	back.Session, back.Kind, back.LastLost = sessionA, native.SessionMailGapKindWentBack, 0
	p := pageFor(map[string]uint64{me: 1}).with(me, 1)
	p.Gaps = pageGaps(back)
	w.after(time.Second)
	w.beatNames(map[string]uint64{me: 1, sessionA: 10})
	w.b.readsAgain(w.now)
	w.after(5 * time.Second)
	w.page(p.SessionMailPage)
	w.answers("A 1", "A 2", "A 3")
	w.hears("A 1; A 2; A 3; " + gapKey(back.GapID) + "; copy 1")
	w.saysKey(gapKey(back.GapID), boxHandled)
	w.answers(nameOf(1))
	w.confirms()
	if w.receipt == nil || !slices.Equal(w.receipt.Gaps, idsOf(back)) {
		t.Fatalf("the receipt is %+v, want one that confirms the gap under A's name", w.receipt)
	}
	w.settles(map[string]spot{me: spotOf(1)})
}

func TestInbox_SU38_TheMailOfAReplacedSessionEndsNoReadingOfTheOwn(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.b.slept = true
	w.page(pageFor(map[string]uint64{sessionA: 1}).with(sessionA, 1).waits())
	if w.b.isReadToTheEnd() {
		t.Error("a page of A's mail alone counts as the end of the own reading")
	}
	w.answers("A 1")
	w.settles(nil)
	w.after(time.Second)
	w.page(pageFor(map[string]uint64{sessionA: 1, me: 0}).SessionMailPage)
	if !w.b.isReadToTheEnd() {
		t.Error("the page that names the own mailbox, with nothing more and no wait, does not count as the end of its reading")
	}
}

func TestInbox_SU11_AMailboxThatNoPageNamesComesBackOnlyAfterPauses(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	reads := 0
	for range 1200 {
		w.beatNames(map[string]uint64{me: 0, sessionA: 3})
		if w.mail != nil {
			reads++
			w.page(pageOf(0))
		}
		w.after(50 * time.Millisecond)
	}
	if reads < 2 || reads > 5 {
		t.Errorf("one copy of the service names A's mailbox twenty times a second and the other never does, and %d reads go out in a minute, want them with growing pauses", reads)
	}
	w.after(time.Minute)
	w.beatNames(map[string]uint64{me: 0, sessionA: 3})
	w.page(pageFor(map[string]uint64{sessionA: 3}).with(sessionA, 1, 2, 3).waits())
	w.hears("A 1; A 2; A 3")
	w.beatNames(map[string]uint64{me: 0})
	w.beatNames(map[string]uint64{me: 0, sessionA: 3})
	if w.b.others[sessionA] == nil {
		t.Error("a page has named the mailbox, and it still waits for a pause before it comes back")
	}
}

func inBoth(at, own uint64) native.SessionMailPage {
	p := pageFor(map[string]uint64{sessionA: at, me: own}).with(sessionA, at).with(me, own)
	p.Copies[1].MessageID = p.Copies[0].MessageID
	return p.SessionMailPage
}

func TestInbox_SU12_AMessageInTwoMailboxesComesFromTheOneThatStays(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name  string
		slots int
		heard string
		leave func(w *inboxCase)
	}{
		{"it waits, and a heartbeat names the mailbox no more", 1, "copy 1; A 1", func(w *inboxCase) {
			w.beatNames(map[string]uint64{me: 2})
			w.answers(nameOf(1))
		}},
		{"the host has it, and puts it off after the mailbox has gone", 16, "copy 1; A 1; A 1", func(w *inboxCase) {
			w.beatNames(map[string]uint64{me: 2})
			w.saysKey("A 1", boxNotNow)
			w.answers(nameOf(1))
		}},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, run.slots)
			w.page(pageOf(1, 1))
			w.beatNames(map[string]uint64{me: 2, sessionA: 1})
			w.page(inBoth(1, 2))
			run.leave(w)
			w.after(10 * time.Second)
			own := pageOf(2, 1, 2)
			own.Copies[1].MessageID = "A 1"
			w.page(own)
			w.after(time.Minute)
			w.hears(run.heard)
		})
	}
}

func TestInbox_SU20_WhatNoReceiptCanCoverYetTakesNoSlot(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageFor(map[string]uint64{sessionA: 16}).with(sessionA, seqs(1, 16)...).waits())
	for _, n := range seqs(1, 16) {
		w.answers(inheritedName(sessionA, n))
	}
	w.receipt = nil
	w.reconnect()
	w.after(2 * time.Second)
	p := pageFor(map[string]uint64{sessionB: 20, sessionA: 0}).with(sessionB, seqs(1, 20)...)
	p.More = true
	w.page(p.SessionMailPage)
	if n := len(w.heard) - 16; n != 16 {
		t.Fatalf("the host gets %d messages of B beside 16 of A that it has handled, want 16", n)
	}
	for _, n := range seqs(1, 20) {
		w.answers(inheritedName(sessionB, n))
		w.settles(nil)
	}
	w.page(pageFor(map[string]uint64{sessionB: 20, sessionA: 16}).with(sessionA, seqs(1, 16)...).waits())
	w.settles(map[string]spot{sessionB: spotOf(20), sessionA: spotOf(16)})
	if n := len(w.heard); n != 36 {
		t.Fatalf("the host got %d messages, want each of the 36 once", n)
	}
}

func TestInbox_SU2_APageFromBeforeTheMailboxCameGivesNoOwnMail(t *testing.T) {
	t.Parallel()
	for _, isKnown := range []bool{false, true} {
		t.Run(fmt.Sprintf("the page names it %t", isKnown), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.beatNames(map[string]uint64{me: 2, sessionA: 1})
			if !isKnown {
				w.page(pageOf(2, 1, 2))
				w.hears("")
			}
			w.page(pageFor(map[string]uint64{sessionA: 1, me: 2}).with(sessionA, 1).with(me, 1, 2).SessionMailPage)
			w.hears("A 1; copy 1; copy 2")
			if n := len(w.calls); isKnown && n != 1 || !isKnown && n != 2 {
				t.Fatalf("%d reads went out: %q", n, w.calls)
			}
		})
	}
}

func TestInbox_SU29_ARefusalNamesTheMailboxThatTheHostGotItFrom(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(inBoth(1, 2))
	w.saysKey("A 1", boxNever)
	if r := w.refusals; len(r) != 1 || r[0].Session != sessionA || r[0].Seq != 1 {
		t.Fatalf("the refusals are %+v, want one of A's 1", w.refusals)
	}
}

func TestInbox_SU20_AWaitingMessageOfTwoReplacedMailboxesGetsASlot(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageFor(map[string]uint64{sessionA: 17}).with(sessionA, seqs(2, 17)...).waits())
	for _, n := range seqs(2, 17) {
		w.answers(inheritedName(sessionA, n))
	}
	w.receipt = nil
	w.reconnect()
	w.after(2 * time.Second)
	p := pageFor(map[string]uint64{sessionB: 1, sessionA: 17}).with(sessionB, 1).with(sessionA, seqs(1, 17)...)
	p.Copies[1].MessageID = p.Copies[0].MessageID
	w.page(p.waits())
	if last := w.heard[len(w.heard)-1]; last != "B 1" {
		t.Fatalf("the host got %q last, want the message that lies in both mailboxes", last)
	}
	w.answers("B 1")
	w.settles(map[string]spot{sessionB: spotOf(1), sessionA: spotOf(17)})
}

func TestInbox_SU32_AMessageThatWasOpenAtAClearGetsASlotBesideTheHandledOnes(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	var handled []string
	for _, n := range seqs(2, 17) {
		handled = append(handled, inheritedName(sessionA, n))
	}
	w.b.takesOver(handled)
	p := pageFor(map[string]uint64{sessionB: 1, sessionA: 17}).with(sessionB, 1).with(sessionA, seqs(1, 17)...)
	p.Copies[1].MessageID = p.Copies[0].MessageID
	w.page(p.waits())
	w.hears("B 1")
	w.answers("B 1")
	w.settles(map[string]spot{sessionB: spotOf(1), sessionA: spotOf(17)})
}

func TestInbox_SU29_ARefusalAfterItsMailboxHasGoneNamesTheOtherCopy(t *testing.T) {
	t.Parallel()
	for _, other := range []string{sessionB, me} {
		for _, isShown := range []bool{true, false} {
			t.Run(fmt.Sprintf("the other copy lies with %s, and a page has shown it before %t", shortSessions(other)[0], isShown), func(t *testing.T) {
				const newest = 20
				w := newInboxCase(t, 16)
				w.page(pageFor(map[string]uint64{sessionA: 1}).with(sessionA, 1).waits())
				w.beatNames(map[string]uint64{me: 0, other: newest})
				answered := 1
				turns := func(n int) {
					for range n {
						if w.mail != nil {
							after := w.mail.After[other]
							through := min(after+17, newest)
							p := pageFor(map[string]uint64{other: through})
							for seq := after + 1; seq <= through; seq++ {
								p.with(other, seq)
							}
							if after == 0 {
								p.Copies[0].MessageID = "A 1"
							}
							if p.More = through < newest; other != me {
								p.RetryAfterMs = 1000
							}
							w.page(p.SessionMailPage)
						}
						for ; answered < len(w.heard); answered++ {
							w.saysKey(w.heard[answered], boxHandled)
						}
						if r := w.b.refusals["A 1"]; r != nil && r.number != 0 {
							w.refusalIsTaken("A 1")
						}
						w.settles(nil)
						w.after(time.Second)
					}
				}
				if isShown {
					turns(10)
				}
				w.saysKey("A 1", boxNever)
				turns(120)
				if len(w.refusals) != 1 || w.refusals[0].Session != other || w.refusals[0].Seq != 1 {
					t.Fatalf("the refusals are %+v, want one of the first copy of %s", w.refusals, other)
				}
				want := []string{"A 1"}
				for seq := uint64(2); seq <= newest; seq++ {
					want = append(want, inheritedName(other, seq))
				}
				w.hears(strings.Join(want, "; "))
				if at := w.b.boxOf(other).stands.Seq; at != newest {
					t.Errorf("the service has the place %d, want %d", at, newest)
				}
			})
		}
	}
}
