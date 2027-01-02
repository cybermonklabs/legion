package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func (w *inboxCase) readIsPutOff(wait uint64) {
	w.t.Helper()
	w.mail = nil
	refused := &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: wait}}
	if _, err := w.b.paged(w.b.read.number, refused, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.pump()
}

func TestInbox_SU24_NoReadOfTheReplacedMailboxSucceedsForTenMinutes(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 2)
	w.page(pageOf(4, 1, 2, 3, 4))
	w.beatNames(map[string]uint64{me: 4, sessionA: 2})
	w.answers(nameOf(1), nameOf(2))
	w.settles(nil)
	w.calls = nil
	began := w.now
	for w.now.Before(began.Add(10 * time.Minute)) {
		w.readNames(map[string]uint64{})
		w.readIsPutOff(30_000)
		w.beatNames(map[string]uint64{me: 4, sessionA: 2})
		w.live(4, 5)
		if w.mail != nil {
			t.Fatalf("a heartbeat or a live copy ends the wait that the service named, %s after the start", w.now.Sub(began))
		}
		w.after(30 * time.Second)
	}
	if n := len(w.calls); n != 20 {
		t.Errorf("%d reads went out in ten minutes, want one every 30 seconds", n)
	}
	w.hears("copy 1; copy 2")
	if w.mail == nil || w.mail.Reach != 5 {
		t.Fatalf("the read is %+v, want one that names the live copy 5", w.mail)
	}
	w.page(pageFor(map[string]uint64{sessionA: 0, me: 5}).with(me, 3, 4, 5).waits())
	w.hears("copy 1; copy 2; copy 3; copy 4")
	w.answers(nameOf(3))
	w.settles(nil)
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5")
}

func TestInbox_SU24_OwnMailGoesOnBesideAnOpenCopyOfTheReplacedMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageFor(map[string]uint64{sessionA: 1, me: 1}).with(sessionA, 1).with(me, 1).SessionMailPage)
	w.calls = nil
	for seq := uint64(2); seq < 8; seq++ {
		w.beatNames(map[string]uint64{me: seq - 1, sessionA: 1})
		w.live(seq-1, seq)
		w.after(90 * time.Second)
	}
	w.sees("", "A 1; copy 1; copy 2; copy 3; copy 4; copy 5; copy 6; copy 7")
}

func TestInbox_GP9_TheTimesOfTheOwnMailSayNothingOfALossInTheReplacedMailbox(t *testing.T) {
	t.Parallel()
	for _, wasWhole := range []bool{true, false} {
		t.Run(fmt.Sprint("a heartbeat has shown the replaced mailbox whole ", wasWhole), func(t *testing.T) {
			w := newInboxCase(t, 16)
			beats := func(newest, newestOfA uint64, hasGap bool) (at time.Time) {
				others := map[string]uint64{me: newest}
				if newestOfA != 0 {
					others[sessionA] = newestOfA
				}
				w.beats(boxBeat{store: storeOne, newest: newest, others: others, words: w.b.words, receipts: w.b.receipts, confirms: true, gaps: hasGap})
				at = w.now.Add(w.beaten)
				w.pump()
				return at
			}
			ofA := func(want time.Time) {
				t.Helper()
				if got := w.b.others[sessionA].nothingMissing; !got.Equal(want) {
					t.Errorf("nothing was missing in A's mailbox at %s, want %s", got, want)
				}
			}
			w.page(pageOf(1, 1))
			own := beats(1, 0, false)
			if !w.b.nothingMissing.Equal(own) {
				t.Fatalf("nothing was missing in the own mailbox at %s, want %s", w.b.nothingMissing, own)
			}
			w.after(time.Hour)
			beats(1, 2, false)
			ofA(time.Time{})
			w.page(pageFor(map[string]uint64{sessionA: 2, me: 1}).with(sessionA, 1, 2).with(me, 1).SessionMailPage)
			ofA(time.Time{})
			var whole time.Time
			if wasWhole {
				whole = beats(1, 2, false)
			}
			ofA(whole)
			w.live(1, 2)
			w.says(2, boxHandled)
			w.after(48 * time.Hour)
			beats(2, 3, false)
			ofA(whole)
			lost := caseGap(5)
			lost.Session, lost.LastLost, lost.OpenStart = sessionA, 3, true
			p := pageFor(map[string]uint64{sessionA: 3, me: 2})
			p.Gaps = pageGaps(lost)
			w.page(p.SessionMailPage)
			if got := w.b.items[slices.IndexFunc(w.b.items, func(i *boxItem) bool { return i.gap != nil })].gap; *got != lost {
				t.Errorf("the host is told of %+v, want the gap as the service gave it: %+v", *got, lost)
			}
			w.live(2, 3)
			w.says(3, boxHandled)
			w.after(time.Hour)
			for _, hasGap := range []bool{false, true} {
				beats(3, 3, hasGap)
				ofA(whole)
			}
		})
	}
}

