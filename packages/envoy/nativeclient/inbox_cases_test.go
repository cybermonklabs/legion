package nativeclient

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
)

func inboxForCase(t *testing.T, slots int) *inbox {
	t.Helper()
	limits := searchLimits()
	limits.open = slots
	b := newInbox(me, limits)
	b.connect(boxStart)
	b.list(listNumber{logOne, 1})
	b.next(boxStart)
	return b
}

func inboxPage(t *testing.T, b *inbox, p native.SessionMailPage, now time.Time) {
	t.Helper()
	if err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, now); err != nil {
		t.Fatalf("the page was rejected with %v, want it accepted", err)
	}
}

func inboxGave(t *testing.T, b *inbox, g boxGive, failed bool, now time.Time) {
	t.Helper()
	b.gave(g.key, g.given, failed, now)
}

func TestInbox_RD1_TheNextPageWaitsForTheHostCall(t *testing.T) {
	handled, notNow := boxHandled, boxNotNow
	for _, run := range []struct {
		name   string
		inside *boxWord
		failed bool
		reads  bool
	}{
		{name: "given", reads: true},
		{name: "given and handled inside", inside: &handled, reads: true},
		{name: "given and put off inside", inside: &notNow},
		{name: "failed", failed: true},
		{name: "handled inside a failed call", inside: &handled, failed: true, reads: true},
		{name: "put off inside a failed call", inside: &notNow, failed: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			b := inboxForCase(t, 16)
			p := pageOf(1, 1)
			p.More = true
			inboxPage(t, b, p, boxStart)
			due := b.next(boxStart)
			if len(due.gives) != 1 || due.mail != nil {
				t.Fatalf("the last copy is being handed over: gives %v, read %v", due.gives, due.mail)
			}
			g := due.gives[0]
			if run.inside != nil {
				b.said(g.key, g.given, *run.inside, native.SessionRefuseReason{}, boxStart)
			}
			if b.next(boxStart).mail != nil {
				t.Fatal("the next page goes before the host call ends")
			}
			inboxGave(t, b, g, run.failed, boxStart)
			if read := b.next(boxStart).mail != nil; read != run.reads {
				t.Fatalf("read after the host call = %t, want %t", read, run.reads)
			}
		})
	}
}

func TestInbox_RD1_AnOlderHandoverDoesNotHoldTheFirstRead(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(1, 1), boxStart)
	g := b.next(boxStart).gives[0]
	b.disconnect()
	b.connect(boxStart)
	b.list(listNumber{logOne, 1})
	if b.next(boxStart).mail == nil {
		t.Fatal("the first page waits for the older handover")
	}
	p := pageOf(1, 1)
	p.More = true
	inboxPage(t, b, p, boxStart)
	if b.next(boxStart).mail != nil {
		t.Fatal("the next page does not wait for the handover named by this reading")
	}
	inboxGave(t, b, g, false, boxStart)
	if b.next(boxStart).mail == nil {
		t.Fatal("the next page stays held after the handover ends")
	}
}

type inboxCase struct {
	t        *testing.T
	b        *inbox
	now      time.Time
	heard    []string
	calls    []string
	given    map[string]uint64
	mail     *native.SessionMailRequest
	receipt  *native.SessionReceiptRequest
	refusals []native.SessionRefuseRequest
}

func newInboxCase(t *testing.T, slots int) *inboxCase {
	t.Helper()
	w := &inboxCase{t: t, b: inboxForCase(t, slots), now: boxStart, given: map[string]uint64{}}
	w.mail = &native.SessionMailRequest{After: map[string]uint64{}}
	w.calls = []string{"mail after=map[] reach=0"}
	return w
}

func (w *inboxCase) pump() {
	w.t.Helper()
	for range 40 {
		d := w.b.next(w.now)
		if d.unsafe {
			w.t.Fatal("the receipt's safety check failed")
		}
		for _, g := range d.gives {
			w.heard = append(w.heard, g.key)
			w.given[g.key] = g.given
			w.b.gave(g.key, g.given, false, w.now)
		}
		if r := d.mail; r != nil {
			w.mail = r
			w.calls = append(w.calls, fmt.Sprintf("mail after=%v reach=%d", r.After, r.Reach))
		}
		if r := d.receipt; r != nil {
			w.receipt = r
			w.calls = append(w.calls, fmt.Sprintf("receipt %d gaps=%d", r.Places[me].Seq, len(r.Gaps)))
		}
		for _, r := range d.refusals {
			w.refusals = append(w.refusals, r)
			w.calls = append(w.calls, fmt.Sprintf("refuse %d %s", r.Seq, r.Reason.Kind))
		}
		if len(d.gives) == 0 && d.mail == nil && d.receipt == nil && len(d.refusals) == 0 {
			return
		}
	}
	w.t.Fatal("the core keeps finding work due")
}

func (w *inboxCase) page(p native.SessionMailPage) {
	w.t.Helper()
	if w.b.read.number == 0 {
		w.t.Fatal("a page arrives without a read")
	}
	w.mail = nil
	inboxPage(w.t, w.b, p, w.now)
	w.pump()
}

func (w *inboxCase) live(before, seq uint64) {
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: w.b.store, before: before, list: w.b.first}, copyOf(seq), w.now)
	w.pump()
}

func (w *inboxCase) says(seq uint64, word boxWord) {
	w.saysKey(nameOf(seq), word)
}

func (w *inboxCase) saysKey(key string, word boxWord) {
	w.t.Helper()
	if w.given[key] == 0 {
		w.t.Fatalf("the host has not been called with %s", key)
	}
	w.b.said(key, w.given[key], word, native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindHostRefused}}, w.now)
	w.pump()
}

func (w *inboxCase) after(d time.Duration) {
	w.now = w.now.Add(d)
	w.pump()
}

func (w *inboxCase) reconnect() {
	w.b.disconnect()
	w.b.connect(w.now)
	w.b.list(listNumber{logOne, 1})
	w.mail, w.receipt = nil, nil
	w.pump()
}

func (w *inboxCase) confirms() {
	w.t.Helper()
	if w.receipt == nil {
		w.t.Fatal("no receipt to answer")
	}
	r := w.receipt
	w.receipt = nil
	w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: w.b.store, LogID: w.b.log, Places: r.Places,
	}}, w.now)
	w.pump()
}

func (w *inboxCase) sees(calls, heard string) {
	w.t.Helper()
	if got := strings.Join(w.calls, "; "); got != calls {
		w.t.Errorf("calls:\n%s\nwant:\n%s", got, calls)
	}
	if got := strings.Join(w.heard, "; "); got != heard {
		w.t.Errorf("host heard:\n%s\nwant:\n%s", got, heard)
	}
}

func (w *inboxCase) hears(want string) {
	w.t.Helper()
	if got := strings.Join(w.heard, "; "); got != want {
		w.t.Fatalf("the host heard %q, want %q", got, want)
	}
}

func (w *inboxCase) receiptsAt(want spot) {
	w.t.Helper()
	if w.receipt == nil || w.receipt.Places[me] != want {
		w.t.Fatalf("the receipt is %+v, want the own mailbox's place %+v", w.receipt, want)
	}
}

func seqs(from, through uint64) (out []uint64) {
	for n := from; n <= through; n++ {
		out = append(out, n)
	}
	return out
}

func TestInbox_LV1_ThreeLiveCopiesNeedNoRead(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.live(0, 1)
	w.live(1, 2)
	w.live(2, 3)
	w.sees("mail after=map[] reach=0", "copy 1; copy 2; copy 3")
}

func TestInbox_LV2_AHoleNamesReachAndKeepsTheWait(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.calls = nil
	w.live(41, 42)
	if w.mail == nil || w.mail.Reach != 42 || len(w.b.items) != 0 {
		t.Fatalf("the dropped live copy is not read with reach 42: %+v", w.mail)
	}
	w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 1000}}, w.now)
	w.mail = nil
	w.after(999 * time.Millisecond)
	if w.mail != nil {
		t.Fatal("the read shortens the service's wait")
	}
	w.after(time.Millisecond)
	w.page(pageOf(42, 41, 42))
	w.sees("mail after=map[ses_a:40] reach=42; mail after=map[ses_a:40] reach=42", "copy 41; copy 42")
}

func TestInbox_LV3_TheHeartbeatFindsTheLastLostCopy(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.beats(boxBeat{store: storeOne, newest: 41}, w.now)
	w.pump()
	w.page(pageOf(41, 41))
	w.sees("mail after=map[] reach=0; receipt 40 gaps=0; mail after=map[ses_a:40] reach=41", "copy 41")
}

func TestInbox_LV4_AFullRowDropsLiveCopiesAndReadsOnce(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(16, seqs(1, 16)...))
	for n := uint64(17); n <= 20; n++ {
		w.live(n-1, n)
	}
	if w.mail != nil || len(w.b.items) != 16 {
		t.Fatal("a full row retains live text or starts a read")
	}
	w.says(1, boxHandled)
	w.page(pageOf(20, 17, 18, 19, 20))
	if got := strings.Join(w.heard[16:], "; "); got != "copy 17" {
		t.Fatalf("after one free slot the host heard %q", got)
	}
	if len(w.calls) != 3 || w.calls[1] != "mail after=map[ses_a:16] reach=20" {
		t.Fatalf("calls %q", w.calls)
	}
}

func TestInbox_LV5_TwentyCopiesStayAheadOfLiveMail(t *testing.T) {
	w := newInboxCase(t, 5)
	w.page(pageOf(20, seqs(1, 20)...))
	w.live(20, 21)
	for n := uint64(1); n <= 20; n++ {
		w.says(n, boxHandled)
	}
	w.page(pageOf(21, 21))
	if len(w.heard) != 21 {
		t.Fatalf("host heard %q", w.heard)
	}
	for i, key := range w.heard {
		if key != nameOf(uint64(i+1)) {
			t.Fatalf("host heard %q", w.heard)
		}
	}
}

func TestInbox_LV7_NoLiveCopyPrecedesTheFirstPage(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(2), nameOf(2)}, store: storeOne, before: 1, list: listNumber{logOne, 1}}, copyOf(2), w.now)
	w.pump()
	w.page(pageOf(2, 1, 2))
	w.sees("mail after=map[] reach=0", "copy 1; copy 2")
}

func TestInbox_LV8_AnOlderListCannotDeliverLiveText(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.list(listNumber{logOne, 10})
	w.page(pageOf(40))
	w.confirms()
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(41), nameOf(41)}, store: storeOne, before: 40, list: listNumber{logOne, 9}}, copyOf(41), w.now)
	w.pump()
	w.page(pageOf(41))
	w.sees("mail after=map[] reach=0; receipt 40 gaps=0; mail after=map[ses_a:40] reach=41; receipt 41 gaps=0", "")
}

