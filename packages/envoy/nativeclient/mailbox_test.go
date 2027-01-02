package nativeclient

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	me       = "ses_a"
	storeOne = "m1"
	storeTwo = "m2"
	logOne   = "l1"
	logTwo   = "l2"
)

var boxStart = time.Unix(1_800_000_000, 0)

type box struct {
	*mailbox
	t     *testing.T
	first listNumber
	open  map[string]bool
	given []string
	reads uint64
}

func newBox(t *testing.T) *box {
	return &box{mailbox: newMailbox(me), t: t, first: listNumber{logOne, 1}, open: map[string]bool{}}
}

func nameOf(seq uint64) string { return fmt.Sprint("copy ", seq) }

func spotOf(seq uint64) spot { return spot{Seq: seq, LogID: logOne, LogSeq: 100 * seq} }

func copyOf(seq uint64) native.SessionMailCopy {
	return native.SessionMailCopy{Session: me, Seq: seq, LogID: logOne, LogSeq: 100 * seq, MessageID: nameOf(seq)}
}

func pageOf(through uint64, seqs ...uint64) native.SessionMailPage {
	p := native.SessionMailPage{MailboxID: storeOne, LogID: logOne, Through: map[string]native.SessionPlace{me: spotOf(through)}}
	if through == 0 {
		p.Through[me] = spot{LogID: logOne}
	}
	for _, seq := range seqs {
		p.Copies = append(p.Copies, copyOf(seq))
	}
	return p
}

func (b *box) takesPage(p native.SessionMailPage, after *uint64) {
	b.t.Helper()
	var until time.Time
	if p.RetryAfterMs != 0 {
		until = boxStart.Add(waitOf(p.RetryAfterMs).wait)
	}
	b.reads++
	fresh, err := b.page(p, after, until, b.reads, b.reach, false, b.isHeld)
	if err != nil {
		b.t.Fatal(err)
	}
	for _, c := range fresh {
		b.gives(c.MessageID)
	}
}

func (b *box) isHeld(id string) bool { return b.open[id] }

func (b *box) gives(id string) {
	b.open[id] = true
	b.given = append(b.given, id)
}

func (b *box) start(through uint64, seqs ...uint64) {
	b.t.Helper()
	b.takesPage(pageOf(through, seqs...), nil)
}

func (b *box) live(before, seq uint64) fate {
	return b.liveAs(liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: storeOne, before: before, list: b.first})
}

func (b *box) liveAs(c liveCopy) fate {
	f := b.arrives(c, b.first, len(b.open) < mostOpen, b.reads, b.isHeld)
	if f == nextInLine {
		b.gives(c.id)
	}
	return f
}

func (b *box) handles(seqs ...uint64) {
	for _, seq := range seqs {
		delete(b.open, nameOf(seq))
		b.isHandled(nameOf(seq))
	}
}

func (b *box) isConfirmed(at spot, reads bool) {
	b.stands = at
	if !reads {
		b.forgets(map[*messages]uint64{b.messages: b.answered()}, true, b.isHeld)
	}
}

func (b *box) wantPlace(seq uint64) {
	b.t.Helper()
	at, moves := b.place()
	switch {
	case seq == 0 && moves:
		b.t.Errorf("a receipt names %d, want none", at.Seq)
	case seq != 0 && (!moves || at != spotOf(seq)):
		b.t.Errorf("a receipt names %+v (%t), want %+v", at, moves, spotOf(seq))
	case moves && !b.isWithin(at):
		b.t.Errorf("the place %+v lies outside the reading", at)
	}
}

func (b *box) wantGiven(seqs ...uint64) {
	b.t.Helper()
	var want []string
	for _, seq := range seqs {
		want = append(want, nameOf(seq))
	}
	if !slices.Equal(b.given, want) {
		b.t.Errorf("the host was given %q, want %q", b.given, want)
	}
}

func (b *box) wantReach(seq uint64) {
	b.t.Helper()
	if b.reach != seq {
		b.t.Errorf("the next read names %d as heard of, want %d", b.reach, seq)
	}
}