func TestInbox_HB10_NoReadNamesMoreMailboxesThanAPageHolds(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1))
	newest := map[string]uint64{me: 1}
	p := pageFor(map[string]uint64{me: 1})
	for n := range 70 {
		session := fmt.Sprintf("01a2a80a-e8ad-7241-9081-%012d", n)
		newest[session], p.Through[session] = 1, spotOf(1)
	}
	w.beatNames(newest)
	w.page(p.SessionMailPage)
	w.b.hears(2)
	w.pump()
	if w.mail == nil || len(w.mail.After) != native.SessionMaxMailboxes {
		t.Fatalf("the read names %d of 71 mailboxes, want %d", len(w.mail.After), native.SessionMaxMailboxes)
	}
	if _, isNamed := w.mail.After[me]; !isNamed {
		t.Error("the read leaves the session's own mailbox out")
	}
}

func TestInbox_RD12_AReadFromBeforeAResetBringsNothingOfThatMailboxAlone(t *testing.T) {
	t.Parallel()
	for _, resets := range []string{me, sessionA} {
		t.Run(strings.Join(shortSessions(resets), ""), func(t *testing.T) {
			other := map[string]string{me: sessionA, sessionA: me}[resets]
			name := func(seq uint64) string { return inheritedName(resets, seq) }
			w := newInboxCase(t, 16)
			first := pageFor(map[string]uint64{resets: 5, other: 1}).with(other, 1).with(resets, 1, 2, 3, 4, 5).SessionMailPage
			w.page(first)
			w.reconnect()
			w.page(first)
			w.b.hears(7)
			w.b.others[sessionA].hears(7)
			w.pump()
			w.readNames(map[string]uint64{resets: 5, other: 1})
			early := pageFor(map[string]uint64{resets: 6, other: 2}).with(resets, 6).with(other, 2).SessionMailPage
			w.answers(name(1))
			w.settles(nil)
			for seq := uint64(2); seq <= 5; seq++ {
				w.saysKey(name(seq), boxNotNow)
			}
			w.heard = nil
			w.page(early)
			if got := strings.Join(w.heard, "; "); strings.Contains(got, name(6)) {
				t.Errorf("the earlier read brings %q, want nothing of the mailbox that is read again", got)
			}
			if r := w.receipt; r != nil && r.Places[resets].Seq > 1 {
				t.Errorf("a receipt names %d, and the host has handled the first message alone", r.Places[resets].Seq)
			}
			w.after(5 * time.Second)
			if w.mail == nil {
				t.Fatal("no read goes after the reset")
			}
			if after, isNamed := w.mail.After[resets]; isNamed {
				t.Fatalf("the read after the reset names %d in that mailbox", after)
			}
			second := pageFor(map[string]uint64{resets: 6, other: 2}).with(resets, 2, 3, 4, 5, 6)
			if w.mail.After[other] < 2 {
				second = second.with(other, 1, 2)
			}
			w.page(second.SessionMailPage)
			of := func(session string) (heard []string) {
				for _, key := range w.heard {
					if slices.ContainsFunc(slices.Concat(second.Copies, early.Copies), func(c native.SessionMailCopy) bool { return c.Session == session && c.MessageID == key }) {
						heard = append(heard, key)
					}
				}
				return heard
			}
			if got, want := of(resets), []string{name(2), name(3), name(4), name(5), name(6)}; !slices.Equal(got, want) {
				t.Errorf("after the reset the host gets %q of that mailbox, want %q", got, want)
			}
			if got, want := of(other), []string{inheritedName(other, 2)}; !slices.Equal(got, want) {
				t.Errorf("the host gets %q of the other mailbox, want %q once", got, want)
			}
		})
	}
}

func TestInbox_SU27_ThePlacePassesACopyThatNoPageNames(t *testing.T) {
	t.Parallel()
	for _, isLast := range []bool{false, true} {
		t.Run(fmt.Sprint("it is the last one ", isLast), func(t *testing.T) {
			w := newInboxCase(t, 16)
			p := pageFor(map[string]uint64{sessionA: 3, me: 1}).with(sessionA, 1)
			want := "A 1; A 3; copy 1"
			if isLast {
				p, want = p.with(sessionA, 2), "A 1; A 2; copy 1"
			} else {
				p = p.with(sessionA, 3)
			}
			w.page(p.with(me, 1).SessionMailPage)
			w.hears(want)
			w.answers(strings.Split(want, "; ")...)
			w.settles(map[string]spot{sessionA: spotOf(3), me: spotOf(1)})
			if len(w.refusals) != 0 {
				t.Errorf("the library refuses %+v, and nobody has shown it that copy", w.refusals)
			}
		})
	}
}