func TestInbox_LV10_TheMailboxBeforeControlsLiveOrder(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(42))
	w.confirms()
	w.live(43, 44)
	w.page(pageOf(44, 43, 44))
	w.sees("mail after=map[] reach=0; receipt 42 gaps=0; mail after=map[ses_a:42] reach=44", "copy 43; copy 44")
}

func TestInbox_LV11_AGapEntryComesFromThePage(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(41), nameOf(41)}, store: storeOne, before: 40, list: listNumber{logOne, 1}, isGap: true}, copyOf(41), w.now)
	w.pump()
	w.live(41, 42)
	g := native.SessionMailPageGap{GapID: callID(1), Kind: "lost", Session: me, MailboxID: storeOne, LastLost: 41, Since: 1}
	p := pageOf(42, 42)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.says(42, boxHandled)
	w.confirms()
	if !slices.Equal(w.heard, []string{gapKey(g.GapID), "copy 42"}) || w.receipt.Places[me].Seq != 42 {
		t.Fatalf("host %q, receipt %+v", w.heard, w.receipt)
	}
}

func TestInbox_LV12_ANewStoreReadsWithoutOldReach(t *testing.T) {
	for _, live := range []bool{true, false} {
		t.Run(fmt.Sprint(live), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(48213))
			w.confirms()
			w.b.hears(48220)
			if live {
				w.b.live(liveCopy{seenCopy: seenCopy{spotOf(48214), nameOf(48214)}, store: storeTwo, before: 48213, list: w.b.first}, copyOf(48214), w.now)
				w.pump()
			} else {
				w.pump()
			}
			w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo}}, w.now)
			w.pump()
			if w.mail == nil || len(w.mail.After) != 0 || w.mail.Reach != 0 || w.mail.MailboxID != "" {
				t.Fatalf("new read %+v", w.mail)
			}
			p := pageOf(47500, 47499, 47500)
			p.MailboxID = storeTwo
			w.page(p)
			w.hears("copy 47499; copy 47500")
		})
	}
}

func TestInbox_LV13_ReconnectsKeepOpenCopiesAndRejectOldEvents(t *testing.T) {
	for _, late := range []bool{false, true} {
		t.Run(fmt.Sprint(late), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40, 38, 39, 40))
			for range 14 {
				w.after(9 * time.Minute)
				old := w.b.read.number
				w.b.disconnect()
				if late {
					w.live(40, 41)
				}
				w.b.paged(old, &native.SessionCallAnswer[native.SessionMailPage]{Result: new(native.SessionMailPage)}, w.now)
				w.b.connect(w.now)
				w.b.list(listNumber{logOne, 1})
				w.pump()
				if w.receipt != nil {
					t.Fatal("receipt before the first page")
				}
				w.page(pageOf(41, 38, 39, 40, 41))
			}
			w.hears("copy 38; copy 39; copy 40; copy 41")
		})
	}
}

func TestInbox_RD1_ThreePagesDeliverTwoHundredFiftyCopies(t *testing.T) {
	w := newInboxCase(t, 16)
	for _, end := range []uint64{100, 200, 250} {
		from := uint64(1)
		if end == 200 {
			from = 101
		}
		if end == 250 {
			from = 201
		}
		p := pageOf(end, seqs(from, end)...)
		p.More = end < 250
		w.page(p)
		w.b.beats(boxBeat{store: storeOne, newest: 250}, w.now)
		for n := from; n <= end; n++ {
			if w.b.count(open) > 16 {
				t.Fatal("more than 16 open")
			}
			w.says(n, boxHandled)
			if w.receipt != nil {
				w.confirms()
			}
		}
	}
	reads := 0
	for _, c := range w.calls {
		if strings.HasPrefix(c, "mail ") {
			reads++
		}
	}
	if reads != 3 || len(w.heard) != 250 {
		t.Fatalf("%d reads, %d copies", reads, len(w.heard))
	}
}

func TestInbox_RD2_ALiveCopyWaitsBehindTheServiceWait(t *testing.T) {
	w := newInboxCase(t, 16)
	p := pageOf(1, 1)
	p.RetryAfterMs = 3000
	w.page(p)
	w.live(2, 3)
	w.says(1, boxHandled)
	w.after(2999 * time.Millisecond)
	if w.mail != nil {
		t.Fatal("read before the wait ends")
	}
	w.after(time.Millisecond)
	w.page(pageOf(3, 2, 3))
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_RD3_AnUnreadablePageKeepsTheRetryPause(t *testing.T) {
	for _, missing := range []bool{false, true} {
		t.Run(fmt.Sprint(missing), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.b.hears(41)
			w.pump()
			p := pageOf(40)
			p.More = true
			if missing {
				p.More = false
				p.Through = nil
			}
			if err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err == nil {
				t.Fatal("bad page accepted")
			}
			w.mail = nil
			w.pump()
			w.after(4999 * time.Millisecond)
			if w.mail != nil {
				t.Fatal("unreadable page spins")
			}
			w.after(time.Millisecond)
			if w.mail == nil {
				t.Fatal("unreadable page never retries")
			}
		})
	}
}

func TestInbox_RD4_APutOffCopyReturnsFromMemory(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	for _, n := range []uint64{2, 3, 4, 5} {
		w.says(n, boxNotNow)
	}
	w.says(1, boxHandled)
	w.after(4999 * time.Millisecond)
	if len(w.heard) != 5 {
		t.Fatalf("the host heard %q, want the first five copies without a retry before five seconds", w.heard)
	}
	w.after(time.Millisecond)
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5; copy 2; copy 3; copy 4; copy 5")
	if w.mail != nil {
		t.Fatalf("a read went out as %+v, want the put-off copies replayed from memory without a read", w.mail)
	}
}

func TestInbox_RD5_OldPutOffCopiesRequireANewReading(t *testing.T) {
	for _, pageFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(pageFirst), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(5, 1, 2, 3, 4, 5))
			w.reconnect()
			if pageFirst {
				w.page(pageOf(5, 1, 2, 3, 4, 5))
			}
			w.says(1, boxHandled)
			for n := uint64(2); n <= 5; n++ {
				w.says(n, boxNotNow)
			}
			if !pageFirst {
				w.page(pageOf(5, 2, 3, 4, 5))
			}
			w.live(5, 6)
			if w.receipt != nil && w.receipt.Places[me].Seq > 1 {
				t.Fatalf("the receipt is %+v, want no place above the handled copy 1", w.receipt)
			}
			w.after(5 * time.Second)
			if w.mail == nil || len(w.mail.After) != 0 {
				t.Fatalf("reset read %+v", w.mail)
			}
			w.page(pageOf(6, 2, 3, 4, 5, 6))
			if strings.Join(w.heard[5:], "; ") != "copy 2; copy 3; copy 4; copy 5; copy 6" {
				t.Fatalf("the host heard %q after reconnecting, want copies 2 through 6 in order", w.heard[5:])
			}
		})
	}
}

func TestInbox_RD7_AFullRowAllowsTheFirstPage(t *testing.T) {
	for _, run := range []string{"full", "buffered", "both put off"} {
		t.Run(run, func(t *testing.T) {
			slots := 16
			if run == "both put off" {
				slots = 2
			}
			w := newInboxCase(t, slots)
			end := uint64(slots)
			if run == "both put off" {
				end = 1
			}
			w.page(pageOf(end, seqs(1, end)...))
			w.reconnect()
			if w.mail == nil {
				t.Fatal("full row blocks first read")
			}
			switch run {
			case "full":
				w.page(pageOf(20, seqs(1, 20)...))
				w.after(10 * time.Minute)
				if len(w.heard) != 16 {
					t.Fatalf("the host heard %q, want only the original 16 calls while the row stays full", w.heard)
				}
			case "buffered":
				w.page(pageOf(20, seqs(1, 20)...))
				for n := uint64(5); n <= 16; n++ {
					w.says(n, boxNotNow)
				}
				w.after(5 * time.Second)
				if w.mail == nil || len(w.mail.After) != 0 {
					t.Fatal("buffered page blocks reset")
				}
				w.page(pageOf(20, seqs(5, 20)...))
				if w.heard[16] != "copy 5" {
					t.Fatalf("the host heard %q, want copy 5 first after the original 16 calls", w.heard)
				}
			case "both put off":
				w.page(pageOf(2, 1, 2))
				w.says(1, boxNotNow)
				w.says(2, boxNotNow)
				w.after(5 * time.Second)
				w.page(pageOf(2, 1, 2))
				w.hears("copy 1; copy 2; copy 1; copy 2")
			}
		})
	}
}

func TestInbox_RD8_BadRequestWaitsForTheHeartbeat(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: "bad_request"}}, w.now)
	w.mail = nil
	w.after(time.Hour)
	if w.mail != nil {
		t.Fatal("bad request repeats without a heartbeat")
	}
	w.b.beats(boxBeat{store: storeOne}, w.now)
	w.pump()
	w.page(pageOf(1, 1))
	w.hears("copy 1")
}

func TestInbox_RD9_AGapDoesNotEndExpiredHostCalls(t *testing.T) {
	for _, again := range []bool{false, true} {
		t.Run(fmt.Sprint(again), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(7, 5, 6, 7))
			w.after(73 * time.Hour)
			if again {
				w.reconnect()
			} else {
				w.b.beats(boxBeat{store: storeOne, gaps: true}, w.now)
				w.pump()
			}
			g := native.SessionMailPageGap{GapID: callID(1), Kind: "lost", Session: me, MailboxID: storeOne, LastLost: 7, Since: 1}
			p := pageOf(43)
			p.Gaps = pageGaps(g)
			w.page(p)
			for _, n := range []uint64{5, 6, 7} {
				w.says(n, boxHandled)
				want := n
				if n == 7 {
					want = 43
				}
				if w.receipt == nil || w.receipt.Places[me].Seq != want {
					t.Fatalf("after %d receipt %+v", n, w.receipt)
				}
				w.confirms()
			}
			if len(w.heard) != 4 || w.heard[3] != gapKey(g.GapID) {
				t.Fatalf("the host heard %q, want the original calls 5, 6 and 7 followed by gap %q", w.heard, gapKey(g.GapID))
			}
		})
	}
}

func pageGaps(gaps ...native.SessionMailPageGap) []native.SessionMailPageGap {
	return slices.Clone(gaps)
}

func caseGap(since uint64) native.SessionMailPageGap {
	return native.SessionMailPageGap{GapID: callID(since), Kind: "lost", Session: me, MailboxID: storeOne, Since: since}
}