func TestBox_LV_ALiveCopyGoesOnOnlyInItsPlace(t *testing.T) {
	t.Parallel()
	good := func() liveCopy {
		return liveCopy{seenCopy: seenCopy{spotOf(41), nameOf(41)}, store: storeOne, before: 40, list: listNumber{logOne, 9}}
	}
	for _, run := range []struct {
		name  string
		set   func(*box)
		copy  func(*liveCopy)
		want  fate
		reach uint64
	}{
		{name: "it is the next one", want: nextInLine},
		{name: "one before it is lost", copy: func(c *liveCopy) { c.before = 39 }, reach: 41},
		{name: "it is here already", copy: func(c *liveCopy) { c.spot = spotOf(40) }},
		{name: "no page has come", set: func(b *box) { b.connected() }, reach: 41},
		{name: "a copy was put off", set: func(b *box) { b.again() }, reach: 41},
		{name: "the page has more", set: func(b *box) { b.more = true }, reach: 41},
		{name: "the page names a wait", set: func(b *box) { b.until = boxStart }, reach: 41},
		{name: "16 are open", set: func(b *box) {
			for i := range uint64(mostOpen) {
				b.open[nameOf(i)] = true
			}
		}, reach: 41},
		{name: "an older list made it", copy: func(c *liveCopy) { c.list.seq = 8 }, reach: 41},
		{name: "a list of another log made it", copy: func(c *liveCopy) { c.list = listNumber{logTwo, 99} }, reach: 41},
		{name: "it is the entry of a gap", copy: func(c *liveCopy) { c.isGap = true }, reach: 41},
		{name: "the host has its message", set: func(b *box) { b.known[nameOf(41)], b.open[nameOf(41)] = &message{}, true }, want: alreadyKnown},
		{name: "the host has handled its message", set: func(b *box) { b.known[nameOf(41)] = &message{end: endHandled} }, want: alreadyKnown},
	} {
		t.Run(run.name, func(t *testing.T) {
			b := newBox(t)
			b.first = listNumber{logOne, 9}
			b.start(40)
			c := good()
			if run.set != nil {
				run.set(b)
			}
			if run.copy != nil {
				run.copy(&c)
			}
			before := b.number
			if got := b.liveAs(c); got != run.want {
				t.Errorf("its fate is %d, want %d", got, run.want)
			}
			b.wantReach(run.reach)
			if moved := b.number != before; moved != (run.want != dropped) {
				t.Errorf("the number moved %t from %+v to %+v", moved, before, b.number)
			}
		})
	}
}

func TestBox_LV11_AGapEntryIsRead(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(40)
	b.liveAs(liveCopy{seenCopy: seenCopy{spot: spotOf(41)}, store: storeOne, before: 40, list: b.first, isGap: true})
	b.live(41, 42)
	b.wantGiven()
	b.wantReach(42)
	after := uint64(40)
	b.takesPage(pageOf(42, 42), &after)
	b.wantGiven(42)
	b.wantReach(0)
	b.handles(42)
	b.wantPlace(42)
}

func TestBox_LV12_AnotherStore(t *testing.T) {
	t.Parallel()
	for _, live := range []bool{true, false} {
		t.Run(fmt.Sprintf("a live copy comes %t", live), func(t *testing.T) {
			b := newBox(t)
			b.start(48213)
			b.hears(48220)
			if live {
				b.liveAs(liveCopy{seenCopy: seenCopy{spotOf(48214), nameOf(48214)}, store: storeTwo, before: 48213, list: b.first})
				b.wantReach(48220)
				if !b.otherStore {
					t.Error("no read is due after a copy of another store")
				}
			}
			b.moved(storeTwo)
			b.wantReach(0)
			b.wantPlace(0)
			p := pageOf(47500, 47499, 47500)
			p.MailboxID = storeTwo
			b.takesPage(p, nil)
			b.wantGiven(47499, 47500)
			b.handles(47499, 47500)
			b.wantPlace(47500)
		})
	}
}

func TestBox_RD3_APageWithoutProgress(t *testing.T) {
	t.Parallel()
	after := uint64(40)
	stands := pageOf(40)
	stands.More = true
	other := pageOf(41, 41)
	other.MailboxID = storeTwo
	unnamed := pageOf(41, 41)
	unnamed.Through = nil
	for _, run := range []struct {
		page native.SessionMailPage
		want error
	}{{stands, errNoProgress}, {unnamed, errNoMailbox}} {
		b := newBox(t)
		b.start(40)
		number, places := b.number, slices.Clone(b.places)
		if _, err := b.page(run.page, &after, time.Time{}, 2, 0, false, b.isHeld); !errors.Is(err, run.want) {
			t.Errorf("the page is read with %v, want %v", err, run.want)
		}
		if b.number != number || !slices.Equal(b.places, places) {
			t.Errorf("a page that cannot be read makes of %+v and %+v this: %+v and %+v", number, places, b.number, b.places)
		}
	}
}

func TestBox_RD5_ACopyThatWasPutOffHoldsThePlace(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(5, 1, 2, 3, 4, 5)
	b.connected()
	b.wantPlace(0)
	b.start(5, 1, 2, 3, 4, 5)
	b.wantGiven(1, 2, 3, 4, 5)
	b.handles(1)
	for _, seq := range []uint64{2, 3, 4, 5} {
		delete(b.open, nameOf(seq))
	}
	b.again()
	b.wantPlace(1)
	if got := b.live(5, 6); got != dropped {
		t.Errorf("a live copy goes on past those that were put off: %d", got)
	}
	b.isConfirmed(spotOf(1), false)
	b.given = nil
	b.start(6, 2, 3, 4, 5, 6)
	b.wantGiven(2, 3, 4, 5, 6)
}

