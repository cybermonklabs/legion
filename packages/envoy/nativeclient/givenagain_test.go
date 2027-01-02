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

const (
	timeG uint64 = 1_798_525_100_000
	timeH        = timeG + 1
)

func (g *givenMail) clone() *givenMail {
	c := *g
	c.items = make([]*givenItem, len(g.items))
	for at, old := range g.items {
		item := *old
		c.items[at] = &item
	}
	c.done, c.confirmed, c.stretches = maps.Clone(g.done), maps.Clone(g.confirmed), make(map[stretchID][]stretchCopy, len(g.stretches))
	for name, copies := range g.stretches {
		c.stretches[name] = slices.Clone(copies)
	}
	return &c
}

func (g *givenMail) text() string {
	var s strings.Builder
	for _, i := range g.items {
		fmt.Fprint(&s, *i)
	}
	fmt.Fprint(&s, g.done, g.stretches, g.pagedBy, g.owesRead, g.owedAfter, g.confirmed)
	return s.String()
}

type givenCase struct {
	*inboxCase
	named []native.SessionGivenID
}

func newGivenCase(t *testing.T, slots int) *givenCase {
	t.Helper()
	w := &givenCase{inboxCase: newInboxCase(t, slots)}
	w.page(pageOf(50))
	w.acks()
	return w
}

func againAt(at, seq uint64) native.SessionGivenCopy {
	return native.SessionGivenCopy{GivenAt: at, SessionMailCopy: copyOf(seq)}
}

func stretchG(from, to uint64) (all []native.SessionGivenCopy) {
	for seq := from; seq <= to; seq++ {
		all = append(all, againAt(timeG, seq))
	}
	return all
}

func keyG(seq uint64) string { return givenKey(againAt(timeG, seq)) }

func keysG(seqs ...uint64) (all string) {
	for i, seq := range seqs {
		if i > 0 {
			all += "; "
		}
		all += keyG(seq)
	}
	return all
}

func (w *givenCase) flags() {
	w.beats(boxBeat{store: storeOne, newest: w.b.number.Seq, again: true, receipts: w.b.receipts})
	w.pump()
}

func (w *givenCase) brings(copies ...native.SessionGivenCopy) {
	w.t.Helper()
	p := pageOf(w.b.number.Seq)
	p.GivenAgain = copies
	w.page(p)
}

func (w *givenCase) acks() {
	w.t.Helper()
	for range 20 {
		if w.receipt == nil {
			return
		}
		w.named = append(w.named, w.receipt.GivenAgain...)
		w.confirms()
	}
	w.t.Fatal("each answer to a receipt brings another one")
}

func (w *givenCase) names(want ...native.SessionGivenID) {
	w.t.Helper()
	w.acks()
	if !slices.Equal(w.named, want) {
		w.t.Fatalf("the receipts name %+v, want %+v", w.named, want)
	}
}

func idG(seq uint64) native.SessionGivenID {
	return native.SessionGivenID{GivenAt: timeG, Session: me, Seq: seq}
}

func TestInbox_RC10_KnownMessagesComeAgainOnceACallIsFree(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 3)
	for seq := uint64(51); seq <= 53; seq++ {
		w.live(seq-1, seq)
	}
	w.flags()
	if w.mail != nil {
		t.Fatal("a read goes while the host has all that it may have")
	}
	w.says(53, boxHandled)
	w.brings(stretchG(1, 3)...)
	w.hears("copy 51; copy 52; copy 53; " + keyG(1))
	w.says(52, boxHandled)
	w.says(51, boxHandled)
	w.hears("copy 51; copy 52; copy 53; " + keysG(1, 2, 3))
	for _, seq := range []uint64{3, 2, 1} {
		w.saysKey(keyG(seq), boxHandled)
	}
	w.acks()
	if got := w.named[len(w.named)-1]; got != idG(3) {
		t.Errorf("the last receipt names %+v, want 3", got)
	}
	if at, _ := w.b.place(); at.Seq != 53 || len(w.refusals) != 0 {
		t.Errorf("the place is %d and the refusals are %v, want 53 and none", at.Seq, w.refusals)
	}
	w.brings(stretchG(1, 3)...)
	w.hears("copy 51; copy 52; copy 53; " + keysG(1, 2, 3))
}