func TestInbox_GP1_AHeartbeatReadsOneUnnumberedGap(t *testing.T) {
	for _, run := range []string{"slow host", "old heartbeat", "live first"} {
		t.Run(run, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			if run == "live first" {
				w.live(40, 41)
			}
			w.b.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts}, w.now)
			w.pump()
			g := caseGap(1)
			p := pageOf(w.b.number.Seq)
			p.Gaps = pageGaps(g)
			w.page(p)
			old := boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts}
			reads := len(w.calls)
			for range 7 {
				w.after(90 * time.Second)
				w.b.beats(old, w.now)
				w.pump()
			}
			if len(w.calls) != reads {
				t.Fatal("a gap with the host starts another read", w.calls)
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			if len(w.receipt.Gaps) != 1 {
				t.Fatalf("the receipt is %+v, want the one gap the host saved", w.receipt)
			}
			w.confirms()
			if run == "old heartbeat" {
				w.b.beats(old, w.now)
				w.pump()
				if w.mail != nil {
					t.Fatal("old heartbeat rereads confirmed gap")
				}
			}
			want := []string{gapKey(g.GapID)}
			if run == "live first" {
				want = []string{"copy 41", gapKey(g.GapID)}
			}
			w.hears(strings.Join(want, "; "))
		})
	}
}

func TestInbox_GP2_AGapIsRetriedBeforeItsPageCopies(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(16, seqs(1, 16)...))
	w.reconnect()
	g := caseGap(1)
	p := pageOf(19, 17, 18, 19)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.says(1, boxHandled)
	for _, word := range []boxWord{boxNotNow, boxNever} {
		w.saysKey(gapKey(g.GapID), word)
		w.after(4999 * time.Millisecond)
		if len(w.heard) != 17 && len(w.heard) != 18 {
			t.Fatalf("the host heard %q, want 16 original copies and only the gap attempts before the retry deadline", w.heard)
		}
		w.after(time.Millisecond)
		if w.heard[len(w.heard)-1] != gapKey(g.GapID) {
			t.Fatalf("the host heard %q, want gap %q as the latest call after five seconds", w.heard, gapKey(g.GapID))
		}
	}
	w.saysKey(gapKey(g.GapID), boxHandled)
	if w.heard[len(w.heard)-1] != "copy 17" {
		t.Fatalf("the host heard %q, want copy 17 immediately after the gap is saved", w.heard)
	}
	if w.receipt != nil {
		w.confirms()
	}
	if w.receipt == nil || len(w.receipt.Gaps) != 1 {
		t.Fatal("saved gap is not confirmed", w.receipt)
	}
}

func TestInbox_GP3_TwoUnnumberedLossesHaveSeparateNames(t *testing.T) {
	w := newInboxCase(t, 16)
	for _, since := range []uint64{1, 3600001} {
		g := caseGap(since)
		p := pageOf(0)
		p.Gaps = pageGaps(g)
		if since != 1 {
			w.b.beats(boxBeat{store: storeOne, gaps: true, receipts: w.b.receipts}, w.now)
			w.pump()
		}
		w.page(p)
		w.saysKey(gapKey(g.GapID), boxHandled)
		w.confirms()
	}
	w.hears(gapKey(caseGap(1).GapID) + "; " + gapKey(caseGap(3600001).GapID))
}

func TestInbox_GP4_AnUnsavedGapSurvivesAProgramCrash(t *testing.T) {
	for _, copyFirst := range []bool{false, true} {
		t.Run(fmt.Sprint(copyFirst), func(t *testing.T) {
			w := newInboxCase(t, 16)
			g := caseGap(1)
			p := pageOf(42)
			p.Gaps = pageGaps(g)
			if copyFirst {
				p.Copies = []native.SessionMailCopy{copyOf(42)}
			}
			w.page(p)
			if copyFirst {
				w.says(42, boxHandled)
				if len(w.receipt.Gaps) != 0 {
					t.Fatal("unsaved gap was confirmed")
				}
			}
			w = newInboxCase(t, 16)
			w.page(p)
			if w.heard[0] != gapKey(g.GapID) {
				t.Fatalf("the host heard %q after restarting, want gap %q first", w.heard, gapKey(g.GapID))
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			if w.receipt != nil && len(w.receipt.Gaps) == 0 {
				w.confirms()
			}
			if len(w.receipt.Gaps) != 1 {
				t.Fatalf("the receipt is %+v, want the one gap the host saved after restarting", w.receipt)
			}
		})
	}
}

func TestInbox_GP5_AGapIsTheSameWhetherItsStartIsKnownOrNot(t *testing.T) {
	for _, saved := range []bool{false, true} {
		t.Run(fmt.Sprint(saved), func(t *testing.T) {
			w := newInboxCase(t, 16)
			g := caseGap(1)
			p := pageOf(0)
			p.Gaps = pageGaps(g)
			p.Gaps[0].OpenStart = true
			w.page(p)
			if at := slices.IndexFunc(w.b.items, func(i *boxItem) bool { return i.key == gapKey(g.GapID) }); at < 0 || !w.b.items[at].gap.OpenStart {
				t.Fatalf("the host's calls are %+v, want the gap with its open start", w.b.items)
			}
			if saved {
				w.saysKey(gapKey(g.GapID), boxHandled)
			}
			w.reconnect()
			p.Gaps = pageGaps(g)
			w.page(p)
			w.hears(gapKey(g.GapID))
			if saved && (w.receipt == nil || !slices.Equal(w.receipt.Gaps, []native.SessionGapID{{Session: g.Session, GapID: g.GapID}})) {
				t.Fatalf("the receipt is %+v, want one naming the gap %+v", w.receipt, g)
			}
		})
	}
}

func TestInbox_GP5_AJoinedGapIsNotTheOneTheHostSaved(t *testing.T) {
	for _, breaks := range []bool{false, true} {
		t.Run(fmt.Sprint(breaks), func(t *testing.T) {
			w := newInboxCase(t, 16)
			g := caseGap(2)
			p := pageOf(0)
			p.Gaps = pageGaps(g)
			w.page(p)
			joined := caseGap(1)
			joined.LastLost = 9
			w.saysKey(gapKey(g.GapID), boxHandled)
			if breaks {
				w.reconnect()
				p.Gaps = pageGaps(joined)
				w.page(p)
			} else {
				w.confirms()
				w.b.beats(boxBeat{store: storeOne, gaps: true, receipts: w.b.receipts}, w.now)
				w.pump()
				p.Gaps = pageGaps(joined)
				w.page(p)
			}
			w.hears(gapKey(g.GapID) + "; " + gapKey(joined.GapID))
			w.saysKey(gapKey(joined.GapID), boxHandled)
			if w.receipt != nil && !slices.Contains(w.receipt.Gaps, native.SessionGapID{Session: joined.Session, GapID: joined.GapID}) {
				w.confirms()
			}
			if w.receipt == nil || !slices.Contains(w.receipt.Gaps, native.SessionGapID{Session: joined.Session, GapID: joined.GapID}) {
				t.Fatalf("the receipt is %+v, want one naming the saved joined gap %+v", w.receipt, joined)
			}
		})
	}
}

func TestInbox_GP6_AnUnknownGapKeepsItsIdentity(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	g.Kind = "a_new_kind"
	p := pageOf(2, 1, 2)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.hears(gapKey(g.GapID) + "; copy 1; copy 2")
	if w.receipt == nil || !slices.Equal(w.receipt.Gaps, []native.SessionGapID{{Session: g.Session, GapID: g.GapID}}) {
		t.Fatalf("the receipt is %+v, want the unchanged unknown gap %+v", w.receipt, g)
	}
}

func TestInbox_RI1_NewRightsWaitForTheListBeforeReading(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.b.disconnect()
	w.b.connect(w.now)
	w.mail = nil
	w.pump()
	if w.mail != nil {
		t.Fatal("read precedes the new list")
	}
	w.b.list(listNumber{logOne, 20})
	w.pump()
	w.page(pageOf(3, 1, 2, 3))
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_RI2_AHiddenCopyComesAfterNewRights(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(4, 1, 3, 4))
	w.says(3, boxHandled)
	w.says(4, boxHandled)
	w.reconnect()
	w.page(pageOf(4, 1, 2, 3, 4))
	w.hears("copy 1; copy 3; copy 4; copy 2")
}

func TestInbox_RI5_OldAnswersAndLiveCopiesChangeNothing(t *testing.T) {
	for _, dialling := range []bool{false, true} {
		t.Run(fmt.Sprint(dialling), func(t *testing.T) {
			w := newInboxCase(t, 16)
			number := w.b.read.number
			w.b.disconnect()
			if !dialling {
				w.b.connect(w.now)
				w.b.list(listNumber{logOne, 2})
				w.pump()
			}
			p := pageOf(2, 1, 2)
			if err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
				t.Fatalf("the old page returned %v, want it ignored without an error", err)
			}
			if dialling {
				w.live(0, 1)
			}
			if len(w.heard) != 0 || w.b.number.Seq != 0 {
				t.Fatalf("the host heard %q and the reading reached %+v, want no host calls and sequence 0 after the old events", w.heard, w.b.number)
			}
		})
	}
}

func TestInbox_RI8_NewRightsDropThePageAndPutOffCopies(t *testing.T) {
	for _, put := range []bool{false, true} {
		t.Run(fmt.Sprint(put), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(20, seqs(1, 20)...))
			if put {
				w.says(5, boxNotNow)
			}
			w.reconnect()
			for _, i := range w.b.items {
				if i.state != open {
					t.Fatal("old buffered text survives rights change")
				}
			}
			w.page(pageOf(20, 17, 19))
			for n := uint64(1); n <= 16; n++ {
				if n != 5 || !put {
					w.says(n, boxHandled)
				}
			}
			if strings.Join(w.heard[16:], "; ") != "copy 17; copy 19" {
				t.Fatalf("the host heard %q after the original 16 calls, want only copies 17 and 19 from the new reading", w.heard[16:])
			}
		})
	}
}

func TestInbox_RC2_FortyCopiesPassAnOpenFirstCall(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(41, seqs(1, 41)...))
	for n := uint64(2); n <= 31; n++ {
		w.says(n, boxHandled)
	}
	for n := uint64(32); n <= 41; n++ {
		if _, given := w.given[nameOf(n)]; !given {
			t.Fatalf("copy %d never reaches the host", n)
		}
	}
	if len(w.heard) != 41 || w.receipt == nil || w.receipt.Places[me].Seq != 0 {
		t.Fatalf("the host heard %q and the receipt is %+v, want 41 calls and a receipt at sequence 0 while copy 1 stays open", w.heard, w.receipt)
	}
	w.reconnect()
	w.page(pageOf(41, seqs(1, 41)...))
	if len(w.heard) != 41 {
		t.Fatal("open or handled messages were given twice")
	}
}