func TestBox_RD6_ACopyComesBelowTheNumber(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(8, 6, 8)
	b.handles(8)
	b.connected()
	b.start(8, 6, 7, 8)
	b.wantGiven(6, 8, 7)
	b.handles(6)
	b.wantPlace(6)
	b.handles(7)
	b.wantPlace(8)
}

func TestBox_RD9_WhatIsOpenStaysInEachReading(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(7, 5, 6, 7)
	b.connected()
	b.start(43)
	b.wantGiven(5, 6, 7)
	b.wantPlace(0)
	b.handles(5)
	b.wantPlace(5)
	b.isConfirmed(spotOf(5), false)
	b.handles(6)
	b.wantPlace(6)
	b.handles(7)
	b.wantPlace(43)
}

func TestBox_RD11_AnOlderPageTakesNoNumberBack(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(10)
	after := uint64(10)
	b.live(10, 11)
	b.handles(11)
	b.isConfirmed(spotOf(11), true)
	b.takesPage(pageOf(10), &after)
	b.forgets(map[*messages]uint64{b.messages: b.answered()}, true, b.isHeld)
	if got := b.live(11, 12); got != nextInLine {
		t.Errorf("the next live copy does not go on: %d", got)
	}
	b.wantGiven(11, 12)
}

func TestBox_RC1_NoPlacePassesAnOpenCopy(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(5, 1, 2, 3, 4, 5)
	for _, step := range []struct{ handles, place uint64 }{{2, 0}, {1, 2}, {5, 2}, {3, 3}, {4, 5}} {
		b.handles(step.handles)
		b.wantPlace(step.place)
	}
}

func TestBox_RC3_HiddenCopiesArePassed(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(9, 5, 9)
	b.handles(5)
	b.wantPlace(5)
	b.handles(9)
	b.wantPlace(9)
	b = newBox(t)
	b.start(8, 5)
	b.wantPlace(0)
	b.handles(5)
	b.wantPlace(8)
}

func TestBox_RC6_ThePlaceStaysWithinTheReading(t *testing.T) {
	t.Parallel()
	for _, openAfter := range []bool{false, true} {
		t.Run(fmt.Sprintf("a later copy is open %t", openAfter), func(t *testing.T) {
			b := newBox(t)
			b.start(8, 5, 7, 8)
			b.handles(5, 7)
			if !openAfter {
				b.handles(8)
			}
			b.connected()
			b.wantPlace(0)
			p := pageOf(5, 5)
			p.RetryAfterMs = 3000
			b.takesPage(p, nil)
			b.wantPlace(5)
			after := uint64(5)
			b.given = nil
			b.takesPage(pageOf(8, 6, 7, 8), &after)
			b.wantGiven(6)
			b.wantPlace(5)
			b.handles(6)
			if openAfter {
				b.wantPlace(7)
			} else {
				b.wantPlace(8)
			}
		})
	}
}

func TestBox_RC12_HandledNamesOnlyWhatTheHostHandled(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(7, 5, 6, 7)
	b.handles(5)
	b.isRefused(nameOf(6), 6)
	if h := b.mailbox.handled; h == nil || h.MessageID != nameOf(5) || h.LogSeq != 500 {
		t.Errorf("the receipt names %+v as handled, want the fifth", h)
	}
	b.handles(7)
	if h := b.mailbox.handled; h.MessageID != nameOf(7) {
		t.Errorf("the receipt names %+v as handled, want the seventh", h)
	}
}

func TestBox_RC14_HiddenCopiesAloneMoveThePlace(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(40)
	b.isConfirmed(spotOf(40), false)
	after := uint64(40)
	b.takesPage(pageOf(43), &after)
	b.wantPlace(43)
	if b.mailbox.handled != nil {
		t.Errorf("the receipt names %+v as handled, want nothing new", b.mailbox.handled)
	}
}

func TestBox_RC15_AMessageWithTwoNumbers(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(41, 40, 41)
	second := copyOf(45)
	second.MessageID = nameOf(40)
	p := pageOf(45, 42, 43, 44)
	p.Copies = append(p.Copies, second)
	after := uint64(41)
	b.takesPage(p, &after)
	b.wantGiven(40, 41, 42, 43, 44)
	b.handles(40)
	b.wantPlace(40)
	b.isConfirmed(spotOf(40), false)
	b.handles(41, 42, 43, 44)
	b.wantPlace(45)
	b.isConfirmed(spotOf(45), false)
	if len(b.known) != 0 {
		t.Errorf("%d messages are kept though the place has passed all", len(b.known))
	}
}