func TestInbox_RC11_APageFromBeforeTheReceiptShowsNothingAgain(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(stretchG(1, 1)...)
	w.b.hears(60)
	w.pump()
	w.saysKey(keyG(1), boxHandled)
	w.acks()
	p := pageOf(60, 60)
	p.GivenAgain = stretchG(1, 1)
	w.page(p)
	w.says(60, boxHandled)
	w.hears(keyG(1) + "; copy 60")
	w.names(idG(1))
}

func TestInbox_RC16_AFinishedPrefixWaitsBeforeWhatIsPutOff(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.b.limits.judge = func(c native.SessionMailCopy) *mailFault {
		if c.Seq == 2 || c.Seq == 5 {
			return &mailFault{isMode: c.Seq == 5}
		}
		return nil
	}
	w.flags()
	w.brings(stretchG(1, 6)...)
	w.hears(keysG(1, 3, 4, 6))
	w.saysKey(keyG(1), boxHandled)
	w.saysKey(keyG(3), boxNotNow)
	w.saysKey(keyG(4), boxHandled)
	w.saysKey(keyG(6), boxNever)
	w.acks()
	w.brings(stretchG(3, 6)...)
	w.live(50, 51)
	w.hears(keysG(1, 3, 4, 6) + "; copy 51")
	w.names(idG(2))
	w.after(5 * time.Second)
	w.hears(keysG(1, 3, 4, 6) + "; copy 51; " + keyG(3))
	w.saysKey(keyG(3), boxHandled)
	w.names(idG(2), idG(6))
	if len(w.refusals) != 0 {
		t.Errorf("the refusals %+v go for messages that are given again", w.refusals)
	}
}

func TestInbox_RC16_ADroppedMessageHoldsTheOthersUntilALaterReadPassesIt(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(stretchG(100, 115)...)
	w.saysKey(keyG(100), boxNotNow)
	for seq := uint64(101); seq <= 115; seq++ {
		w.saysKey(keyG(seq), boxHandled)
	}
	w.names()
	w.reconnect()
	w.brings(stretchG(101, 116)...)
	w.names(idG(115))
	w.saysKey(keyG(116), boxHandled)
	w.acks()
	heard := len(w.heard)
	w.brings(stretchG(116, 119)...)
	if got := fmt.Sprint(w.heard[heard:]); got != fmt.Sprint([]string{keyG(117), keyG(118), keyG(119)}) {
		t.Errorf("the page after the receipts gives %v", got)
	}
}

func TestInbox_RC17_AMessageGivenAgainAtTwoTimesComesTwice(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(againAt(timeG, 1))
	w.saysKey(keyG(1), boxHandled)
	w.acks()
	w.brings(againAt(timeH, 1))
	second := givenKey(againAt(timeH, 1))
	w.hears(keyG(1) + "; " + second)
	w.saysKey(second, boxHandled)
	w.names(idG(1), native.SessionGivenID{GivenAt: timeH, Session: me, Seq: 1})
}

func TestInbox_RC18_ACopyThatCameLateIsConfirmedByItself(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(againAt(timeG, 1), againAt(timeG, 2), againAt(timeH, 2), againAt(timeG, 3))
	w.saysKey(givenKey(againAt(timeH, 2)), boxHandled)
	w.saysKey(keyG(3), boxHandled)
	w.names(native.SessionGivenID{GivenAt: timeH, Session: me, Seq: 2})
}

func TestInbox_RC19_AMessageAtTwoNumbersOfAStretchComesOnce(t *testing.T) {
	t.Parallel()
	second := againAt(timeG, 2)
	second.MessageID = nameOf(1)
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(againAt(timeG, 1), second)
	w.saysKey(keyG(1), boxHandled)
	w.names(idG(2))
	w.hears(keyG(1))

	w = newGivenCase(t, 16)
	w.flags()
	w.brings(againAt(timeG, 1))
	w.saysKey(keyG(1), boxHandled)
	w.acks()
	w.brings(second)
	if got, want := w.b.unconfirmed(), []string{keyG(1)}; !slices.Equal(got, want) {
		t.Errorf("%q go on to the next session while no receipt has the second number, want %q", got, want)
	}
	w.names(idG(1), idG(2))
	w.hears(keyG(1))
}