func TestInbox_RC4_AReceiptRetryCollectsTheNewestPlace(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(4, 1, 2, 3, 4))
	w.says(1, boxHandled)
	for n := uint64(2); n <= 4; n++ {
		w.says(n, boxHandled)
	}
	w.after(4999 * time.Millisecond)
	if len(w.calls) != 2 {
		t.Fatalf("the calls are %q, want only the initial read and receipt before the five-second retry", w.calls)
	}
	w.after(time.Millisecond)
	w.sees("mail after=map[] reach=0; receipt 1 gaps=0; receipt 4 gaps=0", "copy 1; copy 2; copy 3; copy 4")
}

func TestInbox_RC5_NoReceiptPrecedesTheNewFirstPage(t *testing.T) {
	for _, put := range []bool{false, true} {
		t.Run(fmt.Sprint(put), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(6, 5, 6))
			w.says(5, boxHandled)
			w.reconnect()
			if put {
				w.says(6, boxNotNow)
			}
			if w.receipt != nil {
				t.Fatal("receipt before the first page")
			}
			w.after(5 * time.Second)
			w.page(pageOf(6, 6))
			if w.receipt == nil || w.receipt.Places[me].Seq > 5 {
				t.Fatalf("the receipt is %+v, want a place no higher than 5 while copy 6 is unfinished", w.receipt)
			}
		})
	}
}

func TestInbox_RC7_ARefusalFinishesOnlyWhenAnswered(t *testing.T) {
	for _, run := range []string{"refused", "not_here", "new connection"} {
		t.Run(run, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(3, 1, 2, 3))
			w.says(1, boxHandled)
			w.says(2, boxNever)
			w.says(3, boxHandled)
			w.confirms()
			if w.receipt != nil && w.receipt.Places[me].Seq >= 2 {
				t.Fatal("receipt passes unanswered refusal")
			}
			if run == "new connection" {
				w.reconnect()
				w.page(pageOf(3, 2, 3))
			}
			r := w.b.refusals[nameOf(2)]
			w.b.refusalAnswered(nameOf(2), r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: run}}, w.now)
			w.pump()
			if w.receipt != nil && w.receipt.Places[me].Seq < 3 {
				w.confirms()
			}
			if w.receipt == nil || w.receipt.Places[me].Seq != 3 || len(w.heard) != 3 || len(w.b.refusals) != 0 {
				t.Fatalf("the receipt is %+v, the host heard %q, and %d refusals remain, want a receipt at 3, three host calls and no pending refusal", w.receipt, w.heard, len(w.b.refusals))
			}
		})
	}
}

func TestInbox_RC13_ThePlaceKeepsItsOwnLogSequence(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		t.Run(fmt.Sprint(hidden), func(t *testing.T) {
			w := newInboxCase(t, 16)
			p := pageOf(7, 5, 6, 7)
			p.Copies[0].LogSeq = 900
			p.Copies[1].LogSeq = 905
			p.Copies[2].LogSeq = 910
			p.Through[me] = spot{Seq: 7, LogID: logOne, LogSeq: 912}
			if hidden {
				p.Copies = p.Copies[:1]
			}
			w.page(p)
			w.says(5, boxHandled)
			if !hidden {
				w.says(7, boxHandled)
				w.confirms()
			}
			want := spot{Seq: 5, LogID: logOne, LogSeq: 900}
			if hidden {
				want = spot{Seq: 7, LogID: logOne, LogSeq: 912}
			}
			w.receiptsAt(want)
			if !hidden && (w.receipt.Handled == nil || w.receipt.Handled.LogSeq != 910) {
				t.Fatalf("the receipt is %+v, want the handled copy's log sequence 910", w.receipt)
			}
		})
	}
}

func TestInbox_RC15_AKnownMessageCannotJumpOverAHole(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40, 40))
	c := copyOf(42)
	c.MessageID = nameOf(40)
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(42), nameOf(40)}, store: storeOne, before: 41, list: w.b.first}, c, w.now)
	w.pump()
	p := pageOf(42, 41)
	p.Copies = append(p.Copies, c)
	w.page(p)
	w.hears("copy 40; copy 41")
	if w.b.number.Seq != 42 {
		t.Fatalf("the reading reached %d, want 42 after the page fills the hole", w.b.number.Seq)
	}
}

func TestInbox_LO1_ARefusalUsesTheRestoredNumber(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxNever)
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(8, 5)
	p.MailboxID = storeTwo
	p.Copies[0].MessageID = "another message"
	c := copyOf(8)
	c.MessageID = nameOf(5)
	p.Copies = append(p.Copies, c)
	w.page(p)
	r := w.b.refusals[nameOf(5)]
	w.hears("copy 5; another message")
	if r == nil || r.seq != 8 || r.store != storeTwo {
		t.Fatalf("the refusal is %+v, want the restored copy's sequence 8 in mailbox %q", r, storeTwo)
	}
	for _, r := range w.refusals[1:] {
		if r.MailboxID == storeTwo && r.Seq == 5 {
			t.Fatal("old refusal hit another message")
		}
	}
}

func TestInbox_LO8_AMixedPageKeepsEachCopiesLog(t *testing.T) {
	w := newInboxCase(t, 16)
	p := pageOf(7, 5, 6, 7)
	p.LogID = logTwo
	p.Copies[2].LogID = logTwo
	p.Copies[2].LogSeq = 3
	p.Through[me] = spot{Seq: 7, LogID: logTwo, LogSeq: 3}
	w.page(p)
	w.says(5, boxHandled)
	w.says(7, boxHandled)
	w.confirms()
	w.receiptsAt(spotOf(5))
	if w.receipt.Handled == nil || w.receipt.Handled.LogID != logTwo {
		t.Fatalf("the receipt is %+v, want the handled copy's log %q", w.receipt, logTwo)
	}
}

func TestInbox_HB1_OpenCallsAloneStartNoRead(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	for range 40 {
		w.after(90 * time.Second)
		w.b.beats(boxBeat{store: storeOne, newest: 3}, w.now)
		w.pump()
	}
	w.sees("mail after=map[] reach=0", "copy 1; copy 2; copy 3")
}

func TestInbox_HB3_LiveMailContinuesDuringAnOutage(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.live(0, 1)
	w.says(1, boxHandled)
	for range 20 {
		w.after(30 * time.Second)
	}
	w.live(1, 2)
	w.hears("copy 1; copy 2")
	for _, c := range w.calls[1:] {
		if !strings.HasPrefix(c, "receipt ") {
			t.Fatalf("the calls are %q, want only receipt retries after the initial read during the outage", w.calls)
		}
	}
	w.confirms()
}

func TestInbox_HB4_OutageBackoffResetsAfterAnAnswer(t *testing.T) {
	w := newInboxCase(t, 16)
	for _, seconds := range []int{5, 10, 20, 30, 30} {
		before := len(w.calls)
		w.after(time.Duration(seconds)*time.Second - time.Nanosecond)
		if len(w.calls) != before {
			t.Fatal("call retries too early", w.calls)
		}
		w.after(time.Nanosecond)
		if len(w.calls) != before+1 {
			t.Fatal("call does not retry", w.calls)
		}
	}
	w.reconnect()
	if w.mail == nil {
		t.Fatal("new connection does not retry immediately")
	}
	w.page(pageOf(0))
	w.b.hears(1)
	w.pump()
	before := len(w.calls)
	w.after(5 * time.Second)
	if len(w.calls) != before+1 {
		t.Fatal("new outage does not start at five seconds")
	}
}

func TestInbox_HB6_AtHostNamesOnlySuccessfulHostCalls(t *testing.T) {
	w := newInboxCase(t, 2)
	atHost := w.b
	p := pageOf(4, 1, 2, 3, 4)
	inboxPage(t, w.b, p, w.now)
	d := w.b.next(w.now)
	if atHost.atHost() != 0 {
		t.Fatal("buffered or handing-over copy is counted at the host")
	}
	w.b.gave(d.gives[0].key, d.gives[0].given, true, w.now)
	w.now = w.now.Add(5 * time.Second)
	d = w.b.next(w.now)
	w.b.gave(d.gives[0].key, d.gives[0].given, false, w.now)
	d = w.b.next(w.now)
	w.b.gave(d.gives[0].key, d.gives[0].given, false, w.now)
	if atHost.atHost() != 2 {
		t.Fatal("successful host call was not counted")
	}
	w.b.moves(storeTwo, w.now)
	if atHost.atHost() != 0 {
		t.Fatal("old mailbox numbers remain at_host")
	}
}

func TestInbox_NF2_ANewFormatNoticeMustBeSavedBeforeRefusal(t *testing.T) {
	for range 2 {
		w := newInboxCase(t, 16)
		w.b.limits.judge = func(native.SessionMailCopy) (*native.SessionRefuseReason, bool) {
			return &native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindNewerFormat}, Format: 3}, false
		}
		w.page(pageOf(5, 5))
		if len(w.refusals) != 0 || len(w.heard) != 1 {
			t.Fatalf("the refusals are %+v and the host heard %q, want one notice and no refusal before the notice is saved", w.refusals, w.heard)
		}
		w.says(5, boxNotNow)
		w.after(5 * time.Second)
		w.says(5, boxNever)
		w.after(5 * time.Second)
		if len(w.refusals) != 0 {
			t.Fatal("unsaved notice was refused")
		}
		w.says(5, boxHandled)
		if len(w.refusals) != 1 || w.refusals[0].Reason.Format != 3 {
			t.Fatalf("the refusals are %+v, want one naming format 3 after the host saves the notice", w.refusals)
		}
	}
}

func TestInbox_LV1_LiveCopiesWaitForTheHostCallAndNeedNoRead(t *testing.T) {
	b := inboxForCase(t, 3)
	inboxPage(t, b, pageOf(0), boxStart)
	b.next(boxStart)
	var heard []string
	var handing []boxGive
	for seq := uint64(1); seq <= 4; seq++ {
		b.live(liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: storeOne, before: seq - 1, list: b.first}, copyOf(seq), boxStart)
		handing = append(handing, b.next(boxStart).gives...)
	}
	for len(handing) > 0 {
		heard = append(heard, handing[0].key)
		b.gave(handing[0].key, handing[0].given, false, boxStart)
		due := b.next(boxStart)
		if due.mail != nil {
			t.Fatal("a read goes though the row is full")
		}
		handing = due.gives
	}
	if got := strings.Join(heard, "; "); got != "copy 1; copy 2; copy 3" || b.reach != 4 {
		t.Errorf("the host was given %q, and %d is to be read", got, b.reach)
	}
}