func TestBox_LO1_TheMailboxesAreRestored(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(7, 1, 2, 3, 4, 5, 6, 7)
	b.handles(1, 2)
	b.moved(storeTwo)
	b.wantPlace(0)
	p := pageOf(3)
	p.MailboxID = storeTwo
	for i, seq := range []uint64{1, 2, 3} {
		c := copyOf(uint64(i + 1))
		c.MessageID = nameOf(seq)
		p.Copies = append(p.Copies, c)
	}
	b.takesPage(p, nil)
	b.wantGiven(1, 2, 3, 4, 5, 6, 7)
	b.wantPlace(2)
	b.handles(3)
	b.wantPlace(3)
}

func TestBox_LO8_CopiesOfTwoLogs(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(6, 5, 6)
	seven := copyOf(7)
	seven.LogID, seven.LogSeq = logTwo, 3
	p := pageOf(7)
	p.LogID, p.Through[me] = logTwo, spot{Seq: 7, LogID: logTwo, LogSeq: 3}
	p.Copies = append(p.Copies, seven)
	after := uint64(6)
	b.takesPage(p, &after)
	b.handles(5, 7)
	b.wantPlace(5)
	if h := b.mailbox.handled; h.LogID != logTwo || h.LogSeq != 3 {
		t.Errorf("the receipt names %+v as handled, want the seventh under its own log", h)
	}
	b.handles(6)
	if at, _ := b.place(); at != p.Through[me] {
		t.Errorf("the place is %+v, want the seventh under its own log", at)
	}
	if h := b.mailbox.handled; h.LogID != logTwo {
		t.Errorf("an older log takes %+v back", h)
	}
}

func TestBox_ReadsForgetNothingThatAPageCanBring(t *testing.T) {
	t.Parallel()
	b := newBox(t)
	b.start(5, 5)
	after := uint64(4)
	b.handles(5)
	b.isConfirmed(spotOf(5), true)
	b.takesPage(pageOf(5, 5), &after)
	b.wantGiven(5)
	b.forgets(map[*messages]uint64{b.messages: b.answered()}, true, b.isHeld)
	if len(b.known) != 0 {
		t.Errorf("%d messages are kept with no read open", len(b.known))
	}
}

func TestBox_RC1_EveryOrderOfFive(t *testing.T) {
	t.Parallel()
	var orders [][]uint64
	var grow func(order, left []uint64)
	grow = func(order, left []uint64) {
		if len(left) == 0 {
			orders = append(orders, order)
		}
		for i := range left {
			grow(append(slices.Clone(order), left[i]), slices.Delete(slices.Clone(left), i, i+1))
		}
	}
	grow(nil, []uint64{1, 2, 3, 4, 5})
	if len(orders) != 120 {
		t.Fatalf("%d orders, want 120", len(orders))
	}
	for _, order := range orders {
		b := newBox(t)
		b.start(5, 1, 2, 3, 4, 5)
		handled := map[uint64]bool{}
		for _, seq := range order {
			b.handles(seq)
			handled[seq] = true
			lowest := uint64(1)
			for handled[lowest] {
				lowest++
			}
			if at, moves := b.place(); moves && at.Seq >= lowest {
				t.Errorf("%s: the place is %d while %d is open", strings.Trim(fmt.Sprint(order), "[]"), at.Seq, lowest)
			} else if moves {
				b.isConfirmed(at, false)
			}
			if b.answered() != lowest-1 {
				t.Errorf("%v: the place is %d, want %d", order, b.answered(), lowest-1)
			}
		}
	}
}

func TestBox_RD11_OverlappingPagesKeepOnePositionPerCopy(t *testing.T) {
	b := newBox(t)
	b.start(3, 1, 2, 3)
	after := uint64(0)
	for range 100 {
		b.takesPage(pageOf(3, 1, 2, 3), &after)
	}
	for seq := uint64(1); seq <= 3; seq++ {
		if copies := b.known[nameOf(seq)].copies; len(copies) != 1 || copies[0].spot != spotOf(seq) {
			t.Fatalf("copy %d is kept as %+v, want it once", seq, copies)
		}
	}
	if len(b.places) != 0 {
		t.Fatalf("the places %+v are kept beside the copies, want none", b.places)
	}
	b.wantGiven(1, 2, 3)
}

func TestBox_LV12_AnotherMailboxGivesItsLowNumbersToAReadThatNamedNone(t *testing.T) {
	b := newBox(t)
	b.start(3, 1, 2, 3)
	b.takesPage(pageWith(storeTwo, 1, numbered(1, "another")), nil)
	if want := []string{nameOf(1), nameOf(2), nameOf(3), "another"}; !slices.Equal(b.given, want) {
		t.Fatalf("the host is given %q, want %q", b.given, want)
	}
}