func TestInbox_RC20_AFlagStartsOneReadAndEachReceiptTheNext(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.calls = nil
	reads := func() (n int) {
		for _, c := range w.calls {
			if c[:4] == "mail" {
				n++
			}
		}
		return n
	}
	w.flags()
	w.brings(stretchG(1, 2)...)
	for range 3 {
		w.flags()
	}
	if reads() != 1 {
		t.Fatalf("%d reads go for a flag that says what the host has", reads())
	}
	w.saysKey(keyG(1), boxHandled)
	w.b.hears(70)
	w.pump()
	w.acks()
	w.saysKey(keyG(2), boxHandled)
	w.acks()
	if reads() != 2 {
		t.Fatalf("%d reads are out beside each other, want the one for number 70", reads())
	}
	p := pageOf(70)
	p.GivenAgain, p.RetryAfterMs = stretchG(1, 2), 4_000
	w.page(p)
	if reads() != 2 {
		t.Fatal("a read goes into the wait that the service has named")
	}
	w.after(5 * time.Second)
	if reads() != 3 {
		t.Fatalf("%d reads have gone, want one more after the wait", reads())
	}
	w.brings(stretchG(3, 4)...)
	w.hears(keysG(1, 2, 3, 4))
	if reads() != 3 {
		t.Errorf("%d reads have gone for two receipts, want one for both", reads())
	}
}

func TestInbox_RC21_WhatLeavesBeforeTheHostHadItHoldsTheOthers(t *testing.T) {
	t.Parallel()
	g := newGivenMail()
	g.takes(1, stretchG(100, 101))
	g.item(keyG(100)).isGone, g.item(keyG(100)).goneBy = true, 2
	if i := g.next(boxStart); i == nil || i.copy.Seq != 101 {
		t.Fatalf("%+v is next, want 101", i)
	}
	g.finishes(keyG(101))
	g.takes(2, stretchG(101, 102))
	if got := g.finished(); len(got) != 0 {
		t.Fatalf("a receipt names %+v, and no read since has shown what became of 100", got)
	}
	g.takes(3, stretchG(101, 102))
	if got := g.finished(); !slices.Equal(got, []native.SessionGivenID{idG(101)}) {
		t.Fatalf("a later read has passed 100, and a receipt names %+v", got)
	}
}

func TestInbox_RC16_APutOffAfterALostConnectionComesOnlyWithAPage(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(stretchG(1, 1)...)
	w.reconnect()
	w.brings()
	w.saysKey(keyG(1), boxNotNow)
	w.after(time.Minute)
	w.hears(keyG(1))
	w.flags()
	w.brings(stretchG(1, 1)...)
	w.hears(keysG(1, 1))
}

func TestInbox_RI8_WhatAPageBringsAgainReplacesTheTextOfAnOpenMessage(t *testing.T) {
	t.Parallel()
	w := newGivenCase(t, 16)
	w.flags()
	w.brings(stretchG(1, 1)...)
	w.reconnect()
	narrower := againAt(timeG, 1)
	narrower.Body = "a part is cut out"
	w.brings(narrower)
	w.saysKey(keyG(1), boxNotNow)
	w.after(5 * time.Second)
	w.hears(keysG(1, 1))
	if got := w.b.itemAt(keyG(1)).copy.Body; got != narrower.Body {
		t.Errorf("the host gets the text %q, want %q as the page under the new rights has it", got, narrower.Body)
	}
}

func TestInbox_Rule24_WhatIsGivenAgainOfAReplacedSessionEndsWithItsMailbox(t *testing.T) {
	t.Parallel()
	w := &givenCase{inboxCase: newInboxCase(t, 16)}
	p := pageFor(map[string]uint64{sessionA: 3, me: 0})
	for seq := uint64(1); seq <= 2; seq++ {
		c := againAt(timeG, seq)
		c.Session = sessionA
		p.GivenAgain = append(p.GivenAgain, c)
	}
	w.page(p.SessionMailPage)
	w.hears(keysG(1, 2))
	w.saysKey(keyG(1), boxNotNow)
	w.beatNames(map[string]uint64{me: 0})
	w.saysKey(keyG(2), boxHandled)
	w.acks()
	w.after(time.Minute)
	w.hears(keysG(1, 2))
	w.names()
	if got, want := w.b.unconfirmed(), []string{keyG(2)}; !slices.Equal(got, want) {
		t.Errorf("%q go on to the next session, want %q", got, want)
	}
}