func TestInbox_LV2_ANumberHeardDuringAReadIsReadNext(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.calls = nil
	w.live(41, 42)
	w.live(43, 44)
	w.page(pageOf(42, 41, 42))
	w.page(pageOf(44, 43, 44))
	w.sees("mail after=map[ses_a:40] reach=42; mail after=map[ses_a:42] reach=44", "copy 41; copy 42; copy 43; copy 44")
}

func TestInbox_RD4_WhatLiesBehindAFailedCallWaits(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(2, 1, 2), boxStart)
	g := b.next(boxStart).gives
	if len(g) != 1 {
		t.Fatalf("%v are handed over at once, want the first alone", g)
	}
	b.gave(g[0].key, g[0].given, true, boxStart)
	if g = b.next(boxStart.Add(4999 * time.Millisecond)).gives; g != nil {
		t.Fatalf("%v goes before the pause is over", g)
	}
	if g = b.next(boxStart.Add(5 * time.Second)).gives; len(g) != 1 || g[0].key != nameOf(1) {
		t.Fatalf("%v goes after the pause, want the first again", g)
	}
}

func TestInbox_RD5_APageAskedForBeforeTheResetIsDiscarded(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.reconnect()
	w.page(pageOf(5, 5))
	w.b.hears(6)
	w.pump()
	before := w.b.read.number
	w.says(5, boxNotNow)
	late := pageOf(6, 6)
	if err := w.b.paged(before, &native.SessionCallAnswer[native.SessionMailPage]{Result: &late}, w.now); err != nil {
		t.Fatalf("the stale page returned %v, want it discarded without an error", err)
	}
	w.after(4999 * time.Millisecond)
	w.sees("mail after=map[] reach=0; mail after=map[] reach=5; mail after=map[ses_a:5] reach=6", "copy 5")
	w.after(time.Millisecond)
	w.page(pageOf(6, 5, 6))
	w.sees("mail after=map[] reach=0; mail after=map[] reach=5; mail after=map[ses_a:5] reach=6; mail after=map[] reach=6", "copy 5; copy 5; copy 6")
}

func TestInbox_GP1_AGapHeardDuringTheReadThatBringsItIsReadOnce(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.beats(boxBeat{store: storeOne, gaps: true}, w.now)
	p := pageOf(0)
	p.Gaps = pageGaps(caseGap(1))
	w.page(p)
	w.sees("mail after=map[] reach=0", gapKey(caseGap(1).GapID))
}

func TestInbox_LO1_AnOpenCopyTakesItsNewNumber(t *testing.T) {
	for _, live := range []bool{false, true} {
		for _, word := range []boxWord{boxNever, boxNotNow} {
			t.Run(fmt.Sprintf("live %t, word %d", live, word), func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.page(pageOf(5, 5))
				w.b.moves(storeTwo, w.now)
				w.pump()
				p := pageOf(2)
				p.MailboxID = storeTwo
				again := copyOf(2)
				again.MessageID = nameOf(5)
				if live {
					p.Through[me] = spotOf(1)
				} else {
					p.Copies = []native.SessionMailCopy{again}
				}
				w.page(p)
				if live {
					w.b.live(liveCopy{seenCopy: seenCopy{spotOf(2), nameOf(5)}, store: storeTwo, before: 1, list: w.b.first}, again, w.now)
					w.pump()
				}
				if w.b.atHost() != 2 {
					t.Errorf("the host has %d, want the new number 2", w.b.atHost())
				}
				w.says(5, word)
				if word == boxNever {
					if len(w.refusals) != 1 || w.refusals[0].Seq != 2 || w.refusals[0].MailboxID != storeTwo {
						t.Errorf("the refusals are %+v, want one of number 2 in the new mailbox", w.refusals)
					}
					return
				}
				w.after(5 * time.Second)
				if w.mail == nil || len(w.mail.After) != 0 {
					t.Errorf("the read is %+v, want one from the place", w.mail)
				}
			})
		}
	}
}

func TestInbox_LO1_ALateAnswerToAnOldRefusalEndsNothing(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxNever)
	old := w.b.refusals[nameOf(5)].number
	w.b.moves(storeTwo, w.now)
	w.b.refusalAnswered(nameOf(5), old, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.pump()
	again := copyOf(2)
	again.MessageID = nameOf(5)
	p := pageOf(2)
	p.MailboxID, p.Copies = storeTwo, []native.SessionMailCopy{again}
	w.page(p)
	if len(w.refusals) != 2 || w.refusals[1].Seq != 2 || w.refusals[1].MailboxID != storeTwo || len(w.heard) != 1 {
		t.Errorf("the refusals are %+v and the host heard %q, want a second refusal under number 2 and no second call", w.refusals, w.heard)
	}
}

func TestInbox_HB4_ABreakShortensNoLaterPause(t *testing.T) {
	w := newInboxCase(t, 16)
	for _, pause := range []time.Duration{5, 10, 20} {
		w.after(pause * time.Second)
	}
	w.reconnect()
	calls := len(w.calls)
	w.after(30*time.Second - time.Nanosecond)
	if len(w.calls) != calls {
		t.Errorf("the calls are %q, want the longest pause after the one at once", w.calls)
	}
	w.after(time.Nanosecond)
	if len(w.calls) != calls+1 {
		t.Errorf("the calls are %q, want one after the longest pause", w.calls)
	}
}

func TestInbox_HB4_ANamedWaitOutlivesAConnectionAndAStore(t *testing.T) {
	const wait = 60_000
	starts := map[string]func(*inboxCase){
		"a read": func(w *inboxCase) {
			w.isRefused(native.SessionCallRefusalUnavailable, wait)
		},
		"a page": func(w *inboxCase) {
			p := pageOf(4)
			p.RetryAfterMs = wait
			w.page(p)
		},
	}
	for name, begin := range starts {
		for _, change := range []string{"connection", "store"} {
			t.Run(name+", another "+change, func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.b.moved(storeOne)
				begin(w)
				w.calls = nil
				if change == "store" {
					w.b.moves(storeTwo, w.now)
					w.pump()
				} else {
					w.reconnect()
				}
				w.after(wait*time.Millisecond - time.Nanosecond)
				if len(w.calls) != 0 {
					t.Fatalf("%q before the wait is over", w.calls)
				}
				w.after(time.Nanosecond)
				if len(w.calls) != 1 {
					t.Errorf("%q after the wait, want one read", w.calls)
				}
			})
		}
	}
}

func TestInbox_RD5_AReadBeforeTheResetKeepsOnlyItsWait(t *testing.T) {
	for _, run := range []struct {
		name    string
		wait    uint64
		refusal bool
		other   bool
		seconds int
	}{
		{name: "page", seconds: 5},
		{name: "page with a shorter wait", wait: 3000, seconds: 5},
		{name: "page with a longer wait", wait: 7000, seconds: 7},
		{name: "refusal", wait: 7000, refusal: true, seconds: 7},
		{name: "other mailbox", other: true, seconds: 5},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(5, 5))
			w.reconnect()
			number := w.b.read.number
			w.says(5, boxNotNow)
			w.mail = nil
			answer := &native.SessionCallAnswer[native.SessionMailPage]{}
			switch {
			case run.other:
				answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo}
			case run.refusal:
				answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: run.wait}
			default:
				p := pageOf(9, 9)
				p.Gaps = pageGaps(caseGap(1))
				p.RetryAfterMs = run.wait
				answer.Result = &p
			}
			if err := w.b.paged(number, answer, w.now); err != nil {
				t.Fatalf("the stale read answer returned %v, want only its wait retained without an error", err)
			}
			w.pump()
			if len(w.b.items) != 0 || w.b.number.Seq != 0 || w.b.gapHeard || len(w.b.saved) != 0 {
				t.Fatalf("stale page changed the reading: number %+v, items %+v", w.b.number, w.b.items)
			}
			w.after(time.Duration(run.seconds)*time.Second - time.Nanosecond)
			if w.mail != nil {
				t.Fatalf("read before the later wait: %+v", w.mail)
			}
			w.after(time.Nanosecond)
			if w.mail == nil || len(w.mail.After) != 0 {
				t.Fatalf("fresh read %+v", w.mail)
			}
			if run.other && (w.b.store != storeTwo || w.mail.Reach != 0) {
				t.Fatalf("the mailbox is %q and the read is %+v, want mailbox %q and reach 0 after the store changes", w.b.store, w.mail, storeTwo)
			}
		})
	}
}

func (w *inboxCase) isRefused(code string, wait uint64) {
	w.t.Helper()
	if w.b.read.number == 0 {
		w.t.Fatal("no read is open")
	}
	w.mail = nil
	if err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: code, RetryAfterMs: wait}}, w.now); err != nil {
		w.t.Fatalf("the read refusal returned %v, want it accepted without an error", err)
	}
	w.pump()
}

func TestInbox_GP1_AReadForAGapIsRepeatedUntilItsPageComes(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused %t", refused), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.calls = nil
			w.b.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts}, w.now)
			w.pump()
			if refused {
				w.isRefused(native.SessionCallRefusalUnavailable, 5000)
			}
			w.after(5 * time.Second)
			w.sees("mail after=map[ses_a:40] reach=0; mail after=map[ses_a:40] reach=0", "")
		})
	}
}

func TestInbox_LV12_AnotherStoreHeardDuringAReadIsReadNext(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.live(41, 42)
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(7), nameOf(7)}, store: storeTwo, before: 6, list: w.b.first}, copyOf(7), w.now)
	w.calls = nil
	w.page(pageOf(42, 41, 42))
	w.sees("mail after=map[ses_a:42] reach=0", "copy 41; copy 42")
}

func TestInbox_LV2_APageShortOfTheNumberBringsNoLoop(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.live(41, 42)
	w.calls = nil
	w.page(pageOf(40))
	w.sees("", "")
}

func TestInbox_HB5_AWaitIsKeptWithinItsBounds(t *testing.T) {
	const day = 24 * time.Hour
	for _, run := range []struct {
		named uint64
		waits time.Duration
	}{{10, time.Second}, {8000, 10 * time.Second}, {30 * 24 * 3600 * 1000, day + day/4}} {
		for _, call := range []string{"page", "read", "receipt"} {
			t.Run(fmt.Sprintf("%s, %d ms", call, run.named), func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.b.limits.spread = func(d time.Duration) time.Duration { return d + d/4 }
				switch call {
				case "page":
					p := pageOf(0)
					p.RetryAfterMs = run.named
					w.page(p)
				case "read":
					w.isRefused(native.SessionCallRefusalUnavailable, run.named)
				case "receipt":
					w.page(pageOf(1, 1))
					w.says(1, boxHandled)
					w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: run.named}}, w.now)
				}
				w.calls = nil
				w.after(run.waits - time.Nanosecond)
				if len(w.calls) != 0 {
					t.Fatalf("%q before %s are over", w.calls, run.waits)
				}
				w.after(time.Nanosecond)
				if len(w.calls) != 1 {
					t.Errorf("%q after %s, want one call", w.calls, run.waits)
				}
			})
		}
	}
}

func TestInbox_RC15_AMessageWithTwoNumbersIsRefusedUnderTheFirst(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40, 40))
	second := copyOf(41)
	second.MessageID = nameOf(40)
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(41), nameOf(40)}, store: storeOne, before: 40, list: w.b.first}, second, w.now)
	w.pump()
	if w.b.atHost() != 41 {
		t.Errorf("the host has %d, want 41", w.b.atHost())
	}
	w.says(40, boxNever)
	if len(w.refusals) != 1 || w.refusals[0].Seq != 40 {
		t.Fatalf("the refusals are %+v, want one of 40", w.refusals)
	}
	w.endsRefusal(40)
	if w.receipt == nil || w.receipt.Places[me].Seq != 41 {
		t.Errorf("the receipt is %+v, want one up to 41", w.receipt)
	}
}

func TestInbox_LO1_AnOpenCopyKeepsItsPlaceWhenAnOldHeartbeatReturns(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	old := boxBeat{store: storeOne, newest: 2}
	w.b.beats(boxBeat{store: storeTwo, newest: 2}, w.now)
	w.mail, w.receipt = nil, nil
	w.pump()
	p := pageOf(2, 1, 2)
	p.MailboxID = storeTwo
	w.page(p)
	w.b.beats(old, w.now)
	w.mail, w.receipt = nil, nil
	w.pump()
	w.reconnect()
	p = pageOf(2, 1)
	p.MailboxID = storeTwo
	w.page(p)
	w.says(1, boxHandled)
	if w.receipt == nil || w.receipt.Places[me].Seq != 1 {
		t.Fatalf("receipt %+v passes the open copy 2", w.receipt)
	}
}

func TestInbox_RD5_OnlyTheOldSecondCallIsPutOff(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	w.b.disconnect()
	w.mail, w.receipt = nil, nil
	w.says(2, boxNotNow)
	w.b.connect(w.now)
	w.b.list(listNumber{logOne, 1})
	w.pump()
	if w.mail == nil || len(w.mail.After) != 0 {
		t.Fatalf("the read is %+v, want a first-page read without an after position", w.mail)
	}
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5; copy 2")
}

func TestInbox_RD7_BufferedSeventeenToTwentyReturnAfterFiveToSixteen(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(16, seqs(1, 16)...))
	w.reconnect()
	w.page(pageOf(20, 17, 18, 19, 20))
	for n := uint64(5); n <= 16; n++ {
		w.says(n, boxNotNow)
	}
	if len(w.heard) != 16 {
		t.Fatalf("the host heard %q, want only the original 16 calls before the put-off copies are read again", w.heard)
	}
	w.after(5 * time.Second)
	w.page(pageOf(20, seqs(5, 20)...))
	for n := uint64(5); n <= 16; n++ {
		w.says(n, boxHandled)
	}
	want := []string{"copy 17", "copy 18", "copy 19", "copy 20"}
	if !slices.Equal(w.heard[len(w.heard)-4:], want) {
		t.Fatalf("the host heard %q, want its last four calls to be %q after copies 5 through 16", w.heard, want)
	}
}

func TestInbox_RI8_APutOffCopyFromTheLostProjectNeverReturns(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(20, seqs(1, 20)...))
	w.says(5, boxNotNow)
	w.reconnect()
	w.page(pageOf(20, 17, 19))
	for n := uint64(1); n <= 16; n++ {
		if n != 5 {
			w.says(n, boxHandled)
		}
	}
	w.after(5 * time.Second)
	if strings.Join(w.heard[16:], "; ") != "copy 17; copy 19" {
		t.Fatalf("the host heard %q after the original 16 calls, want only copies 17 and 19 and no copy 5 from the lost project", w.heard[16:])
	}
}

func TestInbox_RC14_AnEmptyVisiblePageSendsAReceiptAtOnce(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.hears(43)
	w.pump()
	w.page(pageOf(43))
	w.receiptsAt(spotOf(43))
	if w.receipt.Handled != nil {
		t.Fatalf("the receipt is %+v, want no host-handled copy for an empty visible page", w.receipt)
	}
	w.confirms()
	calls := len(w.calls)
	w.after(73 * time.Hour)
	w.b.beats(boxBeat{store: storeOne, newest: 43, receipts: w.b.receipts}, w.now)
	w.pump()
	if len(w.calls) != calls || len(w.heard) != 0 {
		t.Fatalf("the calls are %q and the host heard %q, want %d calls and no host calls after the confirmed empty page", w.calls, w.heard, calls)
	}
}

func TestInbox_RC12_ARefusedCopyNeverBecomesHostHandled(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.limits.judge = mailJudge(me, nil)
	five, six := judgeCopy(5), judgeCopy(6)
	six.Body = `{"format":3}`
	p := pageOf(6)
	p.Copies = []native.SessionMailCopy{five, six}
	w.page(p)
	w.says(5, boxHandled)
	w.says(6, boxHandled)
	w.endsRefusal(6)
	if w.receipt != nil {
		w.confirms()
	}
	if w.receipt == nil || w.receipt.Places[me].Seq != 6 || w.receipt.Handled != nil && w.receipt.Handled.MessageID != nameOf(5) || w.b.handled.MessageID != nameOf(5) {
		t.Fatalf("the receipt is %+v and the host-handled copy is %+v, want a receipt at 6 with only copy 5 recorded as host-handled", w.receipt, w.b.handled)
	}
}

func TestInbox_HostAnswersAndHandoverEventsCountOnce(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	given := w.given[nameOf(1)]
	w.b.said(nameOf(1), given+1, boxHandled, native.SessionRefuseReason{}, w.now)
	w.b.gave(nameOf(2), 999, true, w.now)
	if w.b.isDone(nameOf(1)) || w.b.count(open) != 2 {
		t.Fatal("an obsolete answer ended a call")
	}
	w.says(1, boxHandled)
	w.b.said(nameOf(1), given, boxNever, native.SessionRefuseReason{}, w.now)
	w.b.said("unknown", 1, boxHandled, native.SessionRefuseReason{}, w.now)
	if len(w.refusals) != 0 || w.b.count(open) != 1 {
		t.Fatalf("the refusals are %+v and %d calls remain open, want no refusal and only copy 2 open after obsolete answers", w.refusals, w.b.count(open))
	}
}

func TestInbox_AWrongReceiptIsStoppedAndTheReadingIsReset(t *testing.T) {
	for _, wrong := range []string{"open", "refusal"} {
		t.Run(wrong, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			switch wrong {
			case "open":
				w.b.copies = nil
			case "refusal":
				w.says(1, boxNever)
				w.b.copies = nil
			}
			w.b.receipt = boxCall{at: w.now}
			d := w.b.next(w.now)
			if !d.unsafe || d.receipt != nil || w.b.reading != readingAgain {
				t.Fatalf("the due work is %+v and the reading state is %v, want an unsafe result, no receipt and a reset reading", d, w.b.reading)
			}
			if w.b.next(w.now.Add(4999*time.Millisecond)).mail != nil {
				t.Fatal("unsafe receipt rereads without its pause")
			}
			if w.b.next(w.now.Add(5*time.Second)).mail == nil {
				t.Fatal("unsafe receipt never rereads")
			}
		})
	}
}

func TestInbox_AReceiptPlaceMustBelongToTheReading(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(1, 1), boxStart)
	for _, run := range []struct {
		name string
		at   spot
	}{
		{"outside reading", spotOf(2)},
		{"wrong log sequence", spot{Seq: 1, LogID: logOne, LogSeq: 999}},
	} {
		t.Run(run.name, func(t *testing.T) {
			if b.isWithin(run.at) {
				t.Fatalf("the receipt place %+v is accepted, want it rejected outside the reading's exact positions", run.at)
			}
		})
	}
}

func TestInbox_GP4_AnOlderPageCannotBringAConfirmedGap(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(0)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.b.hears(1)
	w.pump()
	w.confirms()
	p = pageOf(1, 1)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.hears(gapKey(g.GapID) + "; copy 1")
	w.reconnect()
	p.Gaps = pageGaps(caseGap(2))
	w.page(p)
	if w.heard[len(w.heard)-1] != gapKey(caseGap(2).GapID) {
		t.Fatalf("the host heard %q, want the new gap %q as its latest call after reconnecting", w.heard, gapKey(caseGap(2).GapID))
	}
}

func TestInbox_GP6_KnownGapsKeepTheirSessionAndMailboxNumbers(t *testing.T) {
	for _, g := range []native.SessionMailPageGap{
		{GapID: callID(1), Kind: "lost", Session: "ses_b", MailboxID: storeOne, LastLost: 7, Since: 1},
		{GapID: callID(2), Kind: "went_to", Session: "ses_b", MailboxID: storeOne, Since: 2, To: "ses_c"},
		{GapID: callID(3), Kind: "went_back", Session: "ses_b", MailboxID: storeOne, Since: 3},
	} {
		t.Run(g.Kind, func(t *testing.T) {
			w := newInboxCase(t, 16)
			p := pageOf(0)
			p.Gaps = pageGaps(g)
			w.page(p)
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.hears(gapKey(g.GapID))
			if w.receipt == nil || !slices.Equal(w.receipt.Gaps, []native.SessionGapID{{Session: g.Session, GapID: g.GapID}}) {
				t.Fatalf("the receipt is %+v, want the unchanged session and mailbox numbers of gap %+v", w.receipt, g)
			}
		})
	}
}

func TestInbox_HB4_ReceiptAndRefusalWaitsSurviveAConnection(t *testing.T) {
	for _, what := range []string{"receipt", "refusal"} {
		t.Run(what, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			answer := &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 7000}
			if what == "receipt" {
				w.says(1, boxHandled)
				w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: answer}, w.now)
			} else {
				w.says(1, boxNever)
				r := w.b.refusals[nameOf(1)]
				w.b.refusalAnswered(nameOf(1), r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: answer}, w.now)
			}
			w.reconnect()
			w.page(pageOf(1, 1))
			w.calls = nil
			w.after(7*time.Second - time.Nanosecond)
			if len(w.calls) != 0 {
				t.Fatalf("the calls are %q, want none before the seven-second wait ends", w.calls)
			}
			w.after(time.Nanosecond)
			want := "receipt "
			if what == "refusal" {
				want = "refuse "
			}
			if len(w.calls) != 1 || !strings.HasPrefix(w.calls[0], want) {
				t.Fatalf("the calls are %q, want exactly one %sretry after the seven-second wait", w.calls, want)
			}
		})
	}
}

func TestInbox_HB4_ABadRequestAllowsTheNextConnectionOneTry(t *testing.T) {
	w := newInboxCase(t, 16)
	w.isRefused(native.SessionCallRefusalBadRequest, 0)
	w.reconnect()
	if w.mail == nil {
		t.Fatal("a new connection does not retry bad_request")
	}
}

func TestInbox_HB6_AnOldStoreHandoverMovesNoPresentNumber(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(1, 1), boxStart)
	g := b.next(boxStart).gives[0]
	b.moves(storeTwo, boxStart)
	b.gave(g.key, g.given, false, boxStart)
	if b.atHost() != 0 {
		t.Fatalf("at_host is %d, want 0 after a handover from the old mailbox", b.atHost())
	}
}

func TestInbox_HB6_AGapIsNoCopyAtTheHost(t *testing.T) {
	w := newInboxCase(t, 16)
	p := pageOf(0)
	p.Gaps = pageGaps(caseGap(1))
	w.page(p)
	if w.b.atHost() != 0 {
		t.Fatalf("at_host is %d, want 0 because a gap has no copy number", w.b.atHost())
	}
}

func TestInbox_HB1_WakeNamesTheNextUsefulPause(t *testing.T) {
	for _, what := range []string{"put off", "page", "read", "receipt", "refusal"} {
		t.Run(what, func(t *testing.T) {
			w := newInboxCase(t, 16)
			switch what {
			case "put off":
				w.page(pageOf(1, 1))
				w.says(1, boxNotNow)
				w.b.read.at = time.Time{}
				w.b.receipt.at = time.Time{}
			case "page":
				p := pageOf(0)
				p.RetryAfterMs = 5000
				w.page(p)
			case "read":
			case "receipt":
				w.page(pageOf(1, 1))
				w.says(1, boxHandled)
			case "refusal":
				w.page(pageOf(1, 1))
				w.says(1, boxNever)
			}
			if at := w.b.wake(w.now); at != w.now.Add(5*time.Second) {
				t.Fatalf("the wake time for %q is %v, want %v at the next useful pause", what, at, w.now.Add(5*time.Second))
			}
		})
	}
}

func TestInbox_LV2_TheNextReadNamesTheHighestNumberAndItsMailbox(t *testing.T) {
	w := newInboxCase(t, 2)
	w.page(pageOf(2, 1, 2))
	w.live(3, 4)
	w.b.beats(boxBeat{store: storeOne, newest: 3}, w.now)
	w.pump()
	w.says(1, boxHandled)
	if w.mail == nil || w.mail.Reach != 4 || w.mail.MailboxID != storeOne || w.mail.After[me] != 2 {
		t.Fatalf("the read is %+v, want mailbox %q, reach 4 and after 2 despite the older heartbeat", w.mail, storeOne)
	}
	w.page(pageOf(4, 3, 4))
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_RI5_ALiveCopyFromTheClosedConnectionCannotRaiseReach(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.disconnect()
	w.live(998, 999)
	w.b.connect(w.now)
	w.b.list(listNumber{logOne, 1})
	w.pump()
	if w.mail == nil || w.mail.Reach != 40 {
		t.Fatalf("the first read is %+v, want reach 40 without the closed connection's copy 999", w.mail)
	}
	w.page(pageOf(41, 41))
	w.hears("copy 41")
}

func TestInbox_RD4_APutOffCopyWaitsForTheLaterOpenCallsBeforeReplayOrRead(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	w.says(2, boxNotNow)
	w.live(5, 6)
	w.after(5 * time.Second)
	w.sees("mail after=map[] reach=0", "copy 1; copy 2; copy 3; copy 4; copy 5")
	for _, n := range []uint64{3, 4, 5} {
		w.says(n, boxHandled)
	}
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5; copy 2")
	if w.mail == nil || w.mail.Reach != 6 || w.mail.After[me] != 5 {
		t.Fatalf("the read is %+v, want after 5 and reach 6 once the put-off copy returns to the host", w.mail)
	}
}

func TestInbox_RC13_HandlingAnOlderCopyKeepsTheHighestHandledLogSequence(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(7, 5, 6, 7))
	w.says(7, boxHandled)
	w.confirms()
	w.says(5, boxHandled)
	w.receiptsAt(spotOf(5))
	if w.receipt.Handled != nil {
		t.Fatalf("the receipt is %+v, want no lower handled copy after copy 7 was confirmed", w.receipt)
	}
}

func TestInbox_RD1_TheFirstPageOfANewConnectionReleasesAnOlderHandover(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(1, 1), boxStart)
	first := b.next(boxStart)
	if len(first.gives) != 1 {
		t.Fatalf("the host calls are %+v, want one handover left open on the first connection", first.gives)
	}
	b.connect(boxStart)
	b.list(listNumber{logOne, 1})
	if b.next(boxStart).mail == nil {
		t.Fatal("the new connection sends no first read while the old handover is open")
	}
	p := pageOf(1)
	p.More = true
	inboxPage(t, b, p, boxStart)
	if next := b.next(boxStart); next.mail == nil {
		t.Fatalf("the due work is %+v, want the next read without waiting for a handover absent from this page", next)
	}
}

func TestInbox_LO1_ARefusalOfTheOldMailboxIsNotRetriedAgainstTheNewOne(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxNever)
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(5, 5)
	p.MailboxID = storeTwo
	p.Copies[0].MessageID = "another message"
	w.page(p)
	w.after(5 * time.Second)
	if len(w.refusals) != 1 || w.refusals[0].MailboxID != storeOne {
		t.Fatalf("the refusals are %+v, want only the original refusal in mailbox %q", w.refusals, storeOne)
	}
	w.hears("copy 5; another message")
}

func TestInbox_LO1_AnOpenCopyKeepsTheLogOfItsRestoredPosition(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(2)
	c := copyOf(2)
	c.MessageID, c.LogID, c.LogSeq = nameOf(5), logTwo, 3
	p.MailboxID, p.LogID, p.Copies = storeTwo, logTwo, []native.SessionMailCopy{c}
	p.Through[me] = spot{Seq: 2, LogID: logTwo, LogSeq: 3}
	w.page(p)
	w.b.moves(storeOne, w.now)
	w.pump()
	w.page(pageOf(0))
	w.b.moves(storeTwo, w.now)
	w.pump()
	p.Copies = nil
	w.page(p)
	w.says(5, boxHandled)
	w.receiptsAt(spot{Seq: 2, LogID: logTwo, LogSeq: 3})
	want := native.SessionHandled{LogID: logTwo, LogSeq: 3, MessageID: nameOf(5)}
	if w.receipt.Handled == nil || *w.receipt.Handled != want {
		t.Fatalf("the receipt is %+v, want the restored copy's handled identity %+v", w.receipt, want)
	}
	w.hears("copy 5")
}

func TestInbox_HB4_AServiceAnswerResetsTheNextOutageToFiveSeconds(t *testing.T) {
	w := newInboxCase(t, 16)
	w.after(5 * time.Second)
	w.isRefused(native.SessionCallRefusalUnavailable, 1000)
	w.after(time.Second)
	calls := len(w.calls)
	w.after(5*time.Second - time.Nanosecond)
	if len(w.calls) != calls {
		t.Fatalf("the calls are %q, want no retry before five seconds after the answered wait", w.calls)
	}
	w.after(time.Nanosecond)
	if len(w.calls) != calls+1 || w.mail == nil {
		t.Fatalf("the calls are %q, want the next read exactly five seconds into the new outage", w.calls)
	}
}

func TestInbox_AFirstPartPageGivesOnlyItsOwnMailboxCopies(t *testing.T) {
	w := newInboxCase(t, 16)
	p := pageOf(1, 1)
	other := copyOf(1)
	other.Session, other.MessageID = "ses_b", "another session's copy"
	p.Copies = append([]native.SessionMailCopy{other}, p.Copies...)
	w.page(p)
	w.hears("copy 1")
	w.says(1, boxHandled)
	w.receiptsAt(spotOf(1))
}

func TestInbox_HB6_AFailedOrStaleHandoverCountsNoCopyAtTheHost(t *testing.T) {
	for _, wrong := range []string{"failed", "key", "generation"} {
		t.Run(wrong, func(t *testing.T) {
			b := inboxForCase(t, 16)
			inboxPage(t, b, pageOf(1, 1), boxStart)
			g := b.next(boxStart).gives[0]
			switch wrong {
			case "failed":
				b.gave(g.key, g.given, true, boxStart)
			case "key":
				b.gave("another copy", g.given, false, boxStart)
			case "generation":
				b.gave(g.key, g.given+1, false, boxStart)
			}
			if got := b.atHost(); got != 0 {
				t.Fatalf("at_host is %d, want 0 after the %s handover event", got, wrong)
			}
			if next := b.next(boxStart); len(next.gives) != 0 {
				t.Fatalf("the host calls are %+v, want none before a failed call's pause or a pending handover ends", next.gives)
			}
		})
	}
}

func TestInbox_HB6_AReplayKeepsTheHighestCopyAlreadyAtTheHost(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	w.says(2, boxNotNow)
	for _, n := range []uint64{3, 4, 5} {
		w.says(n, boxHandled)
	}
	w.after(5 * time.Second)
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5; copy 2")
	if got := w.b.atHost(); got != 5 {
		t.Fatalf("at_host is %d, want 5 after replaying the lower copy 2", got)
	}
}

func TestInbox_HB6_ARestoredCopyStillBeingHandedOverIsNotAtTheHost(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(5, 5), boxStart)
	g := b.next(boxStart).gives[0]
	b.moves(storeTwo, boxStart)
	b.next(boxStart)
	p := pageOf(2, 2)
	p.MailboxID, p.Copies[0].MessageID = storeTwo, nameOf(5)
	inboxPage(t, b, p, boxStart)
	if got := b.atHost(); got != 0 {
		t.Fatalf("at_host is %d, want 0 until the restored copy's handover succeeds", got)
	}
	b.gave(g.key, g.given, false, boxStart)
	if got := b.atHost(); got != 2 {
		t.Fatalf("at_host is %d, want restored number 2 after the host call succeeds", got)
	}
}

func TestInbox_RD4_ALateAnswerCannotFinishAPutOffCopy(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.says(2, boxNotNow)
	w.b.said(nameOf(2), w.given[nameOf(2)], boxHandled, native.SessionRefuseReason{}, w.now)
	w.pump()
	w.after(5 * time.Second)
	w.hears("copy 1; copy 2; copy 2")
}

func TestInbox_LO1_AnOldMailboxOpenCopyHoldsNoPlaceInTheNewMailbox(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(2, 2)
	p.MailboxID = storeTwo
	w.page(p)
	w.says(2, boxHandled)
	w.receiptsAt(spotOf(2))
	w.hears("copy 1; copy 2")
}

func TestInbox_LO1_AForeignCopyCannotChangeAnOpenOwnCopiesPosition(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(2, 2)
	p.MailboxID = storeTwo
	other := copyOf(1)
	other.MessageID, other.Session = nameOf(5), "ses_b"
	p.Copies = append([]native.SessionMailCopy{other}, p.Copies...)
	w.page(p)
	w.says(2, boxHandled)
	w.receiptsAt(spotOf(2))
	w.hears("copy 5; copy 2")
}

func TestInbox_LO1_AFirstPageOfANewStoreClearsOldReachAndAtHost(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.reconnect()
	w.live(41, 42)
	p := pageOf(1)
	p.MailboxID = storeTwo
	p.RetryAfterMs = 1000
	w.page(p)
	if got := w.b.atHost(); got != 0 {
		t.Fatalf("at_host is %d, want no old-store copy counted in the new mailbox", got)
	}
	w.after(time.Second)
	if w.mail == nil || w.mail.Reach != 0 || w.mail.MailboxID != storeTwo || w.mail.After[me] != 1 {
		t.Fatalf("the read is %+v, want new mailbox %q after 1 without old-store reach 42", w.mail, storeTwo)
	}
}

func TestInbox_GP4_ASavedGapIsNotGivenAgainBeforeItsReceiptAnswers(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(0)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.b.hears(1)
	w.pump()
	p = pageOf(1, 1)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.hears(gapKey(g.GapID) + "; copy 1")
}

func TestInbox_LO1_AnyCallThatNamesAnotherMailboxStartsAFreshRead(t *testing.T) {
	for _, call := range []string{"receipt", "refusal"} {
		t.Run(call, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(5, 5))
			answer := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo}
			if call == "receipt" {
				w.says(5, boxHandled)
				w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: answer}, w.now)
			} else {
				w.says(5, boxNever)
				r := w.b.refusals[nameOf(5)]
				w.b.refusalAnswered(nameOf(5), r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: answer}, w.now)
			}
			w.pump()
			if w.mail == nil || len(w.mail.After) != 0 || w.mail.Reach != 0 || w.mail.MailboxID != "" {
				t.Fatalf("the read after the %s answer is %+v, want a fresh read with no old mailbox numbers", call, w.mail)
			}
			p := pageOf(1, 1)
			p.MailboxID = storeTwo
			w.page(p)
			w.hears("copy 5; copy 1")
		})
	}
}

func TestInbox_HB4_AnAnsweredWaitAllowsOneImmediateTryOnTheNextConnection(t *testing.T) {
	w := newInboxCase(t, 16)
	w.isRefused(native.SessionCallRefusalUnavailable, 1000)
	w.after(time.Second)
	w.reconnect()
	if w.mail == nil {
		t.Fatal("the new connection sends no immediate read after the named wait ended")
	}
}

func TestInbox_FO10_NoListRepeatsWithBackoffWithoutAHeartbeat(t *testing.T) {
	w := newInboxCase(t, 16)
	w.isRefused(native.SessionCallRefusalNoList, 0)
	calls := len(w.calls)
	w.after(5*time.Second - time.Nanosecond)
	if len(w.calls) != calls {
		t.Fatalf("the calls are %q, want the no_list retry to wait five seconds", w.calls)
	}
	w.after(time.Nanosecond)
	if len(w.calls) != calls+1 || w.mail == nil {
		t.Fatalf("the calls are %q, want a read retry without waiting for a heartbeat", w.calls)
	}
	w.isRefused(native.SessionCallRefusalNoList, 0)
	w.after(10 * time.Second)
	if len(w.calls) != calls+2 {
		t.Fatalf("the calls are %q, want the next no_list read after the growing ten-second pause", w.calls)
	}
}

func TestInbox_HB1_AnOfflineConnectionSchedulesNoCallWake(t *testing.T) {
	w := newInboxCase(t, 16)
	w.isRefused(native.SessionCallRefusalUnavailable, 7000)
	w.b.disconnect()
	if at := w.b.wake(w.now); !at.IsZero() {
		t.Fatalf("the offline wake is %v, want none while only a read retry waits", at)
	}
}

func TestInbox_RC6_TheSafetyCheckRejectsAKeptCopyAboveANewReading(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(7, 7), boxStart)
	b.next(boxStart)
	b.connect(boxStart)
	b.list(listNumber{logOne, 1})
	b.next(boxStart)
	inboxPage(t, b, pageOf(5), boxStart)
	if b.isWithin(spotOf(7)) {
		t.Fatal("the safety check accepts kept copy 7 above the new reading's number 5")
	}
	b.disconnect()
	if b.isWithin(spotOf(7)) {
		t.Fatal("the safety check accepts kept copy 7 without a reading")
	}
}

func TestInbox_RD1_NoPageFollowsAnUndeliveredFirstPageCopy(t *testing.T) {
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageOf(1, 1), boxStart)
	g := b.next(boxStart).gives[0]
	b.connect(boxStart)
	b.list(listNumber{logOne, 1})
	b.next(boxStart)
	p := pageOf(2, 2)
	p.More = true
	inboxPage(t, b, p, boxStart)
	if due := b.next(boxStart); due.mail != nil || len(due.gives) != 0 {
		t.Fatalf("the due work is %+v, want no next page while copy 2 waits behind the older host call", due)
	}
	b.gave(g.key, g.given, false, boxStart)
	due := b.next(boxStart)
	if len(due.gives) != 1 || due.gives[0].key != "copy 2" || due.mail != nil {
		t.Fatalf("the due work is %+v, want copy 2 handed to the host before any following page", due)
	}
}

func TestInbox_RC12_AnOpenCopyStillHoldsThePlaceAfterAnotherProgramConfirmsIt(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(2, boxHandled)
	w.receipt = nil
	w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: storeOne, LogID: logOne, Places: map[string]native.SessionPlace{me: spotOf(2)},
	}}, w.now)
	w.pump()
	w.says(3, boxHandled)
	w.receiptsAt(spotOf(2))
	w.confirms()
	w.says(1, boxHandled)
	w.receiptsAt(spotOf(3))
}

func TestInbox_GP1_AReadSettlesAGapAlreadyConfirmedElsewhere(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.b.beats(boxBeat{store: storeOne, gaps: true}, w.now)
	w.pump()
	w.page(pageOf(0))
	w.sees("mail after=map[] reach=0; mail after=map[ses_a:0] reach=0", "")
}

func TestInbox_LV12_AnOlderForeignLiveCopyStartsOnlyOneRead(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(2), nameOf(2)}, store: storeTwo, before: 1, list: w.b.first}, copyOf(2), w.now)
	w.pump()
	w.page(pageOf(1, 1))
	w.sees("mail after=map[] reach=0; mail after=map[ses_a:0] reach=0", "copy 1")
}

func TestInbox_GP4_TheNextReadReleasesTheConfirmedGapNames(t *testing.T) {
	for _, reconnect := range []bool{false, true} {
		t.Run(fmt.Sprint(reconnect), func(t *testing.T) {
			w := newInboxCase(t, 16)
			g := caseGap(1)
			p := pageOf(0)
			p.Gaps = pageGaps(g)
			w.page(p)
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.confirms()
			if reconnect {
				w.reconnect()
			} else {
				w.b.hears(1)
				w.pump()
			}
			if w.mail == nil || len(w.b.confirmedGaps) != 0 {
				t.Fatalf("the next read is %+v and confirmed gaps are %+v, want a read with no older eligible gap history", w.mail, w.b.confirmedGaps)
			}
		})
	}
}

func TestInbox_LO1_APageOfANewStoreRejectsTheOldReceiptsLateAnswer(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(6, 5, 6))
	w.reconnect()
	w.page(pageOf(6, 5, 6))
	w.says(5, boxHandled)
	w.says(6, boxNotNow)
	w.after(5 * time.Second)
	old := w.b.receipt.number
	w.receipt = nil
	p := pageOf(1, 1)
	p.MailboxID = storeTwo
	w.page(p)
	w.b.receipted(old, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: storeOne, LogID: logOne, Places: map[string]native.SessionPlace{me: spotOf(5)},
	}}, w.now)
	w.pump()
	if w.receipt != nil {
		w.confirms()
	}
	w.says(1, boxHandled)
	if w.receipt == nil || w.receipt.Places[me] != spotOf(1) {
		t.Fatalf("the receipt is %+v, want new-mailbox place 1 unaffected by the old receipt's answer at 5", w.receipt)
	}
}

func TestInbox_RD11_ConfirmedCopyNamesAreReleasedWhenTheOpenPageArrives(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.b.beats(boxBeat{store: storeOne, gaps: true}, w.now)
	w.pump()
	w.says(1, boxHandled)
	w.confirms()
	w.page(pageOf(1, 1))
	w.hears("copy 1")
	if len(w.b.done) != 0 || len(w.b.copies) != 0 {
		t.Fatalf("the retained ids and positions are %+v and %+v, want neither after the eligible older page arrives", w.b.done, w.b.copies)
	}
}

func TestInbox_LO1_TheSameStoreDropsNoWaitingCopyOrReading(t *testing.T) {
	w := newInboxCase(t, 1)
	w.page(pageOf(2, 1, 2))
	w.b.moves(storeOne, w.now)
	w.pump()
	w.says(1, boxHandled)
	w.sees("mail after=map[] reach=0; receipt 1 gaps=0", "copy 1; copy 2")
}

func TestInbox_RI5_AListStoredOnTheClosedConnectionStartsNoRead(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.b.disconnect()
	w.b.list(listNumber{logOne, 2})
	w.calls = nil
	w.pump()
	w.sees("", "")
}

func TestInbox_LO1_AHandledCopyIsKnownUnderItsLaterNumberInTheNewMailbox(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxHandled)
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(6, 6)
	p.MailboxID = storeTwo
	w.page(p)
	w.confirms()
	w.says(6, boxHandled)
	w.receiptsAt(spotOf(6))
	w.confirms()
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(7), nameOf(5)}, store: storeTwo, before: 6, list: w.b.first}, copyOf(5), w.now)
	w.pump()
	w.hears("copy 5; copy 6")
}
