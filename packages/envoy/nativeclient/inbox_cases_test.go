package nativeclient

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func inboxForCase(t *testing.T, slots int) *inbox {
	t.Helper()
	limits := searchLimits()
	limits.open = slots
	b := newInbox(me, limits)
	b.connect(boxStart)
	b.opens(1, listNumber{logOne, 1})
	b.isSignedIn = true
	b.next(boxStart)
	return b
}

func inboxPage(t *testing.T, b *inbox, p native.SessionMailPage, now time.Time) {
	t.Helper()
	if _, err := b.paged(b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, now); err != nil {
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
	beaten   time.Duration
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

func (w *inboxCase) pageElsewhere(p native.SessionMailPage) {
	w.t.Helper()
	if w.mail != nil && w.mail.MailboxID != "" && w.mail.MailboxID != p.MailboxID {
		if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalOtherMailbox, MailboxID: p.MailboxID,
		}}, w.now); err != nil {
			w.t.Fatal(err)
		}
		w.pump()
	}
	w.page(p)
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
	w.mail, w.receipt = nil, nil
	w.pump()
}

func (w *inboxCase) opens() {
	w.b.opens(w.b.sign+1, listNumber{logOne, w.b.first.seq + 1})
	w.pump()
}

func (w *inboxCase) beats(h boxBeat) {
	w.beaten++
	h.at = w.now.Add(w.beaten)
	w.b.beats(h, w.now)
}

func (w *inboxCase) receiptStandsAt(at spot) {
	w.receipt = nil
	w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: w.b.store, LogID: w.b.log, Places: map[string]native.SessionPlace{me: at},
	}}, w.now)
	w.pump()
}

func (w *inboxCase) receiptIsRefused(wait uint64) {
	w.receipt = nil
	w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalUnavailable, RetryAfterMs: wait,
	}}, w.now)
	w.pump()
}

func (w *inboxCase) receiptNames(places map[string]spot, gaps ...native.SessionMailPageGap) {
	w.t.Helper()
	if w.receipt == nil || !maps.Equal(w.receipt.Places, places) || !slices.Equal(w.receipt.Gaps, idsOf(gaps...)) {
		w.t.Fatalf("the receipt is %+v, want one with the places %+v and the gaps %+v", w.receipt, places, idsOf(gaps...))
	}
}

func idsOf(gaps ...native.SessionMailPageGap) (ids []native.SessionGapID) {
	for _, g := range gaps {
		ids = append(ids, native.SessionGapID{Session: g.Session, GapID: g.GapID})
	}
	return ids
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
	w.beats(boxBeat{store: storeOne, newest: 41})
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
	w.b.opens(w.b.sign, listNumber{logOne, 10})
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
	entry := liveCopy{seenCopy: seenCopy{spotOf(41), nameOf(41)}, store: storeOne, before: 40, list: listNumber{logOne, 1}, isGap: true}
	bare := liveCopy{seenCopy: seenCopy{spot: spot{Seq: 41}}, store: storeOne, isGap: true}
	for _, run := range []struct {
		name    string
		entry   liveCopy
		through uint64
	}{
		{"the entry alone", entry, 42},
		{"a later loss behind it", entry, 43},
		{"its own headers are missing", bare, 42},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.calls = nil
			w.b.live(run.entry, copyOf(41), w.now)
			w.pump()
			w.live(41, 42)
			g := native.SessionMailPageGap{GapID: callID(1), Kind: "lost", Session: me, MailboxID: storeOne, LastLost: 41, Since: 1}
			p := pageOf(run.through, 42)
			p.LogID = logTwo
			p.Gaps = pageGaps(g)
			w.page(p)
			if len(w.b.items) == 0 {
				t.Fatal("the row is empty, want the gap of the page")
			}
			if got := *w.b.items[0].gap; got != g {
				t.Errorf("the host is told of the gap %+v, want it as the service gave it: %+v", got, g)
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.confirms()
			w.says(42, boxHandled)
			w.receiptsAt(spotOf(run.through))
			w.sees(fmt.Sprintf("mail after=map[ses_a:40] reach=41; receipt 40 gaps=1; receipt %d gaps=0", run.through), gapKey(g.GapID)+"; copy 42")
		})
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
			gap := caseGap(1)
			p := pageOf(47500, 47499, 47500)
			p.MailboxID, p.Gaps = storeTwo, pageGaps(gap)
			w.page(p)
			w.hears(gapKey(gap.GapID) + "; copy 47499; copy 47500")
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
		w.beats(boxBeat{store: storeOne, newest: 250})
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
			if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err == nil {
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
	w.beats(boxBeat{store: storeOne})
	w.pump()
	if w.mail != nil {
		t.Fatal("bad request repeats on the answer to an older heartbeat")
	}
	w.b.freed(w.now)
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
				w.beats(boxBeat{store: storeOne, gaps: true})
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
			w.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts})
			w.pump()
			g := caseGap(1)
			p := pageOf(w.b.number.Seq)
			p.Gaps = pageGaps(g)
			w.page(p)
			old := boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts}
			reads := len(w.calls)
			for range 7 {
				w.after(90 * time.Second)
				w.beats(old)
				w.pump()
			}
			if len(w.calls) != reads {
				t.Fatal("a gap with the host starts another read", w.calls)
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.receiptNames(map[string]spot{me: spotOf(40)}, g)
			if w.receipt.Handled != nil {
				t.Fatalf("the receipt is %+v, want no handled copy", w.receipt)
			}
			w.confirms()
			if run == "old heartbeat" {
				w.beats(old)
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

func TestInbox_GP3_TwoLossesDifferInTheirIdsAlone(t *testing.T) {
	first, second := caseGap(1), caseGap(1)
	second.GapID = callID(2)
	for _, inFlight := range []bool{false, true} {
		t.Run(fmt.Sprintf("the first receipt is still out %t", inFlight), func(t *testing.T) {
			w := newInboxCase(t, 16)
			p := pageOf(40)
			p.Gaps = pageGaps(first)
			w.page(p)
			w.saysKey(gapKey(first.GapID), boxHandled)
			w.confirms()
			w.receiptNames(map[string]spot{me: spotOf(40)}, first)
			if inFlight {
				w.b.hears(41)
			} else {
				w.confirms()
				w.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts})
			}
			w.pump()
			p.Gaps = pageGaps(second)
			w.page(p)
			if inFlight {
				w.confirms()
			}
			w.hears(gapKey(first.GapID) + "; " + gapKey(second.GapID))
			if w.receipt != nil {
				t.Fatalf("the receipt %+v goes, and the host has saved nothing new", w.receipt)
			}
			w.saysKey(gapKey(second.GapID), boxHandled)
			w.receiptNames(map[string]spot{me: spotOf(40)}, second)
			w.b.hears(42)
			w.after(5 * time.Second)
			w.page(p)
			w.hears(gapKey(first.GapID) + "; " + gapKey(second.GapID))
			w.confirms()
			w.receiptNames(map[string]spot{me: spotOf(40)}, second)
			w.confirms()
			if w.receipt != nil {
				t.Fatalf("the receipt %+v goes, and all is confirmed", w.receipt)
			}
		})
	}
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

func TestInbox_GP4_AListAnswerCarriesAGapThatTheHostHasSaved(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(40)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.confirms()
	w.confirms()
	w.b.answerGaps = []string{g.GapID}
	w.b.hears(41)
	w.pump()
	w.page(p)
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes before the answer's gap is saved", w.receipt)
	}
	w.b.answerGaps = nil
	w.b.answerGapIsSaved(idsOf(g)[0])
	w.pump()
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.hears(gapKey(g.GapID))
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
				w.beats(boxBeat{store: storeOne, gaps: true, receipts: w.b.receipts})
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

func TestInbox_GP5_AReceiptOfTheOldGapEndsNothingOfTheJoinedOne(t *testing.T) {
	w := newInboxCase(t, 16)
	old, joined := caseGap(2), caseGap(1)
	joined.LastLost, joined.OpenStart = 9, true
	p := pageOf(40)
	p.Gaps = pageGaps(old)
	w.page(p)
	w.saysKey(gapKey(old.GapID), boxHandled)
	w.confirms()
	w.b.hears(41)
	w.pump()
	p.Gaps = pageGaps(joined)
	w.page(p)
	if got := *w.b.items[0].gap; got != joined {
		t.Errorf("the host is told of the gap %+v, want %+v", got, joined)
	}
	w.confirms()
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes before the host has saved the joined gap", w.receipt)
	}
	w.saysKey(gapKey(joined.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, joined)
	w.reconnect()
	w.page(p)
	w.hears(gapKey(old.GapID) + "; " + gapKey(joined.GapID))
	w.receiptNames(map[string]spot{me: spotOf(40)}, joined)
}

func TestInbox_GP5_TwoLossesOfOnePageStayApart(t *testing.T) {
	w := newInboxCase(t, 16)
	one, other := caseGap(1), caseGap(2)
	p := pageOf(40)
	p.Gaps = pageGaps(one, other)
	w.page(p)
	w.confirms()
	w.hears(gapKey(one.GapID) + "; " + gapKey(other.GapID))
	w.saysKey(gapKey(other.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, other)
	w.confirms()
	w.saysKey(gapKey(one.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, one)
}

func TestInbox_FO31_AnOlderReceiptSettlesNoGapThatAnAnswerSavesAfterIt(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(40)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.confirms()
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.b.answerGapIsSaved(idsOf(g)[0])
	w.pump()
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.confirms()
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.confirms()
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes, and all is confirmed", w.receipt)
	}
	w.hears(gapKey(g.GapID))
}

func TestInbox_GP8_ALossKeepsTheServicesWordsAndTheTimeBeforeIt(t *testing.T) {
	for _, marked := range []bool{false, true} {
		t.Run(fmt.Sprintf("open start %t", marked), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			before, during, after := boxStart.Add(time.Minute), boxStart.Add(time.Hour), boxStart.Add(2*time.Hour)
			w.b.beats(boxBeat{at: before, store: storeOne, newest: 40, confirms: true}, w.now)
			w.b.beats(boxBeat{at: during, store: storeOne, newest: 40, confirms: true, gaps: true, receipts: w.b.receipts}, w.now)
			w.pump()
			g := caseGap(123)
			g.OpenStart = marked
			p := pageOf(40)
			p.Gaps = pageGaps(g)
			w.page(p)
			if got := *w.b.items[0].gap; got != g {
				t.Errorf("the host is told of the gap %+v, want it as the service gave it: %+v", got, g)
			}
			w.live(40, 41)
			w.says(41, boxHandled)
			w.b.beats(boxBeat{at: during.Add(time.Minute), store: storeOne, newest: 41, confirms: true}, w.now)
			if got := w.b.nothingMissing; !got.Equal(before) {
				t.Errorf("nothing was missing at %v while the loss is open, want %v", got, before)
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.confirms()
			w.receiptNames(map[string]spot{me: spotOf(41)}, g)
			w.confirms()
			w.b.beats(boxBeat{at: after, store: storeOne, newest: 41, confirms: true}, w.now)
			if got := w.b.nothingMissing; !got.Equal(after) {
				t.Errorf("nothing was missing at %v once the loss is confirmed, want %v", got, after)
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
	w.b.shuts()
	w.b.connect(w.now)
	w.mail = nil
	w.pump()
	if w.mail != nil {
		t.Fatal("read precedes the new list")
	}
	w.b.opens(w.b.sign+1, listNumber{logOne, 20})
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
			w.b.shuts()
			if !dialling {
				w.b.connect(w.now)
				w.opens()
			}
			p := pageOf(2, 1, 2)
			if _, err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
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
			if put {
				w.after(5 * time.Second)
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
	w.hears("copy 5; another message")
	if number := w.b.numberOf(nameOf(5)); w.b.refusals[nameOf(5)] == nil || w.b.store != storeTwo || number != 8 {
		t.Fatalf("the refusal goes under %d in mailbox %s, want the restored copy's sequence 8 in mailbox %q", number, w.b.store, storeTwo)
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
		w.beats(boxBeat{store: storeOne, newest: 3})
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
		w.b.limits.judge = func(native.SessionMailCopy) *mailFault {
			return &mailFault{reason: native.SessionRefuseReason{DeadLetterReason: native.DeadLetterReason{Kind: native.RefuseKindNewerFormat}, Format: 3}, format: 3}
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
	if _, err := w.b.paged(before, &native.SessionCallAnswer[native.SessionMailPage]{Result: &late}, w.now); err != nil {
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
	w.beats(boxBeat{store: storeOne, gaps: true})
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

func TestInbox_HB4_ANamedWaitOutlivesAConnectionAndAPagesWaitNoStore(t *testing.T) {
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
				if name == "a page" && change == "store" {
					if len(w.calls) != 1 {
						t.Errorf("%q in the new mailbox, want one read at once", w.calls)
					}
					return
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
		seconds int
	}{
		{name: "page", seconds: 5},
		{name: "page with a shorter wait", wait: 3000, seconds: 5},
		{name: "page with a longer wait", wait: 7000, seconds: 7},
		{name: "refusal", wait: 7000, refusal: true, seconds: 7},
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
			case run.refusal:
				answer.Refusal = &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: run.wait}
			default:
				p := pageOf(9, 9)
				p.Gaps = pageGaps(caseGap(1))
				p.RetryAfterMs = run.wait
				answer.Result = &p
			}
			if _, err := w.b.paged(number, answer, w.now); err != nil {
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
		})
	}
}

func (w *inboxCase) isRefused(code string, wait uint64) {
	w.t.Helper()
	if w.b.read.number == 0 {
		w.t.Fatal("no read is open")
	}
	w.mail = nil
	if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: code, RetryAfterMs: wait}}, w.now); err != nil {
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
			w.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts})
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

func TestInbox_LV2_APageBelowTheReachCountsLikeOneWithMore(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.live(41, 42)
	w.calls = nil
	w.page(pageOf(41, 41))
	w.sees("mail after=map[ses_a:41] reach=42", "copy 41")
	short := pageOf(41)
	for _, pause := range []time.Duration{5, 10, 20, 30, 30} {
		w.calls = nil
		w.page(short)
		w.after(pause*time.Second - time.Nanosecond)
		w.sees("", "copy 41")
		w.after(time.Nanosecond)
		w.sees("mail after=map[ses_a:41] reach=42", "copy 41")
	}
	w.page(pageOf(42, 42))
	w.hears("copy 41; copy 42")
}

func TestInbox_HB5_AWaitIsKeptWithinItsBounds(t *testing.T) {
	const day = 24 * time.Hour
	for _, run := range []struct {
		named uint64
		waits time.Duration
	}{{10, time.Second}, {8000, 10 * time.Second}, {30 * 24 * 3600 * 1000, day}, {24 * 3600 * 1000, day}} {
		for _, call := range []string{"page", "stale page", "read", "receipt", "refusal"} {
			t.Run(fmt.Sprintf("%s, %d ms", call, run.named), func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.b.limits.spread = func(d time.Duration) time.Duration { return d + d/4 }
				switch call {
				case "page":
					p := pageOf(0)
					p.RetryAfterMs = run.named
					w.page(p)
				case "stale page":
					w.b.shuts()
					p := pageOf(0)
					p.RetryAfterMs = run.named
					w.page(p)
					w.opens()
				case "read":
					w.isRefused(native.SessionCallRefusalUnavailable, run.named)
				case "receipt":
					w.page(pageOf(1, 1))
					w.says(1, boxHandled)
					w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: run.named}}, w.now)
				case "refusal":
					w.page(pageOf(1, 1))
					w.says(1, boxNever)
					w.b.refusalAnswered(nameOf(1), w.b.refusals[nameOf(1)].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: run.named}}, w.now)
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
	w.beats(boxBeat{store: storeTwo, newest: 2})
	w.mail, w.receipt = nil, nil
	w.pump()
	p := pageOf(2, 1, 2)
	p.MailboxID = storeTwo
	w.page(p)
	w.beats(old)
	w.mail, w.receipt = nil, nil
	w.pump()
	w.reconnect()
	p = pageOf(2, 1)
	p.MailboxID = storeTwo
	w.pageElsewhere(p)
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
	w.pump()
	if w.mail == nil || len(w.mail.After) != 0 {
		t.Fatalf("the read is %+v, want a first-page read without an after position", w.mail)
	}
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	w.after(5*time.Second - time.Millisecond)
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5")
	w.after(time.Millisecond)
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5")
	for _, n := range []uint64{5, 3, 4} {
		w.says(n, boxHandled)
	}
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5; copy 2")
}

func TestInbox_RD5_ANewConnectionShortensNoPause(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.says(1, boxNotNow)
	w.says(2, boxNotNow)
	for range 2 {
		w.after(2 * time.Second)
		w.reconnect()
		if w.mail == nil || len(w.mail.After) != 0 {
			t.Fatalf("the read is %+v, want the connection's first one at once", w.mail)
		}
		w.page(pageOf(2, 1, 2))
		w.hears("copy 1; copy 2")
	}
	w.after(time.Second)
	w.hears("copy 1; copy 2; copy 1; copy 2")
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
	w.beats(boxBeat{store: storeOne, newest: 43, receipts: w.b.receipts})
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
	if w.b.known[nameOf(1)].end != endNone || w.b.count(open) != 2 {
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
				w.b.known[nameOf(1)].end = endHandled
			case "refusal":
				w.says(1, boxNever)
				w.b.known[nameOf(1)].end = endHandled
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

func TestInbox_HB6_AHeartbeatFromBeforeAMoveBringsNoOldMailboxBack(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(41, 41))
	w.says(41, boxHandled)
	sent, first := w.now, w.b.store
	w.after(time.Second)
	w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo}}, w.now)
	w.pump()
	if w.b.store != storeTwo {
		t.Fatalf("after the answer the mailbox is %q, want the new one", w.b.store)
	}
	reads := w.b.calls
	w.after(time.Second)
	w.b.beats(boxBeat{at: sent.Add(time.Millisecond), store: first, newest: 60, gaps: true}, w.now)
	w.pump()
	if w.b.store != storeTwo || w.b.calls != reads || w.b.gapHeard {
		t.Fatalf("a heartbeat from before the move leads to the mailbox %q and %d calls more, want the new one and none", w.b.store, w.b.calls-reads)
	}
	w.b.beats(boxBeat{at: w.now.Add(time.Millisecond), store: first, newest: 60}, w.now)
	if w.b.store != first {
		t.Fatalf("a heartbeat from after the move leaves the mailbox at %q, want the one that it names", w.b.store)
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
	w.beats(boxBeat{store: storeOne, newest: 3})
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

func TestInbox_HB4_AnAnswerOfAnotherMailboxResetsTheNextOutageToFiveSeconds(t *testing.T) {
	t.Parallel()
	other := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo}
	for call, run := range map[string]struct {
		store       string
		goes, moves func(*inboxCase)
	}{
		"mail": {
			store: storeTwo,
			goes: func(w *inboxCase) {
				p := pageOf(1, 1)
				p.More = true
				w.page(p)
			},
			moves: func(w *inboxCase) {
				if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: other}, w.now); err != nil {
					w.t.Fatal(err)
				}
			},
		},
		"receipt": {
			store: storeTwo,
			goes: func(w *inboxCase) {
				w.page(pageOf(1, 1))
				w.says(1, boxHandled)
			},
			moves: func(w *inboxCase) {
				w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: other}, w.now)
				w.pump()
				p := pageOf(2, 2)
				p.MailboxID = storeTwo
				w.page(p)
				w.says(2, boxHandled)
			},
		},
		"refuse": {
			store: storeTwo,
			goes: func(w *inboxCase) {
				w.page(pageOf(1, 1))
				w.says(1, boxNever)
			},
			moves: func(w *inboxCase) {
				w.b.refusalAnswered(nameOf(1), w.b.refusals[nameOf(1)].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: other}, w.now)
				w.pump()
				w.page(pageWith(storeTwo, 1, numbered(1, nameOf(1))))
			},
		},
	} {
		t.Run(call, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			gone := func() (n int) {
				for _, c := range w.calls {
					if strings.HasPrefix(c, call+" ") {
						n++
					}
				}
				return n
			}
			run.goes(w)
			first := gone()
			w.after(5 * time.Second)
			if first == 0 || gone() != first+1 {
				t.Fatalf("the calls are %q, want one %s more after five seconds without an answer", w.calls, call)
			}
			run.moves(w)
			w.pump()
			again := gone()
			if w.b.store != run.store || again != first+2 {
				t.Fatalf("in the mailbox %q the calls are %q, want one %s more in %q", w.b.store, w.calls, call, run.store)
			}
			w.after(5*time.Second - time.Nanosecond)
			if gone() != again {
				t.Fatalf("the calls are %q, want no %s before five seconds of the new outage", w.calls, call)
			}
			w.after(time.Nanosecond)
			if gone() != again+1 {
				t.Fatalf("the calls are %q, want the next %s five seconds into the new outage", w.calls, call)
			}
		})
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
	w.pageElsewhere(p)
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
	w.receiptNames(map[string]spot{})
	w.confirms()
	w.says(1, boxHandled)
	w.receiptsAt(spotOf(3))
}

func TestInbox_GP1_AReadSettlesAGapAlreadyConfirmedElsewhere(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.beats(boxBeat{store: storeOne, gaps: true})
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
	w.pageElsewhere(p)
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
	w.beats(boxBeat{store: storeOne, gaps: true})
	w.pump()
	w.says(1, boxHandled)
	w.confirms()
	w.page(pageOf(1, 1))
	w.hears("copy 1")
	if len(w.b.known) != 0 {
		t.Fatalf("%d messages are kept, want none after the eligible older page arrives", len(w.b.known))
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
	w.b.shuts()
	w.b.opens(w.b.sign+1, listNumber{logOne, 2})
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
	w.confirms()
	w.receiptsAt(spotOf(6))
	w.confirms()
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(7), nameOf(5)}, store: storeTwo, before: 6, list: w.b.first}, copyOf(5), w.now)
	w.pump()
	w.hears("copy 5; copy 6")
}

func TestInbox_FO29_APageAskedForBeforeTheSignInIsDroppedWhole(t *testing.T) {
	g := caseGap(1)
	p := pageOf(43, 41, 42, 43)
	p.Gaps = pageGaps(g)
	for _, run := range []struct {
		name             string
		stored, answered bool
	}{
		{"it comes while the sign-in waits", false, true},
		{"it comes after the sign-in is stored", true, true},
		{"it never comes", true, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.live(41, 42)
			old := w.b.read.number
			w.calls = nil
			w.b.shuts()
			w.b.slept = true
			w.pump()
			reach, calls := uint64(42), ""
			if run.stored {
				w.opens()
				calls = "mail after=map[] reach=42"
			}
			w.sees(calls, "")
			if run.answered {
				if _, err := w.b.paged(old, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil || w.b.isReadToTheEnd() {
					t.Fatalf("a page from before the sign-in proves the end of the record %t, %v", w.b.isReadToTheEnd(), err)
				}
			}
			if run.answered && !run.stored {
				reach = 43
			}
			if len(w.b.items) != 0 || w.b.number != spotOf(40) || w.b.reach != reach {
				t.Fatalf("%d calls wait, the number is %+v and %d is heard of, want none, 40 and %d", len(w.b.items), w.b.number, w.b.reach, reach)
			}
			if !run.stored {
				w.after(time.Hour)
				w.sees("", "")
				w.opens()
			}
			w.page(p)
			if len(w.b.items) != 4 || !w.b.items[0].slept {
				t.Errorf("the next page brings %d calls, want the gap with the word that the follows slept, and three copies", len(w.b.items))
			}
			w.sees(fmt.Sprintf("mail after=map[] reach=%d", reach), gapKey(g.GapID)+"; copy 41; copy 42; copy 43")
		})
	}
}

func TestInbox_FO29_WhatTheHostHasStaysWhileTheSignInWaits(t *testing.T) {
	w := newInboxCase(t, 2)
	w.page(pageOf(4, 1, 2, 3, 4))
	w.says(2, boxNotNow)
	w.calls = nil
	w.b.shuts()
	w.live(4, 5)
	w.after(5 * time.Second)
	w.sees("", "copy 1; copy 2")
	w.says(1, boxHandled)
	w.receiptsAt(spotOf(1))
	w.confirms()
	w.opens()
	w.page(pageOf(5, 2, 3, 4, 5))
	w.sees("receipt 1 gaps=0; mail after=map[] reach=5", "copy 1; copy 2; copy 2; copy 3")
}

func TestInbox_FO29_OnlyANewSignEndsTheReading(t *testing.T) {
	w := newInboxCase(t, 2)
	w.page(pageOf(4, 1, 2, 3, 4))
	before := boxState(w.b)
	w.b.opens(w.b.sign, w.b.first)
	if after := boxState(w.b); after != before {
		t.Errorf("the mailbox was\n%s\nand is\n%s", before, after)
	}
	w.b.opens(w.b.sign+1, w.b.first)
	if len(w.b.items) != 2 || w.b.reading != readingAgain {
		t.Errorf("%d calls stay and the reading is %d, want the two open ones and a new reading", len(w.b.items), w.b.reading)
	}
}

func TestInbox_FO31_AGapThatAListAnswerBroughtIsNoNewsOnAPage(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(40)
	p.Gaps = pageGaps(g)
	w.b.answerGaps = []string{g.GapID}
	w.page(p)
	if w.b.isReadToTheEnd() {
		t.Error("the record counts as read to its end while the answer's gap waits for its save")
	}
	w.receiptNames(map[string]spot{me: spotOf(40)})
	w.confirms()
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes while the gap waits for its save", w.receipt)
	}
	w.b.answerGaps = nil
	w.b.answerGapIsSaved(idsOf(g)[0])
	if !w.b.isReadToTheEnd() {
		t.Error("the page's proof does not outlast the save of the answer's gap")
	}
	w.pump()
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.b.hears(41)
	w.pump()
	w.page(p)
	w.confirms()
	w.hears("")
}

func TestInbox_FO31_TheReceiptOfAnAnswersGapWaitsForTheFirstPage(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(40))
	w.confirms()
	w.reconnect()
	w.b.answerGapIsSaved(idsOf(g)[0])
	w.after(time.Second)
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes before the first page", w.receipt)
	}
	p := pageOf(40)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.hears("")
}

func TestInbox_FO31_TheAnswersSaveEndsTheSameGapOfAnEarlierPage(t *testing.T) {
	for _, state := range []string{"waiting", "put off", "open"} {
		t.Run(state, func(t *testing.T) {
			w := newInboxCase(t, 2)
			g := caseGap(1)
			if state == "waiting" {
				w.page(pageOf(2, 1, 2))
				w.reconnect()
			}
			p := pageOf(3, 3)
			p.Gaps = pageGaps(g)
			w.page(p)
			if state == "put off" {
				w.saysKey(gapKey(g.GapID), boxNotNow)
			}
			heard := len(w.heard)
			w.b.answerGapIsSaved(idsOf(g)[0])
			if !w.b.isReadToTheEnd() {
				t.Error("the answer has saved the gap, and the gap still holds the end of the record")
			}
			if state == "open" {
				w.saysKey(gapKey(g.GapID), boxNotNow)
			}
			w.after(5 * time.Second)
			if state == "waiting" {
				w.says(1, boxHandled)
				w.says(2, boxHandled)
			}
			if again := w.heard[heard:]; slices.Contains(again, gapKey(g.GapID)) {
				t.Errorf("the host is given %q after it has saved the gap", again)
			}
			if !slices.Contains(w.heard, "copy 3") {
				t.Errorf("the host heard %q, want copy 3 behind the gap", w.heard)
			}
			if w.receipt == nil || !slices.Equal(w.receipt.Gaps, idsOf(g)) {
				t.Errorf("the receipt is %+v, want one that names the gap once", w.receipt)
			}
		})
	}
}

func otherGap(since uint64) native.SessionMailPageGap {
	g := caseGap(since)
	g.Session = "ses_b"
	return g
}

func TestInbox_FO5_OnlyANewLostGapOfTheOwnMailboxHasTheWord(t *testing.T) {
	back, to, unknown := caseGap(3), caseGap(4), caseGap(5)
	back.Kind, to.Kind, unknown.Kind = native.SessionMailGapKindWentBack, native.SessionMailGapKindWentTo, "a_future_kind"
	for _, isOpen := range []bool{false, true} {
		t.Run(fmt.Sprintf("a recovery is open %t", isOpen), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.b.slept = isOpen
			p := pageOf(40)
			p.Gaps = pageGaps(caseGap(1), otherGap(2), back, to, unknown)
			w.page(p)
			for at, i := range w.b.items {
				if want := isOpen && at == 0; i.slept != want {
					t.Errorf("a gap %q of %s says that the follows slept %t, want %t", i.gap.Kind, i.gap.Session, i.slept, want)
				}
			}
			w.saysKey(gapKey(caseGap(1).GapID), boxNotNow)
			for _, i := range slices.Clone(w.b.items[1:]) {
				w.saysKey(i.key, boxHandled)
			}
			w.after(5 * time.Second)
			if w.b.items[0].slept != isOpen || w.heard[len(w.heard)-1] != gapKey(caseGap(1).GapID) {
				t.Error("the gap comes again without the word that it had")
			}
			w.saysKey(gapKey(caseGap(1).GapID), boxHandled)
			w.b.hears(41)
			w.pump()
			p.Gaps = pageGaps(caseGap(1), caseGap(6))
			w.page(p)
			if len(w.b.items) != 1 || w.b.items[0].key != gapKey(caseGap(6).GapID) || w.b.items[0].slept != isOpen {
				t.Errorf("after a gap is saved %d calls are open, want the later gap alone, and that the follows slept %t", len(w.b.items), isOpen)
			}
		})
	}
}

func TestInbox_FO5_APageProvesTheEndOfTheOwnRecord(t *testing.T) {
	var gaps []native.SessionMailPageGap
	for n := range uint64(32) {
		gaps = append(gaps, caseGap(n+1))
	}
	other := copyOf(7)
	other.Session = "ses_b"
	const more, wait, neither = "more", "a wait", ""
	for _, run := range []struct {
		name    string
		asked   bool
		word    string
		through uint64
		copies  []native.SessionMailCopy
		again   []native.SessionGivenCopy
		gaps    []native.SessionMailPageGap
		unnamed bool
		proves  bool
	}{
		{name: "nothing follows it", through: 40, proves: true},
		{name: "32 gaps, and nothing follows them", through: 40, gaps: gaps, proves: true},
		{name: "32 gaps, and more follows", word: more, through: 40, gaps: gaps},
		{name: "one gap, and a wait", word: wait, through: 40, gaps: gaps[:1]},
		{name: "an own copy, and more follows", word: more, through: 40, copies: []native.SessionMailCopy{copyOf(40)}, proves: true},
		{name: "an own copy, and a wait", word: wait, through: 40, copies: []native.SessionMailCopy{copyOf(40)}, proves: true},
		{name: "a copy of another session, and more follows", word: more, through: 40, copies: []native.SessionMailCopy{other}},
		{name: "an own copy given again, and more follows", word: more, through: 40, again: []native.SessionGivenCopy{{SessionMailCopy: copyOf(7)}}},
		{name: "an own copy, and the page does not name the mailbox", word: wait, copies: []native.SessionMailCopy{copyOf(40)}, unnamed: true},
		{name: "a number was asked for, and a page with an own copy does not name the mailbox", asked: true, word: wait, copies: []native.SessionMailCopy{copyOf(41)}, unnamed: true},
		{name: "a number was asked for and rises", asked: true, word: wait, through: 41, proves: true},
		{name: "a number was asked for and stays", asked: true, word: wait, through: 40, gaps: gaps[:1]},
		{name: "a number was asked for, and nothing follows", asked: true, through: 40, proves: true},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 32)
			w.b.slept = true
			if run.asked {
				p := pageOf(40)
				p.RetryAfterMs = 1000
				w.page(p)
				w.after(time.Second)
				if !maps.Equal(w.mail.After, map[string]uint64{me: 40}) {
					t.Fatalf("the read is %+v, want one after 40", w.mail)
				}
			}
			p := pageOf(run.through)
			p.Copies, p.GivenAgain, p.Gaps = run.copies, run.again, pageGaps(run.gaps...)
			switch run.word {
			case more:
				p.More = true
			case wait:
				p.RetryAfterMs = 1000
			}
			if run.unnamed {
				p.Through = nil
			}
			if w.b.isReadToTheEnd() {
				t.Fatal("the record counts as read to its end before the page")
			}
			w.page(p)
			if len(run.gaps) != 0 && w.b.isReadToTheEnd() {
				t.Error("the record counts as read to its end before its gaps are saved")
			}
			for _, g := range run.gaps {
				w.saysKey(gapKey(g.GapID), boxHandled)
			}
			if got := w.b.isReadToTheEnd(); got != run.proves {
				t.Errorf("the page proves the end %t, want %t", got, run.proves)
			}
		})
	}
}

func TestInbox_FO5_TheProofGoesWithTheReading(t *testing.T) {
	for name, ends := range map[string]func(*inboxCase){
		"a new connection": func(w *inboxCase) { w.reconnect() },
		"a new sign-in":    func(w *inboxCase) { w.opens() },
		"a list that is gone": func(w *inboxCase) {
			w.b.shuts()
			w.says(1, boxHandled)
			if w.b.isReadToTheEnd() {
				w.t.Error("the record counts as read to its end while the list is gone")
			}
			w.opens()
		},
		"another mailbox": func(w *inboxCase) {
			w.beats(boxBeat{store: storeTwo})
			w.b.moves(storeOne, w.now)
			w.pump()
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newInboxCase(t, 1)
			w.b.slept = true
			w.page(pageOf(1, 1))
			if !w.b.isReadToTheEnd() {
				t.Fatal("the page does not prove the end")
			}
			w.b.hears(2)
			ends(w)
			if w.b.isReadToTheEnd() {
				t.Error("the proof outlives its reading")
			}
			p := pageOf(2, 1)
			p.Gaps = pageGaps(caseGap(1))
			w.page(p)
			if w.b.isReadToTheEnd() || !w.b.items[len(w.b.items)-1].slept {
				t.Error("the new page brings no gap with the word, or proves the end before it is saved")
			}
		})
	}
}

func TestInbox_FO5_AProofLastsAsLongAsItsReadingAndNoLonger(t *testing.T) {
	w := newInboxCase(t, 16)
	p := pageOf(40, 40)
	p.RetryAfterMs = 1000
	w.page(p)
	w.says(40, boxHandled)
	w.after(time.Second)
	p.Copies = nil
	w.page(p)
	if !w.b.isReadToTheEnd() {
		t.Error("a later page that proves nothing takes the proof back")
	}
	w.reconnect()
	w.after(time.Second)
	p = pageOf(40)
	p.More, p.Gaps = true, pageGaps(caseGap(1))
	w.page(p)
	w.saysKey(gapKey(caseGap(1).GapID), boxHandled)
	if w.b.isReadToTheEnd() {
		t.Error("the proof of the reading before counts for a page that ends after its gap")
	}
	w.page(pageOf(40))
	if !w.b.isReadToTheEnd() {
		t.Error("nothing follows the last page, and the record does not count as read to its end")
	}
}

func TestInbox_FO5_ADroppedGapHoldsTheEndUntilItReturns(t *testing.T) {
	w := newInboxCase(t, 1)
	w.page(pageOf(1, 1))
	w.reconnect()
	w.b.slept = true
	p := pageOf(1)
	p.Gaps = pageGaps(caseGap(1))
	w.page(p)
	w.says(1, boxNotNow)
	if len(w.b.items) != 0 || w.b.isReadToTheEnd() {
		t.Fatalf("%d calls are left, and the record counts as read to its end %t, want none and false", len(w.b.items), w.b.isReadToTheEnd())
	}
	w.after(5 * time.Second)
	w.page(p)
	w.saysKey(gapKey(caseGap(1).GapID), boxHandled)
	if !w.b.isReadToTheEnd() {
		t.Error("the gap is saved, and the record does not count as read to its end")
	}
}

func TestInbox_FO5_AnOwnGapHoldsTheEndUntilItIsSaved(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.slept = true
	own, other := caseGap(1), otherGap(2)
	p := pageOf(40)
	p.Gaps = pageGaps(own, other)
	w.page(p)
	for _, word := range []boxWord{boxNotNow, boxNever} {
		w.saysKey(gapKey(own.GapID), word)
		if w.b.isReadToTheEnd() {
			t.Fatal("a gap that the host has put off counts as saved")
		}
		w.saysKey(gapKey(other.GapID), boxNotNow)
		w.after(5 * time.Second)
	}
	w.saysKey(gapKey(own.GapID), boxHandled)
	if !w.b.isReadToTheEnd() {
		t.Error("the gap of another session holds the end of the own record")
	}
}

func TestInbox_FO5_AGapOfTheFirstRecoverySavedInTheSecondProvesNothing(t *testing.T) {
	w := newInboxCase(t, 16)
	first, second := caseGap(1), caseGap(2)
	w.b.slept = true
	p := pageOf(40)
	p.Gaps = pageGaps(first)
	w.page(p)
	w.b.shuts()
	w.saysKey(gapKey(first.GapID), boxHandled)
	if w.b.isReadToTheEnd() {
		t.Error("the save of an earlier gap proves the end of the record for a later recovery")
	}
	w.opens()
	p.Gaps = pageGaps(first, second)
	w.page(p)
	w.hears(gapKey(first.GapID) + "; " + gapKey(second.GapID))
	if w.b.isReadToTheEnd() || !w.b.items[0].slept {
		t.Error("the later gap is told without the word, or does not hold the end")
	}
	w.saysKey(gapKey(second.GapID), boxHandled)
	if !w.b.isReadToTheEnd() {
		t.Error("all gaps are saved, and the record does not count as read to its end")
	}
}

func TestInbox_FO5_AGapToldBeforeTheRecoveryHoldsItsEnd(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(40)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.b.shuts()
	w.b.slept = true
	w.opens()
	w.page(p)
	w.hears(gapKey(g.GapID))
	if w.b.isReadToTheEnd() {
		t.Error("the record counts as read to its end while the host has not saved its gap")
	}
	w.saysKey(gapKey(g.GapID), boxHandled)
	if !w.b.isReadToTheEnd() {
		t.Error("the gap is saved, and the record does not count as read to its end")
	}
}

func TestInbox_FO31_ALaterGapSaysNothingOfTheFollows(t *testing.T) {
	w := newInboxCase(t, 16)
	w.b.slept = true
	p := pageOf(40)
	p.Gaps = pageGaps(caseGap(1))
	w.page(p)
	w.saysKey(gapKey(caseGap(1).GapID), boxHandled)
	w.confirms()
	w.b.slept = false
	w.b.hears(41)
	w.pump()
	p.Gaps = pageGaps(caseGap(1), caseGap(2))
	w.page(p)
	if len(w.b.items) != 1 || w.b.items[0].slept {
		t.Errorf("%d gaps are told after the recovery has ended, want the new one alone and without the word", len(w.b.items))
	}
}

func TestInbox_LV5_ALiveCopyWaitsBehindAGapOfThePage(t *testing.T) {
	b := inboxForCase(t, 16)
	p := pageOf(40)
	p.Gaps = pageGaps(caseGap(1), caseGap(2))
	inboxPage(t, b, p, boxStart)
	b.next(boxStart)
	b.live(liveCopy{seenCopy: seenCopy{spotOf(41), nameOf(41)}, store: storeOne, before: 40, list: b.first}, copyOf(41), boxStart)
	if b.number != spotOf(40) || b.reach != 41 {
		t.Errorf("the number is %+v and %d is heard of, want 40, and 41 to read", b.number, b.reach)
	}
}

func TestInbox_RD3_APageOfAFullRecordHasItsGapsAlone(t *testing.T) {
	for _, first := range []bool{false, true} {
		t.Run(fmt.Sprintf("the first read of a connection %t", first), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.b.slept = first
			if !first {
				w.page(pageOf(40))
				w.confirms()
				w.live(41, 42)
			}
			asked, number, reading, reach := *w.mail, w.b.number, w.b.reading, w.b.reach
			g := caseGap(1)
			w.page(native.SessionMailPage{
				MailboxID: storeOne, LogID: logOne, Gaps: pageGaps(g), GapsFull: true, RetryAfterMs: 7000,
				Copies: []native.SessionMailCopy{copyOf(99)},
			})
			if w.b.isReadToTheEnd() || w.b.items[0].slept != first {
				t.Errorf("the page proves the end %t and says that the follows slept %t, want no proof, and the word %t", w.b.isReadToTheEnd(), w.b.items[0].slept, first)
			}
			if w.b.number != number || w.b.reading != reading || w.b.reach != reach {
				t.Errorf("the reading is %+v, %d, %d after the page, want %+v, %d, %d as before it", w.b.number, w.b.reading, w.b.reach, number, reading, reach)
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			if first && (w.receipt == nil || len(w.receipt.Places) != 0 || len(w.receipt.Gaps) != 1 || w.b.isReadToTheEnd()) {
				t.Fatalf("before the first page the receipt is %+v, or the record counts as read to its end %t, want the gap alone", w.receipt, w.b.isReadToTheEnd())
			}
			w.after(7*time.Second - time.Nanosecond)
			if w.mail != nil {
				t.Fatal("the next read shortens the wait")
			}
			w.after(time.Nanosecond)
			if w.mail == nil || !maps.Equal(w.mail.After, asked.After) || w.mail.Reach != asked.Reach {
				t.Fatalf("the next read is %+v, want one as if the page had not come: %+v", w.mail, asked)
			}
			p := pageOf(42, 41, 42)
			p.Gaps = pageGaps(g)
			w.page(p)
			if !w.b.isReadToTheEnd() {
				t.Error("the normal page does not prove the end")
			}
			w.hears(gapKey(g.GapID) + "; copy 41; copy 42")
		})
	}
}

func TestInbox_RD5_OnlyAPageWithTheMailboxEndsItsReset(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 1, 2, 3, 4, 5))
	w.reconnect()
	w.page(pageOf(5))
	w.says(1, boxHandled)
	w.says(2, boxNotNow)
	w.live(5, 6)
	w.after(5 * time.Second)
	other := pageOf(0)
	other.Through, other.RetryAfterMs = nil, 1000
	w.page(other)
	w.live(5, 6)
	if w.b.number != spotOf(5) || w.b.reach != 6 || w.b.reading != readingAgain {
		t.Fatalf("the bound is %+v, %d is heard of and the reading is %d, want 5, 6 and an open reset", w.b.number, w.b.reach, w.b.reading)
	}
	w.calls = nil
	w.after(time.Second)
	w.page(pageOf(6, 2, 6))
	w.sees("mail after=map[] reach=6", "copy 1; copy 2; copy 3; copy 4; copy 5")
	for _, n := range []uint64{3, 4, 5} {
		w.says(n, boxHandled)
	}
	w.live(6, 7)
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5; copy 2; copy 6; copy 7")
}

func TestInbox_AWrongReceiptDropsThePageOfTheReadThatIsOut(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.live(2, 3)
	old := w.b.read.number
	w.b.known[nameOf(1)].end = endHandled
	if !w.b.next(w.now).unsafe {
		t.Fatal("the check before the receipt passes")
	}
	late := pageOf(3, 2, 3)
	if _, err := w.b.paged(old, &native.SessionCallAnswer[native.SessionMailPage]{Result: &late}, w.now); err != nil {
		t.Fatal(err)
	}
	if len(w.b.items) != 1 || w.b.next(w.now.Add(5*time.Second-time.Nanosecond)).mail != nil {
		t.Fatal("a page counts that was asked for before the failed check, or a read shortens the pause")
	}
	w.now = w.now.Add(5 * time.Second)
	if r := w.b.next(w.now).mail; r == nil || len(r.After) != 0 || r.Reach != 3 {
		t.Fatalf("the read after the pause is %+v, want one from the place that names 3", r)
	}
	w.page(pageOf(3, 1, 2, 3))
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_RD10_EachNamedWaitIsKeptForTwoHours(t *testing.T) {
	w := newInboxCase(t, 16)
	for range 2 * 60 * 3 {
		w.isRefused(native.SessionCallRefusalUnavailable, 20_000)
		w.beats(boxBeat{store: storeOne, newest: 2})
		w.after(20*time.Second - time.Nanosecond)
		if w.mail != nil {
			t.Fatal("a read shortens the wait")
		}
		w.after(time.Nanosecond)
		if w.mail == nil {
			t.Fatal("no read goes after the wait")
		}
	}
	w.page(pageOf(2, 1, 2))
	w.hears("copy 1; copy 2")
}

func TestInbox_RD10_ASecondAnswerToOneReadChangesNothing(t *testing.T) {
	page := pageOf(42, 41, 42)
	page.Gaps = pageGaps(caseGap(1))
	answers := map[string]*native.SessionCallAnswer[native.SessionMailPage]{
		"a page":        {Result: &page},
		"try again":     {Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 20_000}},
		"bad request":   {Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}},
		"other mailbox": {Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo}},
	}
	for one, answer := range answers {
		for other, second := range answers {
			t.Run(one+", then "+other, func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.page(pageOf(40))
				w.confirms()
				w.live(41, 42)
				number := w.b.read.number
				if _, err := w.b.paged(number, answer, w.now); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					before := boxState(w.b)
					_, err := w.b.paged(number, second, w.now)
					if after := boxState(w.b); err != nil || after != before {
						t.Fatalf("the second answer says %v, and makes of\n%s\nthis:\n%s", err, before, after)
					}
					w.pump()
				}
				if w.b.read.number == number {
					t.Error("the next read has the id of the one before it")
				}
			})
		}
	}
}

func TestInbox_RD10_ASecondAnswerToAReceiptOrARefusalChangesNothing(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.says(1, boxHandled)
	w.says(2, boxNever)
	receipt, refusal := w.b.receipt.number, w.b.refusals[nameOf(2)].number
	wait := &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 20_000}
	w.b.receipted(receipt, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: wait}, w.now)
	w.b.refusalAnswered(nameOf(2), refusal, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: wait}, w.now)
	before := boxState(w.b)
	w.b.receipted(receipt, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{Places: map[string]spot{me: spotOf(1)}}}, w.now)
	w.b.refusalAnswered(nameOf(2), refusal, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	if after := boxState(w.b); after != before {
		t.Errorf("the second answers make of\n%s\nthis:\n%s", before, after)
	}
}

func TestInbox_LV12_TheReadInAnotherStoreWaitsForTheOneThatIsOut(t *testing.T) {
	old := pageOf(42, 41, 42)
	old.RetryAfterMs = 3000
	for _, run := range []struct {
		name   string
		answer native.SessionCallAnswer[native.SessionMailPage]
		waits  time.Duration
	}{
		{name: "a page of the old mailbox with a wait", answer: native.SessionCallAnswer[native.SessionMailPage]{Result: &old}},
		{name: "other mailbox", answer: native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo,
		}}},
		{name: "try again", waits: 7 * time.Second, answer: native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 7000,
		}}},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.live(41, 42)
			number := w.b.read.number
			w.calls = nil
			w.beats(boxBeat{store: storeTwo, newest: 3})
			w.after(time.Second)
			w.sees("", "")
			if _, err := w.b.paged(number, &run.answer, w.now); err != nil {
				t.Fatal(err)
			}
			w.pump()
			if run.waits != 0 {
				w.after(run.waits - time.Nanosecond)
				w.sees("", "")
				w.after(time.Nanosecond)
			}
			w.sees("mail after=map[] reach=3", "")
		})
	}
}

func TestInbox_LO1_TheReceiptInAnotherStoreWaitsForTheOneThatIsOut(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxHandled)
	old := w.b.receipt.number
	w.receipt = nil
	w.beats(boxBeat{store: storeTwo, newest: 1})
	w.pump()
	p := pageOf(1, 1)
	p.MailboxID = storeTwo
	w.page(p)
	w.says(1, boxHandled)
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes beside the one that is out", w.receipt)
	}
	w.b.receipted(old, &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
		MailboxID: storeOne, LogID: logOne, Places: map[string]native.SessionPlace{me: spotOf(5)},
	}}, w.now)
	w.pump()
	w.receiptNames(map[string]spot{me: spotOf(1)})
}

func TestInbox_RC4_NothingOfAReceiptIsWrittenThatHasToWait(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(4, 1, 2, 3, 4)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptIsRefused(1000)
	w.says(1, boxHandled)
	w.says(2, boxHandled)
	w.after(time.Second)
	w.receiptNames(map[string]spot{me: spotOf(2)}, g)
	w.receiptIsRefused(7000)
	w.says(3, boxHandled)
	if len(w.b.known) != 4 {
		t.Errorf("%d messages are known, want all four", len(w.b.known))
	}
	w.after(7*time.Second - time.Nanosecond)
	if w.receipt != nil {
		t.Fatal("the receipt goes again before its wait is over")
	}
	w.after(time.Nanosecond)
	w.receiptNames(map[string]spot{me: spotOf(3)}, g)
	if h := w.receipt.Handled; h == nil || h.MessageID != nameOf(3) {
		t.Errorf("the receipt names %+v as handled, want the third", h)
	}
	w.confirms()
	if len(w.b.known) != 1 || len(w.b.saved) != 0 {
		t.Errorf("%d messages and %d gaps to confirm are kept after the answer, want the open copy alone", len(w.b.known), len(w.b.saved))
	}
}

func TestInbox_HB12_TheReceiptOfAGapBringsThePlaceBack(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(40))
	w.confirms()
	w.calls = nil
	w.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts})
	w.pump()
	p := pageOf(40)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	w.confirms()
	w.after(time.Hour)
	w.sees("mail after=map[ses_a:40] reach=0; receipt 40 gaps=1", gapKey(g.GapID))
}

func TestInbox_HB12_ALowerAnswerTakesNothingFromTheLibrary(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(40))
	w.confirms()
	w.live(40, 41)
	w.live(41, 42)
	w.says(42, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)})
	for _, pause := range []time.Duration{5, 10, 20, 30, 30} {
		w.receiptStandsAt(spotOf(20))
		w.after(pause*time.Second - time.Nanosecond)
		if w.receipt != nil {
			t.Fatalf("the receipt goes again before %d seconds are over", pause)
		}
		w.after(time.Nanosecond)
		w.receiptNames(map[string]spot{me: spotOf(40)})
	}
	w.receiptStandsAt(spotOf(40))
	w.beats(boxBeat{store: storeOne, newest: 42, gaps: true, receipts: w.b.receipts})
	w.pump()
	p := pageOf(42)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, g)
	calls := len(w.calls)
	w.after(5 * time.Second)
	if len(w.calls) != calls+1 {
		t.Errorf("the calls are %q, want one receipt more: the pauses begin anew after an answer with the place", w.calls)
	}
	w.receiptStandsAt(spotOf(40))
	w.says(41, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(42)})
	w.hears("copy 41; copy 42; " + gapKey(g.GapID))
}

func TestInbox_HB12_APlaceThatWasNeverSentGoesAtOnce(t *testing.T) {
	t.Parallel()
	asks := func(t *testing.T) *inboxCase {
		t.Helper()
		w := newInboxCase(t, 16)
		w.page(pageOf(40))
		w.live(40, 41)
		w.live(41, 42)
		w.live(42, 43)
		w.receiptNames(map[string]spot{me: spotOf(40)})
		return w
	}
	handles := func(w *inboxCase) {
		for _, seq := range []uint64{41, 42, 43} {
			w.says(seq, boxHandled)
		}
	}
	waits := func(t *testing.T, w *inboxCase, pause time.Duration, want uint64) {
		t.Helper()
		w.after(pause - time.Nanosecond)
		if w.receipt != nil {
			t.Fatalf("a receipt for %d goes before %s are over", w.receipt.Places[me].Seq, pause)
		}
		w.after(time.Nanosecond)
		w.receiptNames(map[string]spot{me: spotOf(want)})
	}
	t.Run("handled while the receipt was out", func(t *testing.T) {
		t.Parallel()
		for _, answer := range []uint64{39, 40} {
			w := asks(t)
			handles(w)
			w.receiptStandsAt(spotOf(answer))
			w.receiptNames(map[string]spot{me: spotOf(43)})
			w.receiptStandsAt(spotOf(39))
			waits(t, w, 5*time.Second, 43)
			w.receiptStandsAt(spotOf(39))
			waits(t, w, 10*time.Second, 43)
		}
	})
	t.Run("handled in the pause after a lower answer", func(t *testing.T) {
		t.Parallel()
		w := asks(t)
		for _, pause := range []time.Duration{5, 10} {
			w.receiptStandsAt(spotOf(39))
			waits(t, w, pause*time.Second, 40)
		}
		w.receiptStandsAt(spotOf(39))
		w.after(time.Second)
		handles(w)
		for _, want := range []uint64{41, 43} {
			w.receiptNames(map[string]spot{me: spotOf(want)})
			w.receiptStandsAt(spotOf(39))
		}
		waits(t, w, 5*time.Second, 43)
	})
	t.Run("handled in a wait that the service has named", func(t *testing.T) {
		t.Parallel()
		w := asks(t)
		w.receiptIsRefused(60000)
		handles(w)
		waits(t, w, time.Minute, 43)
	})
	t.Run("an answer above the own place", func(t *testing.T) {
		t.Parallel()
		w := asks(t)
		w.receiptStandsAt(spotOf(50))
		w.after(time.Minute)
		if w.receipt != nil {
			t.Fatalf("a receipt for %d goes after an answer with 50", w.receipt.Places[me].Seq)
		}
	})
	t.Run("a new mailbox knows no place that was sent", func(t *testing.T) {
		t.Parallel()
		w := asks(t)
		w.receiptStandsAt(spotOf(40))
		w.b.moves("store-9", w.now)
		w.pump()
		p := pageOf(7)
		p.MailboxID = "store-9"
		w.page(p)
		w.receiptNames(map[string]spot{me: spotOf(7)})
		w.receiptStandsAt(spotOf(0))
		waits(t, w, 5*time.Second, 7)
	})
}

func TestInbox_HB12_AReceiptLeavesOutAPlaceThatNobodyKnows(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(6, 5, 6)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, g)
	w.receiptStandsAt(spotOf(4))
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes, and nothing is new", w.receipt)
	}
	w.says(5, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(5)})
}

func TestInbox_HB12_AnAnsweredPlacePassesNoCopyThatComesToLight(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(2, 2))
	w.says(2, boxHandled)
	w.confirms()
	w.reconnect()
	p := pageOf(2, 1, 2)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, g)
	w.receiptStandsAt(spot{LogID: logOne})
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.says(2, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_HB2_OnlyTheFirstAnswerToAHeartbeatCounts(t *testing.T) {
	known := boxBeat{at: boxStart, store: storeOne, newest: 40, confirms: true}
	news := boxBeat{at: boxStart, store: storeTwo, newest: 50, gaps: true}
	unknown := boxBeat{at: boxStart, unknown: true}
	next := news
	next.at = boxStart.Add(time.Second)
	for _, run := range []struct {
		name          string
		first, second boxBeat
		missesNothing bool
	}{
		{"known, then unknown", known, unknown, true},
		{"unknown, then known", unknown, news, false},
		{"two that differ", known, news, true},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.b.beats(run.first, w.now)
			if got := w.b.nothingMissing.Equal(boxStart); got != run.missesNothing {
				t.Errorf("nothing was missing at %v", w.b.nothingMissing)
			}
			before := boxState(w.b)
			w.b.beats(run.second, w.now)
			if after := boxState(w.b); after != before {
				t.Errorf("the second answer makes of\n%s\nthis:\n%s", before, after)
			}
			w.b.beats(next, w.now)
			if w.b.store != storeTwo {
				t.Error("the next heartbeat's answer counts for nothing")
			}
		})
	}
}

func TestInbox_HB2_AnAnswerOnAClosedConnectionIsTheFirstAllTheSame(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	h := boxBeat{at: boxStart, store: storeOne, newest: 50}
	w.b.disconnect()
	w.b.beats(h, w.now)
	w.b.connect(w.now)
	w.b.beats(h, w.now)
	if w.b.reach != 40 {
		t.Errorf("%d is heard of, want 40: the second answer to one heartbeat counts", w.b.reach)
	}
}

func TestInbox_HB6_OfFiftyCopiesTheHostHasSixteen(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(50, seqs(1, 50)...))
	if got := w.b.atHost(); got != 16 {
		t.Errorf("the host has %d, want the 16th", got)
	}
}

func TestInbox_HB11_NothingIsMissingOnlyIfTheHostHasAll(t *testing.T) {
	for _, run := range []struct {
		name string
		set  func(*inboxCase, *boxBeat)
		want bool
	}{
		{"an idle session", func(*inboxCase, *boxBeat) {}, true},
		{"a copy is open at the host", func(w *inboxCase, h *boxBeat) { w.live(40, 41); h.newest = 41 }, true},
		{"a newer copy is handled and an older one is open", func(w *inboxCase, h *boxBeat) {
			w.live(40, 41)
			w.live(41, 42)
			w.says(42, boxHandled)
			h.newest = 42
		}, true},
		{"the list is not confirmed", func(_ *inboxCase, h *boxBeat) { h.confirms = false }, false},
		{"a gap", func(_ *inboxCase, h *boxBeat) { h.gaps = true }, false},
		{"a gap that the host has not saved", func(w *inboxCase, _ *boxBeat) {
			w.b.hears(41)
			w.pump()
			p := pageOf(40)
			p.Gaps = pageGaps(caseGap(1))
			w.page(p)
		}, false},
		{"a newer copy", func(_ *inboxCase, h *boxBeat) { h.newest = 41 }, false},
		{"a live copy was dropped", func(w *inboxCase, _ *boxBeat) { w.live(41, 42) }, false},
		{"copies wait for a free call", func(w *inboxCase, h *boxBeat) {
			w.b.hears(57)
			w.pump()
			w.page(pageOf(57, seqs(41, 57)...))
			h.newest = 57
		}, false},
		{"a copy is put off", func(w *inboxCase, h *boxBeat) {
			w.live(40, 41)
			w.says(41, boxNotNow)
			h.newest = 41
		}, false},
		{"the sign-in waits", func(w *inboxCase, _ *boxBeat) { w.b.shuts() }, false},
		{"a new connection without a page", func(w *inboxCase, _ *boxBeat) { w.reconnect() }, false},
	} {
		t.Run(run.name, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			earlier, later := boxStart.Add(time.Minute), boxStart.Add(time.Hour)
			w.b.beats(boxBeat{at: earlier, store: storeOne, newest: 40, confirms: true}, w.now)
			h := boxBeat{at: later, store: storeOne, newest: 40, confirms: true}
			run.set(w, &h)
			w.b.beats(h, later.Add(time.Minute))
			want := earlier
			if run.want {
				want = later
			}
			if got := w.b.nothingMissing; !got.Equal(want) {
				t.Errorf("nothing was missing at %v, want %v", got, want)
			}
		})
	}
}

func TestInbox_HB12_AHigherAnswerTakesNoCopyAndNoPlaceFromTheLibrary(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(2, 1, 2))
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.receiptStandsAt(spotOf(2))
	w.beats(boxBeat{store: storeOne, newest: 2, gaps: true, receipts: w.b.receipts})
	w.pump()
	p := pageOf(2)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)}, g)
	w.receiptStandsAt(spotOf(2))
	w.says(2, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_HB12_AHigherAnswerLeavesANewerHandledMessageToTell(t *testing.T) {
	t.Parallel()
	for _, handled := range []uint64{40, 43} {
		t.Run(fmt.Sprint("handled up to ", handled), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(40, 40))
			w.says(40, boxHandled)
			w.receiptNames(map[string]spot{me: spotOf(40)})
			first := w.receipt.Handled
			for seq := uint64(41); seq <= handled; seq++ {
				w.live(seq-1, seq)
				w.says(seq, boxHandled)
			}
			w.receiptStandsAt(spotOf(50))
			if handled == 40 {
				w.after(time.Hour)
				if w.receipt != nil {
					t.Fatalf("the receipt %+v goes, and no message was handled after the last one", w.receipt)
				}
				return
			}
			if w.receipt == nil || w.receipt.Handled == nil || w.receipt.Handled.MessageID == first.MessageID || w.receipt.Handled.LogSeq <= first.LogSeq {
				t.Fatalf("the receipt is %+v, want one that names copy %d as handled after %+v", w.receipt, handled, first)
			}
			w.receiptStandsAt(spotOf(50))
			w.after(time.Hour)
			if w.receipt != nil {
				t.Fatalf("the receipt %+v goes after the message was told", w.receipt)
			}
		})
	}
}

func TestInbox_HB12_AnAnswerBeyondTheReadingIsNoPlaceOfTheLibrary(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(1, 1)
	p.More = true
	w.page(p)
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.receiptStandsAt(spotOf(3))
	p = pageOf(3, 2, 3)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)}, g)
}

func TestInbox_HB12_ThePlaceOfAnEmptyPageStaysKnownBehindTheNextCopy(t *testing.T) {
	for _, breaks := range []bool{false, true} {
		t.Run(fmt.Sprintf("the connection breaks %t", breaks), func(t *testing.T) {
			w := newInboxCase(t, 16)
			g := caseGap(1)
			w.page(pageOf(40))
			w.receiptNames(map[string]spot{me: spotOf(40)})
			w.live(40, 41)
			if breaks {
				w.reconnect()
			} else {
				w.beats(boxBeat{store: storeOne, newest: 41, gaps: true, receipts: w.b.receipts})
				w.pump()
			}
			p := pageOf(41, 41)
			p.Gaps = pageGaps(g)
			w.page(p)
			if breaks {
				w.receiptNames(map[string]spot{me: spotOf(40)})
				w.confirms()
			}
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.after(5 * time.Second)
			w.receiptNames(map[string]spot{me: spotOf(40)}, g)
			w.confirms()
			w.says(41, boxHandled)
			w.receiptNames(map[string]spot{me: spotOf(41)})
		})
	}
}

func TestInbox_HB12_ACopyThatComesToLightAtAPagesEndTakesOnlyThatPlace(t *testing.T) {
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(2))
	w.receiptNames(map[string]spot{me: spotOf(2)})
	w.b.hears(3)
	w.pump()
	w.page(pageOf(3))
	w.reconnect()
	p := pageOf(3, 3)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.receiptNames(map[string]spot{me: spotOf(2)})
	w.confirms()
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(2)}, g)
	w.confirms()
	w.says(3, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(3)})
}

func TestInbox_LO1_ALateCopyOfTheOldMailboxGivesARefusalNoNumber(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxNever)
	w.beats(boxBeat{store: storeTwo})
	w.refusals = nil
	w.livesAs(0, 1, nameOf(1), storeOne)
	p := pageOf(2, 2)
	p.MailboxID = storeTwo
	w.page(p)
	if len(w.refusals) != 0 {
		t.Errorf("the refusals are %+v, want none: 1 is another message in the new mailbox", w.refusals)
	}
}

func TestInbox_LO1_TheOldMailboxesPlaceAnswersNothingInTheNewOne(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	p := pageOf(3, 1, 2, 3)
	p.MailboxID = storeTwo
	w.page(p)
	w.says(1, boxHandled)
	for range 2 {
		w.reconnect()
		w.page(p)
		w.receiptNames(map[string]spot{me: spotOf(1)})
	}
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_RI8_ADroppedCopyThatIsHiddenNowHoldsNoPlace(t *testing.T) {
	w := newInboxCase(t, 1)
	w.page(pageOf(2, 1, 2))
	w.reconnect()
	w.says(1, boxHandled)
	w.page(pageOf(2))
	w.hears("copy 1")
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_LO1_ARefusalWaitsForThePageThatShowsTheNumberOfADroppedCopy(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxNever)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(2, 3, nameOf(1), storeTwo)
	w.refusals = nil
	w.page(pageWith(storeTwo, 4, numbered(4, nameOf(4))))
	w.refuses()
	w.page(pageWith(storeTwo, 4, numbered(3, nameOf(1)), numbered(4, nameOf(4))))
	w.refuses(3)
	if at := w.refusals[0].MailboxID; at != storeTwo {
		t.Fatalf("the refusal goes to the mailbox %q, want %q", at, storeTwo)
	}
	w.endsRefusal(1)
	w.receiptNames(map[string]spot{me: spotOf(3)})
	w.confirms()
	w.says(4, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(4)})
	w.hears("copy 1; copy 4")
}

func (w *inboxCase) livesAs(before, seq uint64, id, store string) {
	c := copyOf(seq)
	c.MessageID = id
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(seq), id}, store: store, before: before, list: w.b.first}, c, w.now)
	w.pump()
}

func TestInbox_RD5_ADroppedCopyIsStillHeardOf(t *testing.T) {
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.reconnect()
	w.page(pageOf(1, 1))
	w.says(2, boxNotNow)
	w.calls = nil
	w.after(5 * time.Second)
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
	w.page(pageOf(2, 1, 2))
	w.hears("copy 1; copy 2; copy 2")
}

func TestInbox_RC15_AKnownMessageKeepsTheHigherNumberOfACopyThatIsDropped(t *testing.T) {
	for _, state := range []string{"handled", "open", "refused"} {
		t.Run(state, func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(2, 1, 2))
			switch state {
			case "handled":
				w.says(1, boxHandled)
			case "refused":
				w.says(1, boxNever)
			}
			w.says(2, boxNotNow)
			w.livesAs(2, 3, nameOf(1), storeOne)
			if w.b.number != spotOf(2) || w.b.reach != 3 {
				t.Fatalf("the number is %+v and %d is heard of, want 2 and 3: the copy is dropped", w.b.number, w.b.reach)
			}
			switch state {
			case "open":
				w.says(1, boxHandled)
			case "refused":
				w.endsRefusal(1)
			}
			w.confirms()
			w.after(5 * time.Second)
			w.says(2, boxHandled)
			p := pageOf(3, 3)
			p.Copies[0].MessageID = nameOf(1)
			w.page(p)
			w.hears("copy 1; copy 2; copy 2")
			w.confirms()
			w.receiptNames(map[string]spot{me: spotOf(3)})
			w.confirms()
			if left := len(w.b.known); left != 0 && (state != "refused" || left != 1) {
				t.Errorf("%d messages stay known after the answered place has passed them, want the refused one at most", left)
			}
		})
	}
}

func TestInbox_RC15_ARefusalOfTheOldMailboxKeepsTheHigherNumberInTheNewOne(t *testing.T) {
	w := newInboxCase(t, 1)
	w.page(pageOf(1, 1))
	w.says(1, boxNever)
	w.beats(boxBeat{store: storeTwo})
	w.livesAs(2, 3, nameOf(1), storeTwo)
	p := pageOf(2, 1, 2)
	p.MailboxID, p.More = storeTwo, true
	w.page(p)
	w.endsRefusal(1)
	w.confirms()
	w.says(2, boxHandled)
	w.confirms()
	p = pageOf(3, 3)
	p.MailboxID, p.Copies[0].MessageID = storeTwo, nameOf(1)
	w.page(p)
	w.hears("copy 1; copy 2")
}

func TestInbox_LV12_AWaitingCopyOfTheOldMailboxIsNotHeardOfInTheNewOne(t *testing.T) {
	w := newInboxCase(t, 1)
	w.page(pageOf(41, 40, 41))
	w.calls = nil
	w.beats(boxBeat{store: storeTwo, newest: 3})
	w.pump()
	w.sees("mail after=map[] reach=3", "copy 40")
}

func TestInbox_LV7_AFirstPageOfAnotherMailboxThanTheOneHeardMeanwhileIsReadAgain(t *testing.T) {
	old := pageOf(1, 1)
	old.RetryAfterMs, old.Gaps = 7000, pageGaps(caseGap(1))
	for _, how := range []string{"a live copy", "a heartbeat"} {
		t.Run(how, func(t *testing.T) {
			w := newInboxCase(t, 16)
			if how == "a live copy" {
				w.livesAs(2, 3, nameOf(3), storeTwo)
			} else {
				w.beats(boxBeat{store: storeTwo, newest: 3})
			}
			w.calls = nil
			w.page(old)
			w.sees("mail after=map[] reach=3", "")
			p := pageOf(3, 3)
			p.MailboxID = storeTwo
			w.page(p)
			w.hears("copy 3")
		})
	}
}

func TestInbox_RC8_AMovedMailboxTakesNoHandledCopyAway(t *testing.T) {
	t.Parallel()
	for _, run := range []struct{ store, log string }{{storeTwo, logOne}, {storeTwo, logTwo}} {
		for _, isLate := range []bool{false, true} {
			t.Run(fmt.Sprint(run.log, ", handled after the new page ", isLate), func(t *testing.T) {
				w := newInboxCase(t, 16)
				w.page(pageOf(3, 1, 2, 3))
				w.beats(boxBeat{store: run.store, newest: 1})
				w.pump()
				p := pageOf(1, 1)
				p.MailboxID, p.LogID = run.store, run.log
				if isLate {
					w.page(p)
				}
				for seq := range uint64(3) {
					w.says(seq+1, boxHandled)
				}
				if !isLate {
					w.page(p)
				}
				want := native.SessionHandled{LogID: logOne, LogSeq: 300, MessageID: nameOf(3)}
				for w.receipt != nil && (w.receipt.Handled == nil || *w.receipt.Handled != want) {
					w.confirms()
				}
				if w.receipt == nil {
					t.Fatalf("no receipt names %+v, and the last one said %+v", want, w.b.toldHandled)
				}
			})
		}
	}
}

func TestInbox_HB12_TheHighestPlaceOfTheOldMailboxHoldsBackNoneOfTheNewOne(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.moves(storeTwo, w.now)
	w.pump()
	p := pageOf(7)
	p.MailboxID = storeTwo
	w.page(p)
	w.live(7, 8)
	w.receiptStandsAt(spotOf(0))
	w.says(8, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(8)})
}

func TestInbox_HB12_ASentPlaceKeepsItsPauseAlsoWhereANewReadingBringsItBack(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.receiptNames(map[string]spot{me: spotOf(40)})
	w.opens()
	p := pageOf(20)
	p.More = true
	w.page(p)
	w.receiptStandsAt(spotOf(20))
	w.page(pageOf(40))
	w.after(5*time.Second - time.Nanosecond)
	if w.receipt != nil {
		t.Fatalf("the receipt for %d goes again before the pause is over", w.receipt.Places[me].Seq)
	}
	w.after(time.Nanosecond)
	w.receiptNames(map[string]spot{me: spotOf(40)})
}

func TestInbox_EN5_ACopyThatComesLiveAfterTheStopIsStillMissing(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.b.ending = true
	w.live(40, 41)
	w.beats(boxBeat{store: storeOne, newest: 41, confirms: true})
	if w.b.number.Seq != 40 || !w.b.nothingMissing.IsZero() {
		t.Fatalf("the number is %d, and a heartbeat that names copy 41 shows nothing missing %t, want 40 and false: the host never got 41", w.b.number.Seq, !w.b.nothingMissing.IsZero())
	}
}

func TestInbox_EN5_ACopyThatTheStopDroppedIsStillMissing(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageOf(2, 1, 2))
	w.b.ending = true
	w.says(1, boxHandled)
	w.confirms()
	w.beats(boxBeat{store: storeOne, newest: 2, confirms: true})
	if !w.b.nothingMissing.IsZero() {
		t.Fatal("a heartbeat that names copy 2 shows nothing missing, and the stop dropped copy 2 before the host got it")
	}
}

func otherMailbox(store string) *native.SessionCallRefusal {
	return &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: store}
}

func TestInbox_LO1_TheReadOfANewMailboxWaitsForNoPauseOfANotNow(t *testing.T) {
	t.Parallel()
	for name, moves := range map[string]func(w *inboxCase){
		"a heartbeat names it": func(w *inboxCase) { w.beats(boxBeat{store: storeTwo}) },
		"the answer to the read that is out names it": func(w *inboxCase) {
			w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: otherMailbox(storeTwo)}, w.now)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			if name != "a heartbeat names it" {
				w.reconnect()
			}
			w.says(1, boxNotNow)
			w.calls = nil
			moves(w)
			w.pump()
			w.sees("mail after=map[] reach=0", "copy 1")
			p := pageOf(1, 1)
			p.MailboxID = storeTwo
			w.page(p)
			w.after(5*time.Second - time.Nanosecond)
			w.hears("copy 1")
			w.after(time.Nanosecond)
			w.hears("copy 1; copy 1")
		})
	}
}

func TestInbox_LO1_TheReadOfANewMailboxKeepsThePauseOfItsOwnCall(t *testing.T) {
	t.Parallel()
	for name, notNow := range map[string]bool{"alone": false, "and the host says not now meanwhile": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.reconnect()
			w.page(pageOf(1, 1))
			w.b.hears(2)
			w.pump()
			stands := pageOf(1)
			stands.More = true
			if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &stands}, w.now); err == nil {
				t.Fatal("a page that says more and reaches no further is taken")
			}
			w.calls = nil
			w.after(time.Second)
			if notNow {
				w.says(1, boxNotNow)
			}
			w.beats(boxBeat{store: storeTwo})
			w.after(4*time.Second - time.Nanosecond)
			w.sees("", "copy 1")
			w.after(time.Nanosecond)
			w.sees("mail after=map[] reach=0", "copy 1")
		})
	}
}

func TestInbox_LO1_AnotherMailboxShortensNoPauseOfAReceiptOrARefusal(t *testing.T) {
	t.Parallel()
	two := func(p native.SessionMailPage) native.SessionMailPage { p.MailboxID = storeTwo; return p }
	t.Run("a receipt that waits for the next regular heartbeat", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalBadRequest}}, w.now)
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.calls = nil
		w.page(two(pageOf(3)))
		w.after(time.Minute)
		w.sees("", "")
		w.b.freed(w.now)
		w.pump()
		w.sees("receipt 3 gaps=0", "")
	})
	t.Run("a refusal whose mailbox comes back", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.says(1, boxNever)
		w.after(5 * time.Second)
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.page(two(pageOf(0)))
		w.beats(boxBeat{store: storeOne})
		w.pump()
		w.page(pageOf(1, 1))
		w.calls = nil
		w.after(10*time.Second - time.Nanosecond)
		w.sees("", "copy 1")
		w.after(time.Nanosecond)
		w.sees("refuse 1 host_refused", "copy 1")
	})
}

func TestInbox_HB12_ThePauseAfterALowerAnswerEndsWithItsMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	w.page(pageOf(40))
	w.receiptStandsAt(spotOf(20))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	p := pageOf(6, 6)
	p.MailboxID, p.Gaps = storeTwo, pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, gap)
}

func TestInbox_HB12_AnAnswerIsNoPlaceOfTheLibraryWhileTheFirstCopyIsOpen(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	first, second := caseGap(1), caseGap(2)
	p := pageOf(6, 5, 6)
	p.Gaps = pageGaps(first)
	w.page(p)
	w.saysKey(gapKey(first.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, first)
	w.receiptStandsAt(spotOf(4))
	w.beats(boxBeat{store: storeOne, newest: 6, gaps: true, receipts: w.b.receipts})
	w.pump()
	p = pageOf(6)
	p.Gaps = pageGaps(second)
	w.page(p)
	w.saysKey(gapKey(second.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, second)
	w.receiptStandsAt(spotOf(4))
	w.says(5, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(5)})
}

func TestInbox_HB12_OnlyTheOwnPlaceGoesOutAfterAnAnswerAboveAnOpenCopy(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	p := pageOf(42, 41, 42)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, gap)
	w.receiptStandsAt(spotOf(40))
	w.says(42, boxHandled)
	w.receiptNames(map[string]spot{})
	w.receiptStandsAt(spotOf(40))
	w.says(41, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(42)})
}

func TestInbox_LO1_AnOpenMessageUnderTwoNumbersOfAThirdMailboxIsGivenOnce(t *testing.T) {
	t.Parallel()
	const third = "store-9"
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.b.moves(storeTwo, w.now)
	w.pump()
	empty := pageOf(0)
	empty.MailboxID = storeTwo
	w.page(empty)
	w.b.moves(third, w.now)
	w.pump()
	five, seven := copyOf(5), copyOf(7)
	five.MessageID, seven.MessageID = nameOf(1), nameOf(1)
	p := pageOf(7)
	p.MailboxID, p.Copies = third, []native.SessionMailCopy{five, seven}
	w.page(p)
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(7)})
	w.receiptStandsAt(spotOf(5))
	w.opens()
	p.Copies = p.Copies[1:]
	w.page(p)
	w.hears("copy 1")
}

func TestInbox_RI2_BehindACopyThatComesToLightAtTheOwnPlaceTheOneBeforeCounts(t *testing.T) {
	t.Parallel()
	for _, from := range []uint64{0, 3, 4} {
		t.Run(fmt.Sprintf("the page begins after %d", from), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(5, 1, 2, 3, 4))
			for seq := range uint64(4) {
				w.says(seq+1, boxHandled)
			}
			w.reconnect()
			w.page(pageOf(5, seqs(from+1, 5)...))
			w.receiptNames(map[string]spot{me: spotOf(4)})
		})
	}
}

func TestInbox_LV7_AfterTheWayBackACopyThatIsPutOffHasItsNumberOfThatMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.b.moves(storeTwo, w.now)
	w.pump()
	there, same := pageOf(5), copyOf(5)
	same.MessageID = nameOf(1)
	there.MailboxID, there.Copies = storeTwo, []native.SessionMailCopy{same}
	w.page(there)
	w.b.moves(storeOne, w.now)
	w.pump()
	w.page(pageOf(0))
	w.says(1, boxNotNow)
	w.after(5 * time.Second)
	if w.mail == nil || w.mail.Reach != 1 {
		t.Fatalf("the read is %+v, want one up to 1: the number 5 is of the other mailbox", w.mail)
	}
}

func TestInbox_RC6_ThePlaceFallsBackToTheGreatestOneThatTheLibraryHadFinished(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name          string
		first, second native.SessionMailPage
		want          uint64
	}{
		{"copy 6 was hidden between them", pageOf(8, 1, 2, 3, 4, 5, 7, 8), pageOf(8, 6, 7, 8), 5},
		{"copy 8 was hidden at the own place", pageOf(8, 1, 2, 3, 4, 5, 6, 7), pageOf(8, 8), 7},
		{"copies 3 and 6 were hidden", pageOf(8, 1, 2, 4, 5, 7, 8), pageOf(8, 6), 5},
		{"the lower one of two comes to light", pageOf(8, 1, 2, 4, 5, 7, 8), pageOf(8, 3, 6), 2},
		{"other sessions' copies lie between", pageOf(80, 10, 20, 50, 70, 80), pageOf(80, 60, 70, 80), 50},
		{"nothing was finished before it", pageOf(8, 2, 3, 4, 5, 6, 7, 8), pageOf(8, 1), 0},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			gap := caseGap(1)
			w.page(run.first)
			for _, c := range run.first.Copies {
				w.says(c.Seq, boxHandled)
			}
			for w.receipt != nil {
				w.confirms()
			}
			w.reconnect()
			run.second.Gaps = pageGaps(gap)
			w.page(run.second)
			w.saysKey(gapKey(gap.GapID), boxHandled)
			want := map[string]spot{}
			if run.want != 0 {
				want[me] = spotOf(run.want)
			}
			w.receiptNames(want, gap)
		})
	}
}

func TestInbox_RC6_NoMoreThanTheLastOwnPlacesAreKept(t *testing.T) {
	t.Parallel()
	const last = ownPlaces + 20
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	for seq := uint64(1); seq <= last; seq++ {
		w.live(seq-1, seq)
		w.says(seq, boxHandled)
		w.confirms()
	}
	if len(w.b.places) != ownPlaces {
		t.Fatalf("%d own places are kept, want %d", len(w.b.places), ownPlaces)
	}
	gap := caseGap(1)
	w.reconnect()
	p := pageOf(last, last)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(last - 1)}, gap)
}

func TestInbox_RC6_AnotherMailboxHasNoOwnPlaceOfTheFirstOne(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxHandled)
	w.confirms()
	w.b.moves(storeTwo, w.now)
	w.pump()
	gap := caseGap(1)
	p := pageOf(9, 9)
	p.MailboxID, p.Gaps = storeTwo, pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, gap)
}

func TestInbox_LO1_InANewMailboxOnlyTheMessageThatWasPutOffWaits(t *testing.T) {
	t.Parallel()
	gap := caseGap(1)
	of := func(ids ...uint64) native.SessionMailPage {
		p := pageOf(uint64(len(ids)))
		p.MailboxID, p.Gaps = storeTwo, pageGaps(gap)
		for at, id := range ids {
			c := copyOf(uint64(at + 1))
			c.MessageID = nameOf(id)
			p.Copies = append(p.Copies, c)
		}
		return p
	}
	for _, run := range []struct {
		name         string
		page         native.SessionMailPage
		atOnce, then string
	}{
		{"the page is without it", of(4), "; copy 4", ""},
		{"it is the last of the page", of(4, 3), "; copy 4", "; copy 3"},
		{"it stands before another", of(3, 4), "", "; copy 3; copy 4"},
	} {
		for _, isLate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, not now after the change %t", run.name, isLate), func(t *testing.T) {
				t.Parallel()
				w := newInboxCase(t, 16)
				w.page(pageOf(3, 3))
				if !isLate {
					w.says(3, boxNotNow)
				}
				w.beats(boxBeat{store: storeTwo})
				w.pump()
				if isLate {
					w.says(3, boxNotNow)
				}
				w.after(400 * time.Millisecond)
				w.page(run.page)
				atOnce := "copy 3; " + gapKey(gap.GapID) + run.atOnce
				w.hears(atOnce)
				w.after(4600*time.Millisecond - time.Nanosecond)
				w.hears(atOnce)
				if at := w.b.wake(w.now); run.then != "" && !at.Equal(w.now.Add(time.Nanosecond)) {
					t.Fatalf("the library wakes at %s, want the end of the 5 seconds at %s", at, w.now.Add(time.Nanosecond))
				}
				w.after(time.Nanosecond)
				w.hears(atOnce + run.then)
			})
		}
	}
}

func TestInbox_RC6_AGapReceiptLeavesOutAPlaceThatANewReadingDoesNotKnow(t *testing.T) {
	t.Parallel()
	w := newMailWorld()
	for _, event := range []string{
		"a gap that is no own loss is told", "a hidden copy is stored", "the page comes", "the hidden copies come to light",
		"the page comes", "the host call fails", "another program confirms all", "a copy is stored", "time passes",
		"the page comes", "the host call succeeds", "the host handles the oldest",
	} {
		if !w.happens(event) || w.wrong != "" {
			t.Fatalf("at %q: %s", event, w.wrong)
		}
	}
	if r := w.receipt; r == nil || r.place != 0 || len(r.gaps) != 1 {
		t.Fatalf("the receipt is %+v, want one that names the saved gap and no place while copy 2, the first of the new reading, is open", r)
	}
}

func TestInbox_RC15_AMessageWhoseHigherNumberWasOnlySeenAndDroppedIsGivenOnce(t *testing.T) {
	t.Parallel()
	again := copyOf(2)
	again.MessageID = nameOf(1)
	both := pageOf(2, 1)
	both.Copies = append(both.Copies, again)
	for name, sees := range map[string]func(w *inboxCase){
		"in a page from before the sign-in": func(w *inboxCase) { w.getsDropped(both) },
		"live":                              func(w *inboxCase) { w.livesAs(1, 2, nameOf(1), storeOne) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(0))
			w.beats(boxBeat{store: storeOne, newest: 2})
			w.pump()
			sees(w)
			w.pump()
			w.page(pageOf(1, 1))
			if w.mail != nil {
				w.isRefused(native.SessionCallRefusalUnavailable, 5000)
			}
			w.says(1, boxHandled)
			w.confirms()
			w.beats(boxBeat{at: w.now.Add(time.Second), store: storeOne, newest: 2})
			w.after(7 * time.Second)
			next := pageOf(2)
			next.Copies = []native.SessionMailCopy{again}
			w.page(next)
			w.hears("copy 1")
			w.receiptNames(map[string]spot{me: spotOf(2)})
		})
	}
}

func TestInbox_RC15_AHandledMessageKeepsTheHigherNumberOfADroppedPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.opens()
	again := copyOf(2)
	again.MessageID = nameOf(1)
	higher := pageOf(2)
	higher.Copies = []native.SessionMailCopy{again}
	w.getsDropped(higher)
	w.confirms()
	w.page(pageOf(1))
	w.beats(boxBeat{store: storeOne, newest: 2})
	w.pump()
	w.page(higher)
	w.hears("copy 1")
}

func TestInbox_RC15_AMessageOutsideTheRowGoesOnceThePlaceHasPassedIt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.live(2, 3)
	if len(w.b.known) != 1 {
		t.Fatalf("%d messages are known, want copy 3, which was dropped", len(w.b.known))
	}
	w.page(pageOf(4))
	w.confirms()
	if len(w.b.known) != 0 {
		t.Fatalf("%d messages are known, want none: a page has passed copy 3 without showing it", len(w.b.known))
	}
}

func (w *inboxCase) getsDropped(p native.SessionMailPage) {
	w.t.Helper()
	number := w.b.read.number
	w.b.shuts()
	if _, err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.b.opens(w.b.sign+1, w.b.first)
	w.pump()
}

func (w *inboxCase) answersTry(number uint64, p native.SessionMailPage) {
	w.t.Helper()
	if _, err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.pump()
}

func TestInbox_RD14_AfterARestoreTheLowerPlaceCountsAndNoMessageComesTwice(t *testing.T) {
	t.Parallel()
	gap := caseGap(1)
	named := pageOf(2, 1, 2)
	named.Gaps = pageGaps(gap)
	twoTries := func(w *inboxCase) (older uint64) {
		w.after(5 * time.Second)
		older = w.b.read.number
		w.after(7 * time.Second)
		if w.b.read.number == older {
			w.t.Fatal("the read has only one try")
		}
		return older
	}
	for name, run := range map[string]struct {
		hasGap  bool
		crosses func(w *inboxCase)
	}{
		"1, the answer and then the page": {crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.confirms()
			w.page(pageOf(2, 1, 2))
		}},
		"2, the page and then the answer": {crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.page(pageOf(2, 1, 2))
			w.confirms()
		}},
		"3, the answer after two tries, the first of which Go has given up and does not hear": {crosses: func(w *inboxCase) {
			w.answersTry(twoTries(w), pageOf(2, 2))
			w.page(pageOf(2, 1, 2))
			w.confirms()
		}},
		"4, the answer between two tries, the first of which Go has given up and does not hear": {crosses: func(w *inboxCase) {
			w.answersTry(twoTries(w), pageOf(2, 2))
			w.confirms()
			w.page(pageOf(2, 1, 2))
		}},
		"5, the answer while the read is owed": {crosses: func(w *inboxCase) {
			w.confirms()
			w.after(5 * time.Second)
			w.page(pageOf(2, 1, 2))
		}},
		"a page that is dropped and then the answer": {crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.getsDropped(pageOf(2, 1, 2))
			w.confirms()
			w.page(pageOf(2, 2))
		}},
		"the answer and then a page that is dropped": {crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.confirms()
			w.getsDropped(pageOf(2, 1, 2))
			w.page(pageOf(2, 2))
		}},
		"a page that ends below the place and then the answer": {crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.getsDropped(pageOf(0))
			w.confirms()
			w.page(pageOf(2, 2))
		}},
		"9, the gap in a page and then the answer": {hasGap: true, crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.page(named)
			w.confirms()
		}},
		"9, the answer and then the gap in a page": {hasGap: true, crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.confirms()
			w.page(named)
		}},
		"9, the answer while the read is owed and then the gap": {hasGap: true, crosses: func(w *inboxCase) {
			w.confirms()
			w.after(5 * time.Second)
			w.page(named)
		}},
		"9, the answer, a first try that Go has given up and does not hear, and the gap in the second": {hasGap: true, crosses: func(w *inboxCase) {
			older := twoTries(w)
			w.confirms()
			w.answersTry(older, pageOf(2, 2))
			w.page(named)
		}},
		"9, the answer and then the gap in a page that is dropped": {hasGap: true, crosses: func(w *inboxCase) {
			w.after(5 * time.Second)
			w.confirms()
			w.getsDropped(named)
			w.page(pageOf(2, 2))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			first, gaps := pageOf(2, 1, 2), []native.SessionMailPageGap(nil)
			if run.hasGap {
				first, gaps = named, pageGaps(gap)
			}
			w.page(first)
			if run.hasGap {
				w.saysKey(gapKey(gap.GapID), boxHandled)
			}
			w.reconnect()
			w.page(first)
			if run.hasGap {
				w.receiptIsRefused(1000)
			}
			w.says(1, boxHandled)
			w.says(2, boxNotNow)
			if run.hasGap {
				w.after(time.Second)
			}
			place := map[string]spot{me: spotOf(1)}
			w.receiptNames(place, gaps...)
			run.crosses(w)
			w.after(30 * time.Second)
			w.receiptNames(place, gaps...)
			w.reconnect()
			w.page(first)
			for _, once := range append([]string{nameOf(1)}, keysOf(gaps)...) {
				if n := strings.Count(strings.Join(w.heard, "; ")+";", once+";"); n != 1 {
					t.Fatalf("the host heard %q, want %s once", w.heard, once)
				}
			}
			w.receiptNames(place, gaps...)
			w.confirms()
			w.after(time.Minute)
			if w.receipt != nil {
				t.Fatalf("the receipt %+v goes, though the last answer counts", w.receipt)
			}
		})
	}
}

func keysOf(gaps []native.SessionMailPageGap) (keys []string) {
	for _, g := range gaps {
		keys = append(keys, gapKey(g.GapID))
	}
	return keys
}

func TestInbox_RD14_TheHigherNumbersOfAPageCountUntilTheyArePassed(t *testing.T) {
	t.Parallel()
	as := func(through uint64, seqs ...uint64) native.SessionMailPage {
		p := pageOf(through)
		for _, seq := range seqs {
			c := copyOf(seq)
			c.MessageID = nameOf(1)
			p.Copies = append(p.Copies, c)
		}
		return p
	}
	t.Run("6, a first try that Go has given up and does not hear", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		older := w.b.read.number
		w.after(7 * time.Second)
		w.answersTry(older, pageOf(2))
		w.page(as(4, 3, 4))
		w.says(1, boxHandled)
		w.hears("copy 1")
		w.receiptNames(map[string]spot{me: spotOf(4)})
	})
	t.Run("6, a page from before the sign-in", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.getsDropped(as(4, 3, 4))
		w.page(as(3, 3))
		w.says(1, boxHandled)
		w.receiptNames(map[string]spot{me: spotOf(3)})
		w.confirms()
		w.beats(boxBeat{store: storeOne, newest: 4})
		w.pump()
		w.page(as(4, 4))
		w.hears("copy 1")
		w.receiptNames(map[string]spot{me: spotOf(4)})
	})
	for _, isHandled := range []bool{false, true} {
		t.Run(fmt.Sprintf("8, another mailbox in between, handled there %t", isHandled), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(as(2, 1, 2))
			w.beats(boxBeat{store: storeTwo})
			w.pump()
			if isHandled {
				w.says(1, boxHandled)
			}
			back := as(1, 1)
			back.RetryAfterMs = 1000
			w.page(back)
			if !isHandled {
				w.says(1, boxHandled)
			}
			w.receiptNames(map[string]spot{me: spotOf(1)})
			w.confirms()
			w.after(2 * time.Second)
			w.page(as(2, 2))
			w.hears("copy 1")
			w.receiptNames(map[string]spot{me: spotOf(2)})
		})
	}
}

func TestInbox_RC15_AMoveOfTheMailboxAddsNothingToAMessage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.says(1, boxHandled)
	for n := range 10 {
		store := fmt.Sprint("m", n+2)
		w.beats(boxBeat{store: store})
		w.pump()
		p := pageOf(0)
		p.MailboxID = store
		w.page(p)
	}
	if len(w.b.known) != 2 || len(w.b.known[nameOf(1)].copies) != 1 || len(w.b.known[nameOf(2)].copies) != 1 {
		t.Fatalf("%d messages are kept, copy 1 as %+v and copy 2 as %+v, want each with its one number", len(w.b.known), w.b.known[nameOf(1)].copies, w.b.known[nameOf(2)].copies)
	}
}

func TestInbox_RD14_ThePageOfATryThatWasGivenUpIsNotHeard(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	first := pageOf(1, 1)
	first.More = true
	w.page(first)
	older := w.b.read.number
	w.after(7 * time.Second)
	long := pageOf(5, 2, 3, 4, 5)
	long.More = true
	before := boxState(w.b)
	if _, err := w.b.paged(older, &native.SessionCallAnswer[native.SessionMailPage]{Result: &long}, w.now); err != nil {
		t.Fatal(err)
	}
	if after := boxState(w.b); after != before {
		t.Fatalf("the page of a try that was given up makes of\n%s\nthis:\n%s", before, after)
	}
	w.page(pageOf(3, 2, 3))
	w.hears("copy 1; copy 2; copy 3")
}

func TestInbox_RD14_TheNextReadGoesAfterThePageThatReachedFurther(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	first := pageOf(1, 1)
	first.More = true
	w.page(first)
	older := w.b.read.number
	w.after(7 * time.Second)
	long := pageOf(5, 2, 3, 4, 5)
	long.More = true
	w.page(long)
	w.answersTry(older, pageOf(3, 2, 3))
	w.hears("copy 1; copy 2; copy 3; copy 4; copy 5")
	if w.mail == nil || w.mail.After[me] != 5 {
		t.Fatalf("the next read is %+v, want one after 5", w.mail)
	}
}

func TestInbox_RD14_OnlyAPageFromTheStartTakesThePlaceBack(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2))
	w.confirms()
	w.beats(boxBeat{store: storeOne, newest: 3})
	w.pump()
	w.getsDropped(pageOf(1))
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes, though no page has shown a lower place", w.receipt)
	}
}

func TestInbox_RD14_AGapThatComesBackWaitsForTheSaveOfTheListAnswer(t *testing.T) {
	t.Parallel()
	gap := caseGap(1)
	named := pageOf(40)
	named.Gaps = pageGaps(gap)
	for _, answerFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("the receipt is answered before the page %t", answerFirst), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(named)
			w.saysKey(gapKey(gap.GapID), boxHandled)
			w.confirms()
			w.receiptNames(map[string]spot{me: spotOf(40)}, gap)
			w.b.hears(41)
			w.pump()
			if answerFirst {
				w.confirms()
			}
			w.b.answerGaps = []string{gap.GapID}
			w.page(named)
			if !answerFirst {
				w.confirms()
			}
			if w.receipt != nil {
				t.Fatalf("the receipt %+v goes before the list answer's save", w.receipt)
			}
			w.b.answerGaps = nil
			w.b.answerGapIsSaved(idsOf(gap)[0])
			w.pump()
			w.receiptNames(map[string]spot{me: spotOf(40)}, gap)
			w.hears(gapKey(gap.GapID))
		})
	}
}

func TestInbox_NF7_OneRefusalIsEnoughForAMessageWithTwoNumbers(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	again := copyOf(6)
	again.MessageID = nameOf(5)
	p := pageOf(6, 5)
	p.Copies = append(p.Copies, again)
	w.page(p)
	w.says(5, boxNever)
	w.endsRefusal(5)
	w.after(time.Minute)
	w.hears("copy 5")
	if len(w.refusals) != 1 {
		t.Fatalf("the refusals are %+v, want one", w.refusals)
	}
	w.receiptNames(map[string]spot{me: spotOf(6)})
}

func TestInbox_RD13_AWaitOfAPageBelongsToTheMailboxThatItNames(t *testing.T) {
	t.Parallel()
	for _, first := range []string{storeOne, storeTwo} {
		t.Run("the first mailbox that is known is "+first, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			late := pageOf(2, 1, 2)
			late.RetryAfterMs = 3_600_000
			number := w.b.read.number
			w.b.opens(w.b.sign+1, w.b.first)
			if _, err := w.b.paged(number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &late}, w.now); err != nil {
				t.Fatal(err)
			}
			w.calls = nil
			w.pump()
			w.beats(boxBeat{store: first, newest: 2})
			w.after(time.Second)
			if goes := len(w.calls) == 1; goes != (first == storeTwo) {
				t.Fatalf("the calls are %q, want a read only in the mailbox that the wait does not name", w.calls)
			}
		})
	}
}

func TestInbox_RD13_AWaitOfUnavailableHoldsOverAChangeOfTheMailbox(t *testing.T) {
	t.Parallel()
	wait := &native.SessionCallRefusal{Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 20_000}
	inTwo := func(seq uint64, ids ...uint64) native.SessionMailPage {
		p := pageOf(seq)
		p.MailboxID = storeTwo
		for at, id := range ids {
			c := copyOf(seq - uint64(len(ids)-1-at))
			c.MessageID = nameOf(id)
			p.Copies = append(p.Copies, c)
		}
		return p
	}
	t.Run("a read", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(0))
		w.beats(boxBeat{store: storeOne, newest: 1})
		w.pump()
		w.isRefused(native.SessionCallRefusalUnavailable, 20_000)
		w.beats(boxBeat{store: storeTwo})
		w.calls = nil
		w.after(20*time.Second - time.Nanosecond)
		w.sees("", "")
		w.after(5 * time.Second)
		w.sees("mail after=map[] reach=0", "")
	})
	t.Run("a receipt", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: wait}, w.now)
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.page(inTwo(3))
		w.calls = nil
		w.after(20*time.Second - time.Nanosecond)
		w.sees("", "")
		w.after(5 * time.Second)
		w.sees("receipt 3 gaps=0", "")
	})
	t.Run("a refusal", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.says(1, boxNever)
		w.b.refusalAnswered(nameOf(1), w.b.refusals[nameOf(1)].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: wait}, w.now)
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.calls = nil
		w.page(inTwo(3, 1))
		w.after(20*time.Second - time.Nanosecond)
		w.sees("", "copy 1")
		w.after(5 * time.Second)
		w.sees("refuse 3 host_refused", "copy 1")
	})
}

func TestInbox_LO1_ARefusalTakesTheNumberThatItsMessageHasInTheNewMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(2, 3, nameOf(1), storeTwo)
	w.says(1, boxNever)
	w.page(pageWith(storeTwo, 4, numbered(4, nameOf(4))))
	w.refuses()
	w.readsFromTheStart()
	w.page(pageWith(storeTwo, 4, numbered(3, nameOf(1)), numbered(4, nameOf(4))))
	if len(w.refusals) != 1 || w.refusals[0].MailboxID != storeTwo || w.refusals[0].Seq != 3 {
		t.Fatalf("the refusals are %+v, want one of number 3 in the new mailbox", w.refusals)
	}
	w.endsRefusal(1)
	w.receiptNames(map[string]spot{me: spotOf(3)})
	w.confirms()
	w.says(4, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(4)})
	w.hears("copy 1; copy 4")
}

func TestInbox_RD3_AFirstPageWithMoreThatNamesNothingOrIsRepeatedWaitsForThePause(t *testing.T) {
	t.Parallel()
	t.Run("it names nothing", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		empty := native.SessionMailPage{MailboxID: storeOne, LogID: logOne, More: true}
		w.calls = nil
		for _, pause := range []time.Duration{5, 10, 20, 30} {
			w.mail = nil
			if counts, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &empty}, w.now); counts || err == nil {
				t.Fatalf("the page counts %t with the error %v, want an answer that cannot be read", counts, err)
			}
			w.after(pause*time.Second - time.Nanosecond)
			w.sees("", "")
			w.after(time.Nanosecond)
			w.sees("mail after=map[] reach=0", "")
			w.calls = nil
		}
	})
	t.Run("the next page repeats it", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		hidden := pageOf(3)
		hidden.More = true
		w.page(hidden)
		w.sees("mail after=map[] reach=0; mail after=map[ses_a:3] reach=0; receipt 3 gaps=0", "")
		w.calls = nil
		if counts, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &hidden}, w.now); counts || err == nil {
			t.Fatalf("the second page counts %t with the error %v, want an answer that cannot be read", counts, err)
		}
		w.mail = nil
		w.confirms()
		w.after(5*time.Second - time.Nanosecond)
		w.sees("", "")
		w.after(time.Nanosecond)
		w.sees("mail after=map[ses_a:3] reach=0", "")
	})
}

func TestInbox_RD8_ANamedWaitIsNeverUnderASecond(t *testing.T) {
	t.Parallel()
	for ms, want := range map[uint64]time.Duration{0: time.Second, 10: time.Second, 900: 1125 * time.Millisecond, 4000: 5 * time.Second, maxWaitMs + 1: 24 * time.Hour} {
		if got := namedWait(waitOf(ms).wait, mostSpread); got != want {
			t.Errorf("a wait of %d ms becomes %s, want %s", ms, got, want)
		}
	}
}

func TestInbox_LV12_ANotNowHoldsTheNewMailboxOnlyIfItHasShownTheMessage(t *testing.T) {
	t.Parallel()
	inTwo := func(p native.SessionMailPage) native.SessionMailPage { p.MailboxID = storeTwo; return p }
	t.Run("before the first page", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.says(1, boxNotNow)
		w.page(inTwo(pageOf(4, 4)))
		w.hears("copy 1; copy 4")
	})
	t.Run("after a page without it", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		w.page(inTwo(pageOf(4, 4)))
		w.calls = nil
		w.says(1, boxNotNow)
		w.live(4, 5)
		w.after(time.Minute)
		w.sees("", "copy 1; copy 4; copy 5")
	})
	t.Run("after a page with it", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.beats(boxBeat{store: storeTwo})
		w.pump()
		same := copyOf(3)
		same.MessageID = nameOf(1)
		p := inTwo(pageOf(3))
		p.Copies = []native.SessionMailCopy{same}
		w.page(p)
		w.calls = nil
		w.says(1, boxNotNow)
		w.after(5*time.Second - time.Nanosecond)
		w.hears("copy 1")
		w.after(time.Nanosecond)
		if w.mail == nil || len(w.mail.After) != 0 {
			t.Fatalf("the read is %+v, want one from the start", w.mail)
		}
		w.page(p)
		w.hears("copy 1; copy 1")
	})
}

func TestInbox_LV12_NoLateWordBringsBackAMailboxThatWasLeft(t *testing.T) {
	t.Parallel()
	inTwo := func(p native.SessionMailPage) native.SessionMailPage { p.MailboxID = storeTwo; return p }
	other := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeOne}
	for name, says := range map[string]func(w *inboxCase, receipt uint64){
		"a live copy": func(w *inboxCase, _ uint64) { w.livesAs(1, 2, "another", storeOne) },
		"a heartbeat from before": func(w *inboxCase, _ uint64) {
			w.b.beats(boxBeat{at: w.b.enteredAt.Add(-time.Millisecond), store: storeOne, newest: 9}, w.now)
		},
		"the answer to a receipt from before": func(w *inboxCase, receipt uint64) {
			w.b.receipted(receipt, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: other}, w.now)
		},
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
			p := inTwo(pageOf(5, 5))
			p.RetryAfterMs = 7000
			w.page(p)
			w.calls = nil
			says(w, receipt)
			w.pump()
			if w.b.store != storeTwo || len(w.calls) != 0 {
				t.Fatalf("the present mailbox is %s and %q goes, want m2 and nothing in the wait that its page named", w.b.store, w.calls)
			}
			w.after(7 * time.Second)
			w.sees("mail after=map[ses_a:5] reach=0", "copy 5")
		})
	}
	t.Run("the answer to a read from before", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.beats(boxBeat{store: storeOne, newest: 2})
		w.pump()
		read := w.b.read.number
		w.beats(boxBeat{store: storeTwo})
		w.calls = nil
		if _, err := w.b.paged(read, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: other}, w.now); err != nil {
			t.Fatal(err)
		}
		w.pump()
		if w.b.store != storeTwo {
			t.Fatalf("the present mailbox is %s, want m2 until a page names another", w.b.store)
		}
		w.sees("mail after=map[] reach=0", "")
		w.page(pageOf(2, 2))
		if w.b.store != storeOne {
			t.Fatalf("the present mailbox is %s, want m1, which the page names", w.b.store)
		}
	})
}

func TestInbox_LV11_TheReceiptNamesTheCopyBeforeAGapEntryInsideAPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	w.page(pageOf(40))
	w.confirms()
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(42), nameOf(42)}, store: storeOne, before: 41, list: w.b.first, isGap: true}, copyOf(42), w.now)
	w.pump()
	p := pageOf(43, 41, 43)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(40)}, gap)
	w.confirms()
	w.says(41, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(41)})
	w.confirms()
	w.after(time.Minute)
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes, though copy 43 is still open", w.receipt)
	}
	w.says(43, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(43)})
}

func TestInbox_LV12_NeitherAFullRowNorANotNowHoldsTheReadForAnotherMailbox(t *testing.T) {
	t.Parallel()
	for name, holds := range map[string]func(w *inboxCase){
		"a full row": func(w *inboxCase) {},
		"a not now":  func(w *inboxCase) { w.says(2, boxNotNow) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 2)
			w.page(pageOf(2, 1, 2))
			holds(w)
			w.calls = nil
			w.livesAs(6, 7, "another", storeTwo)
			w.sees("mail after=map[ses_a:2] reach=0", "copy 1; copy 2")
			w.after(4 * time.Second)
			w.sees("mail after=map[ses_a:2] reach=0", "copy 1; copy 2")
		})
	}
	t.Run("the wait of a page holds it", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 2)
		p := pageOf(2, 1, 2)
		p.RetryAfterMs = 7000
		w.page(p)
		w.calls = nil
		w.livesAs(6, 7, "another", storeTwo)
		w.after(7*time.Second - time.Nanosecond)
		w.sees("", "copy 1; copy 2")
	})
}

func TestInbox_RD14_ADroppedPagesNumbersAreHeardOf(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.beats(boxBeat{store: storeOne, newest: 1})
	w.pump()
	w.calls = nil
	w.getsDropped(pageOf(3, 1, 2, 3))
	w.sees("mail after=map[] reach=3", "")
}

func TestInbox_RD4_NoLiveCopyLinesUpBehindAMessageThatWasPutOff(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.live(0, 1)
	w.says(1, boxNotNow)
	w.live(1, 2)
	w.calls = nil
	w.after(5 * time.Second)
	w.sees("mail after=map[ses_a:1] reach=2", "copy 1; copy 1")
}

func TestInbox_GP1_TheGapOfALaterPageStandsBehindAMessageThatWasPutOff(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	w.page(pageOf(2, 2))
	w.beats(boxBeat{store: storeOne, newest: 3})
	w.pump()
	w.says(2, boxNotNow)
	w.after(time.Second)
	p := pageOf(3, 3)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.after(4*time.Second - time.Nanosecond)
	w.hears("copy 2")
	w.after(time.Nanosecond)
	w.hears("copy 2; copy 2; " + gapKey(gap.GapID) + "; copy 3")
}

func TestInbox_LV12_ASecondWordOfAnotherMailboxBringsOneMoreRead(t *testing.T) {
	t.Parallel()
	for _, second := range []string{storeOne, "m3"} {
		t.Run("the second word names "+second, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1))
			w.confirms()
			w.beats(boxBeat{store: storeTwo})
			w.pump()
			inTwo := pageOf(5)
			inTwo.MailboxID = storeTwo
			w.page(inTwo)
			w.confirms()
			w.calls = nil
			w.livesAs(1, 2, "another", storeOne)
			w.livesAs(2, 3, "one more", second)
			w.sees("mail after=map[ses_a:5] reach=0", "")
			w.page(inTwo)
			w.sees("mail after=map[ses_a:5] reach=0; mail after=map[ses_a:5] reach=0", "")
			w.page(inTwo)
			w.after(time.Minute)
			w.sees("mail after=map[ses_a:5] reach=0; mail after=map[ses_a:5] reach=0", "")
		})
	}
}

func TestInbox_HB13_AMessageFromTheMailboxBeforeCountsUnderItsNewNumber(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][]uint64{
		"the open one is higher":    {1, 2},
		"the handled one is higher": {2, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(2, 1, 2))
			w.says(1, boxHandled)
			w.beats(boxBeat{store: storeTwo})
			w.pump()
			if at := w.b.atHost(); at != 0 {
				t.Fatalf("at_host names %d before the new mailbox has shown a message, want none", at)
			}
			p := pageOf(2)
			p.MailboxID = storeTwo
			for at, id := range order {
				c := copyOf(uint64(at + 1))
				c.MessageID = nameOf(id)
				p.Copies = append(p.Copies, c)
			}
			w.page(p)
			w.hears("copy 1; copy 2")
			if at := w.b.atHost(); at != 2 {
				t.Fatalf("at_host names %d, want 2, the higher new number of the two messages that the host has", at)
			}
		})
	}
}

func TestInbox_LV12_TheReadForAnotherMailboxGoesAgainUntilItsPageComes(t *testing.T) {
	t.Parallel()
	isLost := func(w *inboxCase) { w.mail = nil }
	waits := func(ms uint64) func(w *inboxCase) {
		return func(w *inboxCase) { w.isRefused(native.SessionCallRefusalUnavailable, ms) }
	}
	for _, run := range []struct {
		name   string
		holds  func(w *inboxCase)
		answer func(w *inboxCase)
		pauses []time.Duration
	}{
		{"a full row and a named wait", func(*inboxCase) {}, waits(7000), []time.Duration{7 * time.Second, 7 * time.Second}},
		{"a full row and a lost answer", func(*inboxCase) {}, isLost, []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}},
		{"a not now and a named wait", func(w *inboxCase) { w.says(2, boxNotNow) }, waits(1000), []time.Duration{time.Second, time.Second}},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 2)
			w.page(pageOf(2, 1, 2))
			run.holds(w)
			w.calls = nil
			w.livesAs(6, 7, "another", storeTwo)
			w.sees("mail after=map[ses_a:2] reach=0", "copy 1; copy 2")
			for _, pause := range run.pauses {
				w.calls = nil
				run.answer(w)
				w.after(pause - time.Nanosecond)
				w.sees("", "copy 1; copy 2")
				w.after(time.Nanosecond)
				w.sees("mail after=map[ses_a:2] reach=0", "copy 1; copy 2")
			}
			w.calls = nil
			w.page(pageOf(2))
			w.after(2 * time.Second)
			w.sees("", "copy 1; copy 2")
		})
	}
}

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
	w.page(pageOf(0))
	w.judges(x)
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
	w.after(5 * time.Second)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.after(5 * time.Second)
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

func TestInbox_RI2_ALateCopyBelowTheNumberHoldsWhateverIsConfirmed(t *testing.T) {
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
		"the answer to a receipt from before": func(w *inboxCase, _ uint64) { w.receiptHearsOf("m3") },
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

func TestInbox_LV11_TheLateEntryOfAGapHoldsItsNumberToo(t *testing.T) {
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
		w.sees("mail after=map[] reach=5", "")
		w.calls = nil
		w.page(pageOf(5))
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
		w.pageElsewhere(pageWith(storeTwo, 3))
		w.sees("mail after=map[] reach=0; receipt 3 gaps=0", "")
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
		for _, isRestored := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the records are restored %t", name, isRestored), func(t *testing.T) {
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
				heard := "copy 41"
				if isRestored {
					gap := caseGap(1)
					w.beats(boxBeat{store: storeOne, newest: 41, gaps: true, receipts: w.b.receipts})
					w.pump()
					again := pageOf(41)
					again.Gaps = pageGaps(gap)
					w.page(again)
					w.saysKey(gapKey(gap.GapID), boxHandled)
					w.confirms()
					heard += "; " + gapKey(gap.GapID)
				}
				w.receipt, w.refusals = nil, nil
				w.livesAs(41, 43, x.MessageID, storeOne)
				w.hears(heard)
				w.receiptNames(map[string]spot{me: spotOf(43)})
				if len(w.refusals) != 0 {
					t.Fatalf("the refusals %+v go again, and the service has answered", w.refusals)
				}
			})
		}
	}
}

func TestInbox_HB13_AMessageCountsUnderTheHighestNumberThatAPageShows(t *testing.T) {
	t.Parallel()
	t.Run("one page shows it twice", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageWith(storeOne, 45, numbered(43, "X"), numbered(45, "X")))
		w.hears("X")
		if at := w.b.atHost(); at != 45 {
			t.Fatalf("at_host names %d, want 45, the higher number that the page showed", at)
		}
	})
	t.Run("a live copy that is dropped does not count", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageWith(storeOne, 43, numbered(43, "X")))
		w.livesAs(44, 45, "X", storeOne)
		if at := w.b.atHost(); at != 43 {
			t.Fatalf("at_host names %d after a copy that was dropped, want 43", at)
		}
		w.page(pageWith(storeOne, 45, numbered(44, "Y"), numbered(45, "X")))
		w.hears("X; Y")
		if at := w.b.atHost(); at != 45 {
			t.Fatalf("at_host names %d after the page that shows 45, want 45", at)
		}
	})
}

func TestInbox_RD11_TheReadAfterARecoveryWaitsForNoneThatNobodyAnswered(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	for _, pause := range []time.Duration{5, 10, 20} {
		w.after(pause * time.Second)
	}
	w.b.shuts()
	w.pump()
	w.after(time.Second)
	w.calls = nil
	w.opens()
	w.sees("mail after=map[] reach=0", "")
	w.after(5*time.Second - time.Nanosecond)
	w.sees("mail after=map[] reach=0", "")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=0; mail after=map[] reach=0", "")
}

func failsByValue(t *testing.T) {
	if broken := recover(); broken != nil {
		t.Fatalf("the library breaks off: %v", broken)
	}
}

func TestInbox_HB13_AQuickHostSpeaksBeforeItsCallReturns(t *testing.T) {
	t.Parallel()
	defer failsByValue(t)
	nothing := func(*inboxCase) {}
	for name, run := range map[string]struct {
		before, after func(w *inboxCase)
		word          boxWord
		atHost        uint64
	}{
		"handled, and the receipt is answered": {before: nothing, word: boxHandled, after: (*inboxCase).confirms, atHost: 1},
		"never, and the refusal is answered": {before: nothing, word: boxNever, after: func(w *inboxCase) {
			w.endsRefusal(1)
			w.confirms()
		}, atHost: 1},
		"not now, and the message is hidden after a new connection": {before: nothing, word: boxNotNow, after: func(w *inboxCase) {
			w.reconnect()
			w.page(pageOf(1))
			w.confirms()
		}, atHost: 1},
		"handled after a stop": {before: func(w *inboxCase) { w.b.ending = true }, word: boxHandled, after: (*inboxCase).confirms, atHost: 1},
		"not now after a stop": {before: func(w *inboxCase) { w.b.ending = true }, word: boxNotNow, after: nothing, atHost: 1},
		"handled after a change of the mailbox": {before: func(w *inboxCase) {
			w.beats(boxBeat{store: storeTwo})
			w.pump()
		}, word: boxHandled, after: func(w *inboxCase) {
			w.page(pageWith(storeTwo, 2, numbered(2, nameOf(1))))
			w.confirms()
		}, atHost: 2},
	} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, the call fails %t", name, failed), func(t *testing.T) {
				t.Parallel()
				defer failsByValue(t)
				w := newInboxCase(t, 16)
				inboxPage(t, w.b, pageOf(1, 1), w.now)
				w.mail = nil
				g := w.b.next(w.now).gives[0]
				run.before(w)
				w.b.said(g.key, g.given, run.word, native.SessionRefuseReason{}, w.now)
				w.pump()
				run.after(w)
				w.b.gave(g.key, g.given, failed, w.now)
				w.after(time.Minute)
				w.hears("")
				if at := w.b.atHost(); at != run.atHost {
					t.Fatalf("at_host names %d, want %d, which the host has answered", at, run.atHost)
				}
			})
		}
	}
}

func TestInbox_ALateWordOnAnEarlierGivingChangesNothing(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	inboxPage(t, w.b, pageOf(1, 1), w.now)
	first := w.b.next(w.now).gives[0]
	w.b.gave(first.key, first.given, true, w.now)
	w.reconnect()
	w.page(pageOf(1, 1))
	w.after(5 * time.Second)
	w.hears("copy 1")
	w.b.said(first.key, first.given, boxNotNow, native.SessionRefuseReason{}, w.now)
	w.after(time.Minute)
	w.hears("copy 1")
	w.says(1, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
}

func TestInbox_HB13_ACallThatReturnsAfterARefusalCountsNothing(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	inboxPage(t, w.b, pageOf(41, 41), w.now)
	w.mail = nil
	g := w.b.next(w.now).gives[0]
	w.b.said(g.key, g.given, boxNever, native.SessionRefuseReason{}, w.now)
	w.pump()
	w.b.gave(g.key, g.given, false, w.now)
	w.livesAs(41, 43, nameOf(41), storeOne)
	if at := w.b.atHost(); at != 41 {
		t.Fatalf("at_host names %d after 43 of a message that the host refused before its call returned, want 41", at)
	}
}

func TestInbox_HB13_AMessageThatTheHostPutsOffStillCounts(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	for pause := range 5 {
		w.says(3, boxNotNow)
		if at := w.b.atHost(); at != 3 {
			t.Fatalf("at_host names %d in pause %d, want 3, which waits for the host", at, pause+1)
		}
		w.after(5 * time.Second)
	}
	w.says(3, boxNotNow)
	w.reconnect()
	if at := w.b.atHost(); at != 3 {
		t.Fatalf("at_host names %d on a new connection, want 3", at)
	}
}

func TestInbox_HB13_AMessageThatIsPutOffBelowAnOpenOneChangesNothing(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 2, 3))
	w.says(2, boxNotNow)
	if at := w.b.atHost(); at != 3 {
		t.Fatalf("at_host names %d after a \"not now\" to 2, want 3, which the host still has open", at)
	}
}

func TestInbox_RC8_HandledNamesTheCopyThatTheHostWasGiven(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]liveCopy{
		"a later copy that is dropped":        {seenCopy: seenCopy{spotOf(6), nameOf(1)}, store: storeOne, before: 5},
		"the same copy without its log place": {seenCopy: seenCopy{spot{Seq: 1}, nameOf(1)}, store: storeOne},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.b.live(comes, native.SessionMailCopy{}, w.now)
			w.pump()
			w.says(1, boxHandled)
			if h := w.receipt.Handled; h == nil || h.MessageID != nameOf(1) || h.LogSeq != 100 {
				t.Fatalf("the receipt names %+v as handled, want copy 1 at log place 100", h)
			}
		})
	}
}

func TestInbox_RD14_ADroppedPageRaisesNoPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 3))
	w.says(1, boxHandled)
	w.opens()
	w.confirms()
	w.getsDropped(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.namesNoPlaceFrom(2)
	w.page(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_HB13_ADroppedCopyInANewMailboxDoesNotCount(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(6, 7, nameOf(1), storeTwo)
	if at := w.b.atHost(); at != 0 {
		t.Fatalf("at_host names %d before a page of the new mailbox, want none", at)
	}
	w.page(pageWith(storeTwo, 7, numbered(7, nameOf(1))))
	if at := w.b.atHost(); at != 7 {
		t.Fatalf("at_host names %d after the page that shows 7, want 7", at)
	}
}

func (w *inboxCase) getsDamaged(seq uint64, store string) {
	w.b.live(liveCopy{seenCopy: seenCopy{spot: spot{Seq: seq}}, store: store}, native.SessionMailCopy{}, w.now)
	w.pump()
}

func TestInbox_LV9_ADamagedLiveCopyLeavesThePageOfTheReadThatIsOut(t *testing.T) {
	t.Parallel()
	for _, store := range []string{storeOne, storeTwo} {
		t.Run("in "+store, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1))
			w.confirms()
			w.reconnect()
			w.getsDamaged(3, store)
			w.pageElsewhere(pageWith(store, 3, numbered(2, "copy 2"), numbered(3, "copy 3")))
			w.hears("copy 2; copy 3")
		})
	}
}

func TestInbox_LV9_AStreamOfDamagedLiveCopiesKeepsNoMessageFromTheHost(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.reconnect()
	for seq := uint64(2); seq <= 11; seq++ {
		w.now = w.now.Add(time.Second)
		w.getsDamaged(seq, storeOne)
		if w.b.read.number == 0 {
			t.Fatalf("no read goes for the damaged copy %d", seq)
		}
		first := w.mail.After[me] + 1
		var copies []uint64
		for n := first; n <= seq; n++ {
			copies = append(copies, n)
		}
		w.page(pageOf(seq, copies...))
		if len(w.heard) != int(seq) {
			t.Fatalf("the host heard %q, want each of the %d copies", w.heard, seq)
		}
	}
}

func TestInbox_RC15_AMessageStaysKnownWhileTheServiceStandsBelowIt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(3, 2, 3)
	p.More = true
	w.page(p)
	w.says(2, boxHandled)
	w.confirms()
	w.says(3, boxHandled)
	w.receiptStandsAt(spotOf(1))
	w.page(pageOf(4))
	w.reconnect()
	w.page(pageOf(4, 2, 3))
	w.hears("copy 2; copy 3")
}

func TestInbox_RI2_ALateCopyAboveALowerAnswerIsReadAndHoldsThePlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3))
	w.confirms()
	w.live(3, 4)
	w.says(4, boxHandled)
	w.receiptStandsAt(spotOf(1))
	w.calls, w.receipt = nil, nil
	w.live(1, 2)
	w.sees("mail after=map[] reach=4", "copy 4")
	w.after(time.Minute)
	w.namesNoPlaceFrom(2)
	w.page(pageOf(4, 2, 4))
	w.hears("copy 4; copy 2")
}

func TestInbox_LV12_ANumberHeardOfBeforeItsMailboxStoodIsNoReach(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1))
	w.confirms()
	w.livesAs(48213, 48214, "another", storeTwo)
	w.calls = nil
	w.beats(boxBeat{store: storeTwo})
	w.mail = nil
	if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo,
	}}, w.now); err != nil {
		t.Fatal(err)
	}
	w.pump()
	w.sees("mail after=map[] reach=0", "")
	w.page(pageWith(storeTwo, 47500))
	w.livesAs(47500, 47501, "the next", storeTwo)
	w.hears("the next")
}

func TestInbox_HB13_AForgottenMessageCountsInItsOwnMailboxAlone(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(5, 5))
	w.says(5, boxHandled)
	w.confirms()
	if at := w.b.atHost(); len(w.b.known) != 0 || at != 5 {
		t.Fatalf("%d messages are known and at_host names %d, want none known and 5", len(w.b.known), at)
	}
	w.beats(boxBeat{store: storeTwo})
	if at := w.b.atHost(); at != 0 {
		t.Fatalf("at_host names %d in the new mailbox, want none", at)
	}
}

func TestInbox_RD10_ANewSignInShortensNoWaitThatTheServiceNamed(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.isRefused(native.SessionCallRefusalUnavailable, 60_000)
	w.calls = nil
	w.opens()
	w.after(time.Minute - time.Nanosecond)
	w.sees("", "")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=0", "")
}

func TestInbox_RC6_ANumberThatNoPageHasShownIsNoPlaceOfAForgottenMessage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	w.page(pageOf(1, 1))
	w.livesAs(0, 2, nameOf(1), storeOne)
	w.says(1, boxHandled)
	w.page(pageOf(3, 3))
	w.confirms()
	w.says(3, boxHandled)
	w.confirms()
	if len(w.b.known) != 0 {
		t.Fatalf("%d messages are known, want none", len(w.b.known))
	}
	w.reconnect()
	p := pageOf(3, 3)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)}, gap)
}

func TestInbox_GP4_AGapThatAListAnswerHasSavedIsConfirmedOnce(t *testing.T) {
	t.Parallel()
	for name, word := range map[string]boxWord{"handled": boxHandled, "not now": boxNotNow} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			gap := caseGap(1)
			p := pageOf(0)
			p.Gaps = pageGaps(gap)
			w.page(p)
			w.b.answerGapIsSaved(idsOf(gap)[0])
			w.pump()
			w.receiptNames(map[string]spot{}, gap)
			w.confirms()
			w.calls = nil
			w.saysKey(gapKey(gap.GapID), word)
			w.after(time.Minute)
			w.sees("", gapKey(gap.GapID))
		})
	}
}

func TestInbox_HB12_AnAnswerAboveAnOpenMessageDoesNotRaiseTheAnsweredPlace(t *testing.T) {
	t.Parallel()
	for _, answer := range []uint64{4, 10} {
		t.Run(fmt.Sprintf("the answer is %d", answer), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(4, 1, 4))
			w.says(1, boxHandled)
			w.receiptStandsAt(spotOf(answer))
			w.calls = nil
			w.live(1, 2)
			w.sees("mail after=map[] reach=4", "copy 1; copy 4")
		})
	}
}

func TestInbox_LV12_TheAnsweredPlaceGoesWithItsMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(1, 2, "late", storeTwo)
	w.page(pageWith(storeTwo, 3))
	w.namesNoPlaceFrom(2)
	w.page(pageWith(storeTwo, 3, numbered(2, "late")))
	w.hears("late")
}

func TestInbox_HB12_AnAnswerWhileTheFirstMessageIsOpenIsNoAnsweredPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	p := pageOf(4, 1, 4)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.receiptNames(map[string]spot{}, gap)
	w.receiptStandsAt(spotOf(4))
	w.calls = nil
	w.live(1, 2)
	w.sees("mail after=map[] reach=4", gapKey(gap.GapID)+"; copy 1; copy 4")
}

func TestInbox_RD13_OnlyANewerHeartbeatEndsTheWaitOfAPage(t *testing.T) {
	t.Parallel()
	inWait := func(t *testing.T, knownBefore bool) *inboxCase {
		t.Helper()
		w := newInboxCase(t, 16)
		w.page(pageOf(1))
		w.confirms()
		if knownBefore {
			w.beats(boxBeat{store: storeTwo})
			w.pump()
		} else {
			w.reconnect()
		}
		w.after(2 * time.Second)
		p := pageWith(storeTwo, 0)
		p.RetryAfterMs = 600_000
		w.pageElsewhere(p)
		w.calls = nil
		w.now = w.now.Add(time.Second)
		return w
	}
	for _, knownBefore := range []bool{false, true} {
		t.Run(fmt.Sprintf("m2 was known before its page %t", knownBefore), func(t *testing.T) {
			t.Parallel()
			t.Run("a heartbeat after the page", func(t *testing.T) {
				t.Parallel()
				w := inWait(t, knownBefore)
				w.beats(boxBeat{store: storeOne})
				w.pump()
				w.sees("mail after=map[] reach=0", "")
			})
			t.Run("a heartbeat before the page", func(t *testing.T) {
				t.Parallel()
				w := inWait(t, knownBefore)
				w.b.beats(boxBeat{at: w.now.Add(-2 * time.Second), store: storeOne}, w.now)
				w.pump()
				w.after(time.Minute)
				w.sees("", "")
			})
			t.Run("a live copy", func(t *testing.T) {
				t.Parallel()
				w := inWait(t, knownBefore)
				w.livesAs(1, 2, "another", storeOne)
				w.after(time.Minute)
				w.sees("", "")
			})
		})
	}
}

func TestInbox_HB12_ASavedGapWaitsForThePauseOfThePlaceThatItsReceiptRepeats(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	w.page(pageOf(40, 40))
	w.says(40, boxHandled)
	w.receiptStandsAt(spotOf(39))
	w.beats(boxBeat{store: storeOne, newest: 40, gaps: true, receipts: w.b.receipts})
	w.pump()
	p := pageOf(40)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.after(5*time.Second - time.Nanosecond)
	if w.receipt != nil {
		t.Fatalf("the receipt %+v repeats place 40 within its pause", w.receipt)
	}
	w.after(time.Nanosecond)
	w.receiptNames(map[string]spot{me: spotOf(40)}, gap)
}

func TestInbox_RC6_InAMailboxThatComesBackTheGapReceiptPassesNoOpenMessage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	w.page(pageOf(40))
	w.confirms()
	w.live(40, 41)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 0))
	w.beats(boxBeat{store: storeOne})
	w.pump()
	p := pageOf(41)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	if w.receipt == nil || !slices.Equal(w.receipt.Gaps, idsOf(gap)) {
		t.Fatalf("the receipt is %+v, want one for the saved gap", w.receipt)
	}
	w.namesNoPlaceFrom(41)
	w.confirms()
	w.says(41, boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(41)})
}

func TestInbox_RD13_OnlyAnAnswerToANewerCallEndsTheWaitOfAPage(t *testing.T) {
	t.Parallel()
	for name, word := range map[string]boxWord{"a receipt": boxHandled, "a refusal": boxNever} {
		for _, run := range []struct {
			isOlder bool
			between time.Duration
		}{{true, time.Second}, {false, time.Second}, {true, 0}, {false, 0}} {
			t.Run(fmt.Sprintf("%s, it went before the page %t, with %s between them", name, run.isOlder, run.between), func(t *testing.T) {
				t.Parallel()
				w := newInboxCase(t, 16)
				w.page(pageOf(1))
				w.confirms()
				w.beats(boxBeat{store: storeTwo})
				w.pump()
				w.page(pageWith(storeTwo, 1, numbered(1, "another")))
				w.livesAs(2, 3, "later", storeTwo)
				if run.isOlder {
					w.saysKey("another", word)
				}
				w.after(run.between)
				p := pageWith(storeTwo, 1)
				p.RetryAfterMs = 600_000
				w.page(p)
				w.after(run.between)
				if !run.isOlder {
					w.saysKey("another", word)
				}
				w.calls = nil
				other := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeOne}
				if r := w.b.refusals["another"]; r != nil {
					w.b.refusalAnswered("another", r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: other}, w.now)
				} else {
					w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Refusal: other}, w.now)
				}
				w.pump()
				goes := slices.ContainsFunc(w.calls, func(c string) bool { return strings.HasPrefix(c, "mail") })
				if goes == run.isOlder {
					t.Fatalf("the calls are %q within the ten minutes that the page named, want a read %t", w.calls, !run.isOlder)
				}
			})
		}
	}
}

func TestInbox_RC15_ALateSecondNumberOfAFinishedMessageKeepsItKnown(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1))
	w.beats(boxBeat{store: storeOne, newest: 3})
	w.pump()
	w.says(1, boxHandled)
	w.confirms()
	w.livesAs(1, 2, nameOf(1), storeOne)
	w.live(2, 3)
	w.says(3, boxHandled)
	w.receiptStandsAt(spotOf(1))
	w.page(pageOf(3, 3))
	w.reconnect()
	w.page(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.hears("copy 1; copy 3")
}

func TestInbox_HB12_TheEndOfAPageStaysAPlaceBesideAFinishedMessage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1))
	w.says(1, boxHandled)
	w.livesAs(1, 2, nameOf(1), storeOne)
	w.live(2, 3)
	w.receiptStandsAt(spotOf(1))
	w.after(time.Minute)
	w.receiptNames(map[string]spot{me: spotOf(2)})
}

func TestInbox_LV12_ANotNowLeavesThePageOfAMailboxThatHasNotShownTheMessage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(6, 7, nameOf(1), storeTwo)
	w.says(1, boxNotNow)
	w.page(pageWith(storeTwo, 1, numbered(1, "another")))
	w.hears("copy 1; another")
}

func TestInbox_RD14_ADroppedPageRaisesNoPlaceOfARefusedMessage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 3))
	w.says(1, boxNever)
	w.endsRefusal(1)
	w.opens()
	w.confirms()
	w.getsDropped(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.namesNoPlaceFrom(2)
}

func TestInbox_RD14_AnAnsweredRefusalMakesNoPlaceOfANumberThatWasOnlyHeardOf(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3, 1, 3))
	w.says(1, boxNever)
	w.opens()
	w.getsDropped(pageWith(storeOne, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.page(pageOf(3, 3))
	w.endsRefusal(1)
	w.namesNoPlaceFrom(2)
}

func TestInbox_GP1_AnAnsweredReceiptEndsTheWordOfAnOlderHeartbeatOnGaps(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	gap := caseGap(1)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.b.answerGapIsSaved(idsOf(gap)[0])
	w.pump()
	w.confirms()
	w.calls = nil
	w.says(1, boxHandled)
	w.sees("receipt 1 gaps=0", "copy 1")
}

func TestInbox_GP4_AGapThatAListSavesHoldsTheNextReadNoLonger(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	gap := caseGap(1)
	first, second := pageOf(1), pageOf(2)
	first.Gaps, first.More, second.More = pageGaps(gap), true, true
	w.page(first)
	w.saysKey(gapKey(gap.GapID), boxNotNow)
	if w.b.read.number != 0 {
		w.page(second)
	}
	w.calls = nil
	w.b.answerGapIsSaved(idsOf(gap)[0])
	w.pump()
	if !slices.ContainsFunc(w.calls, func(c string) bool { return strings.HasPrefix(c, "mail") }) {
		t.Fatalf("the calls are %q, want the read of the next page at once", w.calls)
	}
}

func TestInbox_HB13_ARefusedMessageRaisesTheNumberAtTheHostNoMore(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(41, 41))
	w.says(41, boxNever)
	w.endsRefusal(41)
	w.confirms()
	w.livesAs(41, 43, nameOf(41), storeOne)
	if at := w.b.atHost(); at != 41 {
		t.Fatalf("at_host names %d after 43 of a message that the host has refused, want 41", at)
	}
}

func TestInbox_LO1_AMessageHoldsALowerNumberThatWasOnlyHeardOf(t *testing.T) {
	t.Parallel()
	for _, word := range []boxWord{boxHandled, boxNever} {
		t.Run(map[boxWord]string{boxHandled: "the host has the message", boxNever: "its refusal has no answer"}[word], func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.livesAs(0, 1, "X", storeOne)
			w.page(pageWith(storeOne, 2, numbered(2, "X")))
			w.hears("X")
			if word == boxNever {
				w.saysKey("X", boxNever)
			}
			w.reconnect()
			p := pageOf(1)
			p.More = true
			w.page(p)
			held := uint64(1)
			if word == boxNever {
				held = 2
				w.receiptsAt(spotOf(1))
				w.confirms()
			}
			w.namesNoPlaceFrom(held)
			w.page(pageWith(storeOne, 2, numbered(2, "X")))
			w.namesNoPlaceFrom(held)
			if word == boxNever {
				w.b.refusalAnswered("X", w.b.refusals["X"].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
				w.pump()
			} else {
				w.saysKey("X", boxHandled)
			}
			w.receiptsAt(spotOf(2))
		})
	}
}

func putsOffWhatIsOnlyHeardOf(t *testing.T) *inboxCase {
	t.Helper()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.livesAs(2, 3, nameOf(1), storeTwo)
	w.page(pageWith(storeTwo, 3))
	w.calls = nil
	w.says(1, boxNotNow)
	return w
}

func TestInbox_LV12_ANotNowOwesTheReadOfANumberThatWasOnlyHeardOf(t *testing.T) {
	t.Parallel()
	w := putsOffWhatIsOnlyHeardOf(t)
	w.sees("mail after=map[] reach=3", "copy 1")
	w.page(pageWith(storeTwo, 3, numbered(3, nameOf(1))))
	w.after(putOffPause)
	w.sees("mail after=map[] reach=3", "copy 1; copy 1")
}

func TestInbox_LV12_AMessageThatWasPutOffIsNotConfirmedUnread(t *testing.T) {
	t.Parallel()
	w := putsOffWhatIsOnlyHeardOf(t)
	w.beats(boxBeat{store: storeTwo, newest: 4})
	w.pump()
	p := pageWith(storeTwo, 4, numbered(3, nameOf(1)), numbered(4, nameOf(4)))
	if w.mail != nil && len(w.mail.After) != 0 {
		p.Copies = p.Copies[1:]
	}
	w.page(p)
	w.after(putOffPause)
	w.says(4, boxHandled)
	w.namesNoPlaceFrom(3)
	w.receiptStandsAt(spot{LogID: logOne})
	w.says(1, boxHandled)
	w.receiptsAt(spotOf(4))
}

func TestInbox_LV12_WhileTwoServicesDifferEachCallGoesAgainWithGrowingPauses(t *testing.T) {
	t.Parallel()
	elsewhere := &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeOne}
	for name, run := range map[string]struct {
		call    string
		more    bool
		starts  func(*inboxCase)
		answers func(w *inboxCase, isElsewhere bool)
		next    func(*inboxCase)
	}{
		"a receipt": {
			call:   "receipt 1 gaps=0",
			starts: func(w *inboxCase) { w.says(1, boxHandled) },
			answers: func(w *inboxCase, isElsewhere bool) {
				a := &native.SessionCallAnswer[native.SessionPlaces]{Result: &native.SessionPlaces{
					MailboxID: storeTwo, LogID: logOne, Places: map[string]native.SessionPlace{me: spotOf(1)},
				}}
				if isElsewhere {
					a = &native.SessionCallAnswer[native.SessionPlaces]{Refusal: elsewhere}
				}
				w.b.receipted(w.b.receipt.number, a, w.now)
			},
		},
		"a refusal": {
			call:   "refuse 1 host_refused",
			starts: func(w *inboxCase) { w.says(1, boxNever) },
			answers: func(w *inboxCase, isElsewhere bool) {
				a := &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}
				if isElsewhere {
					a = &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: elsewhere}
				}
				w.b.refusalAnswered(nameOf(1), w.b.refusals[nameOf(1)].number, a, w.now)
			},
		},
		"an owed read": {
			call:   "mail after=map[ses_a:1] reach=0",
			more:   true,
			starts: func(*inboxCase) {},
			answers: func(w *inboxCase, isElsewhere bool) {
				p := pageWith(storeTwo, 2, numbered(2, nameOf(2)))
				a := &native.SessionCallAnswer[native.SessionMailPage]{Result: &p}
				if isElsewhere {
					a = &native.SessionCallAnswer[native.SessionMailPage]{Refusal: elsewhere}
				}
				if _, err := w.b.paged(w.b.read.number, a, w.now); err != nil {
					w.t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			shown := pageWith(storeTwo, 1, numbered(1, nameOf(1)))
			shown.More = run.more
			w.calls = nil
			w.page(shown)
			run.starts(w)
			w.sees(run.call, "copy 1")
			for _, pause := range []time.Duration{5, 10, 20, 30, 30} {
				w.calls = nil
				run.answers(w, true)
				w.pump()
				w.sees("mail after=map[] reach=0", "copy 1")
				w.page(shown)
				if at := w.b.wake(w.now); at.IsZero() || at.After(w.now.Add(pause*time.Second)) {
					t.Fatalf("the library wakes at %s, want it %s after the answer", at, pause*time.Second)
				}
				w.after(pause*time.Second - time.Nanosecond)
				w.sees("mail after=map[] reach=0", "copy 1")
				w.after(time.Nanosecond)
				w.sees("mail after=map[] reach=0; "+run.call, "copy 1")
			}
			run.answers(w, false)
			if len(w.b.sentAway) != 0 {
				t.Fatalf("after an answer that says how it went %+v still waits", w.b.sentAway)
			}
		})
	}
}

func TestInbox_RD14_ALatePageOfATryThatWasGivenUpGivesNothingAndTakesNothingBack(t *testing.T) {
	t.Parallel()
	for name, second := range map[string]native.SessionMailPage{
		"the second try shows no copy": pageOf(1),
		"the second try shows 2 alone": pageOf(2, 2),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			older := w.b.read.number
			w.after(5 * time.Second)
			w.page(second)
			through := second.Through[me].Seq
			if through == 2 {
				w.says(2, boxHandled)
			}
			w.receiptsAt(spotOf(through))
			w.receiptStandsAt(spotOf(through))
			before := boxState(w.b)
			w.answersTry(older, pageOf(through, 1))
			if after := boxState(w.b); after != before {
				t.Fatalf("the late page of the first try makes of\n%s\nthis:\n%s", before, after)
			}
		})
	}
}

func TestInbox_LV12_AWordOfAnotherMailboxEndsWhenTheLibraryGoesThere(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(0)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.b.live(liveCopy{seenCopy: seenCopy{spotOf(1), nameOf(1)}, store: storeTwo, list: w.b.first}, copyOf(1), w.now)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.saysKey(gapKey(g.GapID), boxNotNow)
	w.calls = nil
	w.page(pageWith(storeTwo, 1, numbered(1, nameOf(1))))
	w.after(putOffPause - time.Nanosecond)
	if len(w.calls) != 0 {
		t.Fatalf("the calls are %q within the pause of the \"not now\", want none", w.calls)
	}
	w.after(time.Nanosecond)
	if len(w.calls) == 0 {
		t.Fatal("no read goes after the pause")
	}
}

func TestInbox_RI2_APageThatOnlyNamesAWaitLeavesTheReachOfAnOwedRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(5))
	w.livesAs(1, 2, nameOf(2), storeOne)
	w.calls = nil
	p := pageOf(0)
	p.Through, p.RetryAfterMs = nil, 5000
	w.page(p)
	w.after(5 * time.Second)
	w.sees("mail after=map[] reach=5", "")
}

func TestInbox_GP4_TheReadWaitsOnlyForThePauseOfWhatIsStillPutOff(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(1, 1)
	p.Gaps, p.More = pageGaps(g), true
	w.page(p)
	w.says(1, boxNotNow)
	w.after(4 * time.Second)
	w.saysKey(gapKey(g.GapID), boxNotNow)
	w.b.answerGapIsSaved(idsOf(g)[0])
	w.calls = nil
	w.after(time.Second)
	w.says(1, boxHandled)
	if w.mail == nil || w.mail.After[me] != 1 {
		t.Fatalf("the calls are %q once the message is handled, want the read after 1", w.calls)
	}
}

func TestInbox_LV5_NoLiveCopyIsTakenWhileOneIsStillPutOff(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.live(0, 1)
	w.live(1, 2)
	w.says(1, boxNotNow)
	w.after(4 * time.Second)
	w.says(2, boxNotNow)
	w.after(time.Second)
	w.live(2, 3)
	if at := w.b.number.Seq; at != 2 {
		t.Fatalf("the number is %d while 2 is still put off, want 2", at)
	}
}

func TestInbox_HB12_TheEndOfAPageStaysAPlaceBesideAMessageThatIsBeingRefused(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2))
	w.receiptsAt(spotOf(2))
	w.live(2, 3)
	w.live(3, 4)
	w.says(4, boxNever)
	w.livesAs(1, 2, nameOf(4), storeOne)
	w.receiptStandsAt(spotOf(1))
	w.endsRefusal(4)
	w.after(5 * time.Second)
	w.receiptsAt(spotOf(2))
}

func TestInbox_RC15_ALateNumberOfAnOpenMessageKeepsItKnownInItsMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 3))
	w.receiptStandsAt(spotOf(3))
	w.livesAs(1, 2, nameOf(1), storeTwo)
	w.says(1, boxHandled)
	w.beats(boxBeat{store: storeOne})
	w.pump()
	w.page(pageOf(1, 1))
	w.receiptStandsAt(spotOf(1))
	w.receiptsAt(spotOf(1))
	w.receiptStandsAt(spotOf(1))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 3, numbered(2, nameOf(1)), numbered(3, nameOf(3))))
	w.hears("copy 1; copy 3")
}

func TestInbox_LV12_ANotNowAsksForTheNumberOfThePresentMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(41, 41))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 2, numbered(2, nameOf(41))))
	w.says(41, boxNotNow)
	w.calls = nil
	w.after(putOffPause)
	w.sees("mail after=map[] reach=2", "copy 41")
}

func TestInbox_LV12_TheReadThatNamesNoMailboxWaitsForNoPauseOfOneThatDoes(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	isSentTo := func(store string) {
		if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
			Code: native.SessionCallRefusalOtherMailbox, MailboxID: store,
		}}, w.now); err != nil {
			t.Fatal(err)
		}
		w.pump()
	}
	one, two := pageOf(1, 1), pageWith(storeTwo, 1, numbered(1, "another"))
	one.More, two.More = true, true
	w.page(one)
	isSentTo(storeTwo)
	w.page(two)
	w.calls = nil
	isSentTo(storeOne)
	w.sees("mail after=map[] reach=0", "copy 1; another")
}

func TestInbox_LV12_AnAnswerOfAnotherMailboxThanTheReadNamedIsNotRead(t *testing.T) {
	t.Parallel()
	other := pageWith(storeTwo, 1, numbered(1, "another"))
	for name, run := range map[string]struct {
		read    string
		starts  func(*inboxCase)
		answers func(*inboxCase) error
	}{
		"a page of m2 for a read that names m1": {
			read: "mail after=map[ses_a:1] reach=0",
			starts: func(w *inboxCase) {
				p := pageOf(1, 1)
				p.More = true
				w.page(p)
			},
			answers: func(w *inboxCase) error {
				_, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &other}, w.now)
				return err
			},
		},
		"another mailbox for a read that names none": {
			read:   "mail after=map[] reach=0",
			starts: func(w *inboxCase) { w.beats(boxBeat{store: storeOne}); w.pump() },
			answers: func(w *inboxCase) error {
				_, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
					Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo,
				}}, w.now)
				return err
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			run.starts(w)
			for _, pause := range []time.Duration{5, 10, 20, 30, 30} {
				w.calls = nil
				if err := run.answers(w); !errors.Is(err, errOtherStore) {
					t.Fatalf("the answer is taken with %v, want %v", err, errOtherStore)
				}
				w.after(pause*time.Second - time.Nanosecond)
				if len(w.calls) != 0 || w.b.store != storeOne {
					t.Fatalf("in %q the calls are %q before %s are over, want none", w.b.store, w.calls, pause*time.Second)
				}
				w.after(time.Nanosecond)
				if len(w.calls) != 1 || w.calls[0] != run.read {
					t.Fatalf("the calls are %q after the pause, want %q", w.calls, run.read)
				}
			}
		})
	}
}

func TestInbox_LV2_APageBelowTheReachDoesNotEndTheOwnRecord(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(42))
	w.confirms()
	w.reconnect()
	w.page(pageOf(41))
	if w.b.isReadToTheEnd() {
		t.Fatal("the own record counts as read to its end by a page below the number that the read named")
	}
	w.page(pageOf(42))
	if !w.b.isReadToTheEnd() {
		t.Fatal("the own record is not read to its end by the page that reaches the number")
	}
}

func TestInbox_RD13_AfterAnObsoleteAnswerThatCannotBeReadTheNextReadGoesAtOnce(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.beats(boxBeat{store: storeOne})
	w.pump()
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.calls = nil
	if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeOne,
	}}, w.now); !errors.Is(err, errOtherStore) {
		t.Fatalf("the answer is taken with %v, want %v", err, errOtherStore)
	}
	w.pump()
	w.sees("mail after=map[] reach=0", "")
}

func TestInbox_NF6_TheModeIsJudgedEachTimeTheMessageGoesToTheHost(t *testing.T) {
	t.Parallel()
	for _, isLive := range []bool{false, true} {
		starts := func(t *testing.T, slots int) (w *inboxCase, narrows func(), copies []native.SessionMailCopy) {
			t.Helper()
			modes := []string{"steer", "btw"}
			w = newInboxCase(t, slots)
			w.b.limits.judge = func(c native.SessionMailCopy) *mailFault { return mailJudge(me, modes)(c) }
			copies = []native.SessionMailCopy{judgeCopy(1), judgeCopy(2), judgeCopy(3)}
			return w, func() { modes = modes[:1] }, copies
		}
		brings := func(w *inboxCase, copies ...native.SessionMailCopy) {
			if !isLive {
				p := pageOf(copies[len(copies)-1].Seq)
				p.Copies = copies
				w.page(p)
				return
			}
			if w.b.reading == noReading {
				w.page(pageOf(0))
			}
			for _, c := range copies {
				w.b.live(liveCopy{seenCopy: seenCopy{spotOf(c.Seq), c.MessageID}, store: storeOne, before: c.Seq - 1, list: w.b.first}, c, w.now)
				w.pump()
			}
		}
		isRefused := func(w *inboxCase, want native.SessionMailCopy) {
			w.t.Helper()
			if len(w.refusals) != 1 || w.refusals[0].Seq != want.Seq || w.refusals[0].Reason.Kind != native.RefuseKindHostRefused {
				w.t.Fatalf("the refusals are %+v, want one of %d as refused by the host", w.refusals, want.Seq)
			}
		}
		t.Run(fmt.Sprintf("live %t, after a not now", isLive), func(t *testing.T) {
			t.Parallel()
			w, narrows, copies := starts(t, 16)
			copies[0].Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
			brings(w, copies[0])
			w.saysKey(copies[0].MessageID, boxNotNow)
			narrows()
			w.after(putOffPause)
			want := copies[0].MessageID
			if !isLive {
				want += "; " + copies[0].MessageID
				w.saysKey(copies[0].MessageID, boxNever)
			}
			w.hears(want)
			isRefused(w, copies[0])
		})
		t.Run(fmt.Sprintf("live %t, while it waits behind another", isLive), func(t *testing.T) {
			t.Parallel()
			w, narrows, copies := starts(t, 3)
			copies[1].Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
			if !isLive {
				w.b.limits.open = 1
				brings(w, copies...)
				narrows()
				w.saysKey(copies[0].MessageID, boxHandled)
			} else {
				w.page(pageOf(0))
				for _, c := range copies {
					w.b.live(liveCopy{seenCopy: seenCopy{spotOf(c.Seq), c.MessageID}, store: storeOne, before: c.Seq - 1, list: w.b.first}, c, w.now)
					for _, g := range w.b.next(w.now).gives {
						w.heard, w.given[g.key] = append(w.heard, g.key), g.given
					}
				}
				narrows()
				w.b.gave(copies[0].MessageID, w.given[copies[0].MessageID], false, w.now)
				w.pump()
			}
			want := copies[0].MessageID + "; " + copies[2].MessageID
			if !isLive {
				want = copies[0].MessageID + "; " + copies[1].MessageID + "; " + copies[2].MessageID
				w.saysKey(copies[1].MessageID, boxNever)
			}
			w.hears(want)
			isRefused(w, copies[1])
		})
		t.Run(fmt.Sprintf("live %t, while the host has it", isLive), func(t *testing.T) {
			t.Parallel()
			w, narrows, copies := starts(t, 16)
			copies[0].Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
			brings(w, copies[0])
			narrows()
			w.after(time.Minute)
			w.saysKey(copies[0].MessageID, boxHandled)
			if len(w.refusals) != 0 || w.b.handled == nil || w.b.handled.MessageID != copies[0].MessageID {
				t.Fatalf("the refusals are %+v and %+v is handled, want no refusal of a message that the host has", w.refusals, w.b.handled)
			}
		})
	}
}

func (w *inboxCase) refusalHears(id string, number uint64, a native.SessionCallAnswer[native.SessionRefuseResult]) {
	w.b.refusalAnswered(id, number, &a, w.now)
	w.pump()
}

func sentToOne[T any]() native.SessionCallAnswer[T] {
	return native.SessionCallAnswer[T]{Refusal: &native.SessionCallRefusal{Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeOne}}
}

func TestInbox_NF7_OfTheRefusalsThatAreDueTheOneThatHasWaitedLongestGoesFirst(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	shown := pageWith(storeTwo, 2, numbered(1, "a"), numbered(2, "b"))
	w.page(shown)
	w.saysKey("a", boxNever)
	w.saysKey("b", boxNever)
	w.refusalHears("a", w.b.refusals["a"].number, sentToOne[native.SessionRefuseResult]())
	w.page(shown)
	gone := map[uint64]int{}
	for range 6 {
		w.refusals = nil
		w.after(30 * time.Second)
		for _, r := range w.refusals {
			gone[r.Seq]++
			id := map[uint64]string{1: "a", 2: "b"}[r.Seq]
			w.refusalHears(id, w.b.refusals[id].number, native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{
				Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 5000,
			}})
		}
	}
	if gone[1] == 0 || gone[2] == 0 {
		t.Fatalf("the refusals of 1 and 2 go %v times while the first is told to wait each time, want both to go", gone)
	}
}

func TestInbox_RD5_TheReadGoesForTheFirstMessageThatIsDueAgain(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.reconnect()
	w.page(pageOf(2, 1, 2))
	w.says(1, boxNotNow)
	w.after(4 * time.Second)
	w.says(2, boxNotNow)
	w.calls = nil
	w.after(time.Second - time.Nanosecond)
	w.sees("", "copy 1; copy 2")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
}

func TestInbox_GP4_APauseEndsOnceTheReadingStandsAgain(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(1)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.reconnect()
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxNotNow)
	w.after(time.Second)
	w.livesAs(6, 7, "another", storeTwo)
	w.b.answerGapIsSaved(idsOf(g)[0])
	more := pageOf(2)
	more.More = true
	w.page(more)
	if w.mail == nil || w.mail.After[me] != 2 {
		t.Fatalf("the calls are %q after a page that says more, and nothing is put off, want the read after 2", w.calls)
	}
}

func TestInbox_LV12_TheAnswerToARefusalOfTheMailboxBeforeEndsItsPauses(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	shown := pageWith(storeTwo, 1, numbered(1, "a"))
	w.page(shown)
	w.saysKey("a", boxNever)
	w.refusalHears("a", w.b.refusals["a"].number, sentToOne[native.SessionRefuseResult]())
	w.page(shown)
	w.after(5 * time.Second)
	number := w.b.refusals["a"].number
	w.beats(boxBeat{store: storeOne})
	w.pump()
	w.refusalHears("a", number, native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusNotHere}})
	w.page(pageOf(0))
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.refusals = nil
	w.page(shown)
	if len(w.refusals) != 1 {
		t.Fatalf("the refusals are %+v once the mailbox is the present one again, want one at once", w.refusals)
	}
}

func inPauseAfterOtherMailbox(t *testing.T) (w *inboxCase, one native.SessionMailPage) {
	t.Helper()
	w, one = newInboxCase(t, 16), pageOf(1, 1)
	one.More = true
	w.page(one)
	a := sentToOne[native.SessionMailPage]()
	a.Refusal.MailboxID = storeTwo
	if _, err := w.b.paged(w.b.read.number, &a, w.now); err != nil {
		t.Fatal(err)
	}
	w.pump()
	w.page(one)
	w.beats(boxBeat{store: storeOne, newest: 5})
	w.calls = nil
	return w, one
}

func TestInbox_RD5_TheFirstReadOfAConnectionGoesAtOnceAndLeavesTheNumberOut(t *testing.T) {
	t.Parallel()
	w, one := inPauseAfterOtherMailbox(t)
	w.reconnect()
	w.sees("mail after=map[] reach=0", "copy 1")
	if w.mail == nil || w.mail.MailboxID != "" {
		t.Fatalf("the first read of the connection is %+v within the pause, want one that names no mailbox", w.mail)
	}
	w.page(one)
	w.after(5 * time.Second)
	w.sees("mail after=map[] reach=0; mail after=map[ses_a:1] reach=5", "copy 1")
}

func TestInbox_RD11_TheAnswerToAReadThatARecoveryGaveUpIsNotHeardAtAll(t *testing.T) {
	t.Parallel()
	page := func(through uint64, waitMs uint64) native.SessionCallAnswer[native.SessionMailPage] {
		p := pageOf(through)
		p.RetryAfterMs = waitMs
		return native.SessionCallAnswer[native.SessionMailPage]{Result: &p}
	}
	refusal := func(code string, waitMs uint64) native.SessionCallAnswer[native.SessionMailPage] {
		return native.SessionCallAnswer[native.SessionMailPage]{Refusal: &native.SessionCallRefusal{Code: code, MailboxID: storeTwo, RetryAfterMs: waitMs}}
	}
	for name, old := range map[string]native.SessionCallAnswer[native.SessionMailPage]{
		"a page with a wait of a minute": page(3, 60_000),
		"a page with a lower place":      page(1, 0),
		"another mailbox":                refusal(native.SessionCallRefusalOtherMailbox, 0),
		"unavailable for a minute":       refusal(native.SessionCallRefusalUnavailable, 60_000),
	} {
		for _, isFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, before the new page %t", name, isFirst), func(t *testing.T) {
				t.Parallel()
				w := newInboxCase(t, 16)
				w.page(pageOf(3))
				w.confirms()
				w.reconnect()
				older := w.b.read.number
				w.b.shuts()
				w.pump()
				w.opens()
				if w.b.read.number == older || w.b.read.number == 0 {
					t.Fatal("no second read goes at once after the recovery")
				}
				if !isFirst {
					w.page(pageOf(4, 4))
				}
				before := boxState(w.b)
				if _, err := w.b.paged(older, &old, w.now); err != nil {
					t.Fatal(err)
				}
				if after := boxState(w.b); after != before {
					t.Fatalf("the answer to the read that was given up makes of\n%s\nthis:\n%s", before, after)
				}
				if isFirst {
					w.page(pageOf(4, 4))
				}
				w.hears("copy 4")
			})
		}
	}
}

func TestInbox_HB5_ANamedWaitHoldsTheFirstReadAlsoDuringAPauseAfterAnotherMailbox(t *testing.T) {
	t.Parallel()
	const day, twoDays = 24 * time.Hour, 48 * 3_600_000
	w, _ := inPauseAfterOtherMailbox(t)
	w.reconnect()
	w.isRefused(native.SessionCallRefusalUnavailable, twoDays)
	w.calls = nil
	w.reconnect()
	w.after(day - time.Nanosecond)
	w.sees("", "copy 1")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=5", "copy 1")
}

func TestInbox_LO13_AnOwedListGoesBeforeTheFirstReadAlsoDuringAPauseAfterAnotherMailbox(t *testing.T) {
	t.Parallel()
	w, _ := inPauseAfterOtherMailbox(t)
	w.b.listDue = true
	w.reconnect()
	w.sees("", "copy 1")
	w.b.listDue = false
	w.pump()
	w.sees("mail after=map[] reach=0", "copy 1")
}

func TestInbox_RD5_ALaterNotNowMovesNoReadThatIsDueAlready(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(2, 1, 2)
	w.page(p)
	w.reconnect()
	p.RetryAfterMs = 8000
	w.page(p)
	w.says(1, boxNotNow)
	w.after(5 * time.Second)
	w.says(2, boxNotNow)
	w.calls = nil
	w.after(3*time.Second - time.Nanosecond)
	w.sees("", "copy 1; copy 2")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
}

func TestInbox_NF6_AMessageWhoseModeIsRefusedHoldsTheNextOneForNoStep(t *testing.T) {
	t.Parallel()
	isNarrow := false
	w := newInboxCase(t, 16)
	w.b.limits.judge = func(c native.SessionMailCopy) *mailFault {
		if isNarrow && c.MessageID == nameOf(2) {
			return &mailFault{silent: true, isMode: true}
		}
		return nil
	}
	w.page(pageOf(0))
	for seq := uint64(1); seq <= 3; seq++ {
		w.b.live(liveCopy{seenCopy: seenCopy{spotOf(seq), nameOf(seq)}, store: storeOne, before: seq - 1, list: w.b.first}, copyOf(seq), w.now)
	}
	first := w.b.next(w.now).gives
	if len(first) != 1 || first[0].key != nameOf(1) {
		t.Fatalf("the host is given %+v, want message 1", first)
	}
	isNarrow = true
	w.b.gave(first[0].key, first[0].given, false, w.now)
	if gives := w.b.next(w.now).gives; len(gives) != 1 || gives[0].key != nameOf(3) {
		t.Fatalf("the step after message 1 gives the host %+v, want message 3", gives)
	}
}

func TestInbox_NF6_WhatAnEarlierProgramHasFinishedIsConfirmedAlsoIfTheHostNoLongerTakesItsMode(t *testing.T) {
	t.Parallel()
	for _, isPutOffFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("the record cannot be read at first %t", isPutOffFirst), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.b.limits.judge = mailJudge(me, []string{"steer"})
			c := judgeCopy(1)
			c.Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
			p := pageOf(1)
			p.Copies = []native.SessionMailCopy{c}
			w.page(p)
			heard := "copy 1"
			if isPutOffFirst {
				w.says(1, boxNotNow)
				w.after(putOffPause)
				heard = "copy 1; copy 1"
			}
			w.hears(heard)
			if !w.b.items[0].recordOnly {
				t.Fatal("the message does not say that only the host's record can take it")
			}
			w.says(1, boxHandled)
			w.receiptsAt(spotOf(1))
			if len(w.refusals) != 0 {
				t.Fatalf("the refusals are %+v, want none of a message that the host knows as finished", w.refusals)
			}
		})
	}
}

func TestInbox_RC15_ALateNumberOfAnOpenMessageHoldsAlsoBelowTheAnsweredPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	g := caseGap(1)
	w.page(pageOf(4))
	w.confirms()
	w.livesAs(4, 5, nameOf(3), storeOne)
	w.livesAs(2, 3, nameOf(3), storeOne)
	w.beats(boxBeat{store: storeOne, newest: 5, gaps: true, receipts: w.b.receipts})
	w.pump()
	p := pageOf(5)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.saysKey(gapKey(g.GapID), boxHandled)
	w.receiptNames(nil, g)
	w.confirms()
	w.saysKey(nameOf(3), boxHandled)
	w.receiptsAt(spotOf(5))
	w.hears("copy 3; " + gapKey(g.GapID))
}

func TestInbox_RD14_ALateNumberHoldsTheConfirmedPlaceUntilAPageHasGoneOverIt(t *testing.T) {
	t.Parallel()
	g := caseGap(1)
	withGap := func(p native.SessionMailPage) native.SessionMailPage {
		p.Gaps = pageGaps(g)
		return p
	}
	hasEight := func(w *inboxCase) {
		w.live(7, 8)
		w.says(8, boxHandled)
	}
	reads := func(w *inboxCase) {
		w.beats(boxBeat{store: storeOne, newest: 9})
		w.pump()
	}
	for name, run := range map[string]struct {
		brings func(w *inboxCase)
		page   native.SessionMailPage
	}{
		"a receipt's answer names a lower place": {func(w *inboxCase) {
			hasEight(w)
			w.live(5, 6)
			w.receiptStandsAt(spot{LogID: logOne})
		}, pageOf(9, 6)},
		"a receipt's answer names a lower place, and an older page came before": {func(w *inboxCase) {
			hasEight(w)
			reads(w)
			w.live(5, 6)
			w.page(pageOf(9))
			w.receiptStandsAt(spot{LogID: logOne})
		}, pageOf(9, 6)},
		"a page that is dropped shows a lower place": {func(w *inboxCase) {
			hasEight(w)
			w.confirms()
			w.live(5, 6)
			w.opens()
			low := pageOf(5)
			low.More = true
			w.getsDropped(low)
		}, pageOf(9, 6)},
		"a heartbeat tells of a gap": {func(w *inboxCase) {
			hasEight(w)
			w.confirms()
			w.live(5, 6)
			w.beats(boxBeat{store: storeOne, newest: 8, gaps: true, receipts: w.b.receipts})
			w.pump()
		}, withGap(pageOf(9, 6))},
		"a page that went out before brings a gap": {func(w *inboxCase) {
			hasEight(w)
			w.confirms()
			reads(w)
			w.live(5, 6)
			w.page(withGap(pageOf(9)))
		}, withGap(pageOf(9, 6))},
		"a list answer has brought a gap": {func(w *inboxCase) {
			hasEight(w)
			w.confirms()
			w.live(5, 6)
			w.b.answerGapIsSaved(idsOf(g)[0])
			w.pump()
			w.receiptNames(nil, g)
		}, pageOf(9, 6)},
		"the host has the gap when the late number comes": {func(w *inboxCase) {
			hasEight(w)
			w.confirms()
			reads(w)
			w.page(withGap(pageOf(9)))
			w.confirms()
			w.live(5, 6)
			w.saysKey(gapKey(g.GapID), boxHandled)
			w.receiptNames(nil, g)
		}, pageOf(9, 6)},
		"the next message is handled before any word on a gap": {func(w *inboxCase) {
			w.live(5, 6)
			w.live(7, 8)
		}, pageOf(9, 6, 8)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(7))
			w.confirms()
			run.brings(w)
			w.namesNoPlaceFrom(6)
			if w.mail == nil || len(w.mail.After) != 0 {
				t.Fatalf("the calls are %q with 6 unread, want a read from the start", w.calls)
			}
			w.page(run.page)
			if len(run.page.Copies) > 1 {
				w.says(8, boxHandled)
			}
			if len(run.page.Gaps) > 0 {
				w.saysKey(gapKey(g.GapID), boxHandled)
			}
			w.namesNoPlaceFrom(6)
			if w.receipt != nil {
				w.receiptStandsAt(spot{LogID: logOne})
			}
			w.says(6, boxHandled)
			w.after(5 * time.Second)
			w.receiptsAt(spotOf(9))
		})
	}
}

func TestInbox_RD14_AForgottenMessageThatComesLiveOnceMoreCostsOneRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(7, 5))
	w.says(5, boxHandled)
	w.confirms()
	w.calls = nil
	w.live(4, 5)
	w.sees("mail after=map[] reach=7", "copy 5")
	w.page(pageOf(7))
	w.after(time.Hour)
	w.sees("mail after=map[] reach=7", "copy 5")
}

func TestInbox_RD5_ALaterNotNowMovesNoReadThatIsDueBeforeTheFirstPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.reconnect()
	w.isRefused(native.SessionCallRefusalUnavailable, 8000)
	w.says(1, boxNotNow)
	w.after(5 * time.Second)
	w.says(2, boxNotNow)
	w.calls = nil
	w.after(3*time.Second - time.Nanosecond)
	w.sees("", "copy 1; copy 2")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
}

func TestInbox_RD3_ANotNowGivesUpNoReadAfterARecovery(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	g := caseGap(1)
	p := pageOf(2, 1, 2)
	w.page(p)
	w.opens()
	w.calls = nil
	w.after(time.Second)
	w.says(1, boxNotNow)
	p.Gaps = pageGaps(g)
	w.page(p)
	w.hears("copy 1; copy 2; " + gapKey(g.GapID))
	w.after(5*time.Second - time.Nanosecond)
	w.sees("", "copy 1; copy 2; "+gapKey(g.GapID))
	w.after(time.Nanosecond)
	w.sees("", "copy 1; copy 2; "+gapKey(g.GapID))
	w.says(2, boxHandled)
	w.hears("copy 1; copy 2; " + gapKey(g.GapID) + "; copy 1")
}

func TestInbox_RD5_ANotNowAfterTheReadHasGoneWaitsItsOwnFiveSeconds(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(2, 1, 2)
	w.page(p)
	w.reconnect()
	w.page(p)
	w.says(1, boxNotNow)
	w.after(5 * time.Second)
	w.says(2, boxNotNow)
	w.calls = nil
	w.page(p)
	w.after(5*time.Second - time.Nanosecond)
	w.sees("", "copy 1; copy 2")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
}

func TestInbox_RD3_TheReadAfterARecoveryWaitsForNoPauseAfterAnotherMailbox(t *testing.T) {
	t.Parallel()
	w, one := inPauseAfterOtherMailbox(t)
	w.opens()
	w.sees("mail after=map[] reach=0", "copy 1")
	if w.mail == nil || w.mail.MailboxID != "" {
		t.Fatalf("the read after the recovery is %+v within the pause, want one that names no mailbox", w.mail)
	}
	w.page(one)
	w.after(5 * time.Second)
	w.sees("mail after=map[] reach=0; mail after=map[ses_a:1] reach=5", "copy 1")
}

func TestInbox_RD3_ANotNowDoesNotHoldTheReadAfterARecovery(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.reconnect()
	p := pageOf(2, 1, 2)
	p.RetryAfterMs = 8000
	w.page(p)
	w.opens()
	w.says(1, boxNotNow)
	w.calls = nil
	w.after(8*time.Second - time.Nanosecond)
	w.sees("", "copy 1; copy 2")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
}

func TestInbox_RC4_OfTwoMessagesWithOneNumberTheNewerOneGivesThePlace(t *testing.T) {
	t.Parallel()
	for _, isConfirmed := range []bool{false, true} {
		for range 16 {
			w := newInboxCase(t, 16)
			w.page(pageWith(storeOne, 41, numbered(41, "the first")))
			w.saysKey("the first", boxHandled)
			if isConfirmed {
				w.confirms()
			}
			w.reconnect()
			p := pageWith(storeOne, 42, numbered(41, "the second"), numbered(42, "open"))
			p.Copies[0].LogSeq = 4110
			w.page(p)
			if w.receipt != nil {
				w.confirms()
			}
			w.saysKey("the second", boxHandled)
			want := spotOf(41)
			want.LogSeq = 4110
			if at := w.b.placeBelow(42); at != want {
				t.Fatalf("the place below 42 is %+v, want the one of the second message %+v", at, want)
			}
			if !isConfirmed {
				w.receiptsAt(want)
				w.confirms()
			}
			w.b.forgets(map[*messages]uint64{w.b.messages: 41}, true, w.b.isHeld)
			if at := w.b.placeBelow(42); at != want {
				t.Fatalf("the remembered place below 42 is %+v, want the one of the second message %+v", at, want)
			}
		}
	}
}

func TestInbox_RD5_AHostThatSaysNotNowForEverGetsTheMessageEveryFiveSeconds(t *testing.T) {
	t.Parallel()
	for _, isOld := range []bool{false, true} {
		t.Run(fmt.Sprintf("from before the connection %t", isOld), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.b.limits.judge = mailJudge(me, []string{"steer"})
			c := judgeCopy(1)
			c.Body = judgeWithPayload(`{"delivery":{"mode":"btw"}}`)
			p := pageOf(1)
			p.Copies = []native.SessionMailCopy{c}
			w.page(p)
			if isOld {
				w.reconnect()
				w.page(p)
			}
			for round := 1; round <= 120; round++ {
				w.calls = nil
				w.says(1, boxNotNow)
				w.after(putOffPause - time.Nanosecond)
				if len(w.heard) != round || len(w.calls) != 0 {
					t.Fatalf("in round %d the host has heard it %d times and %q went before the five seconds were over", round, len(w.heard), w.calls)
				}
				w.after(time.Nanosecond)
				if w.mail != nil {
					w.page(p)
				}
				if len(w.heard) != round+1 || len(w.calls) > 1 || len(w.refusals) != 0 {
					t.Fatalf("after round %d the host has heard it %d times, %q went and the refusals are %+v, want it once more", round, len(w.heard), w.calls, w.refusals)
				}
			}
		})
	}
}

func TestInbox_LV11_TheEntryOfAGapHoldsItsNumberUntilAPageHasGoneOverIt(t *testing.T) {
	t.Parallel()
	for _, store := range []string{storeOne, storeTwo} {
		t.Run(store, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1))
			w.b.live(liveCopy{seenCopy: seenCopy{spot: spotOf(2)}, store: store, isGap: true}, native.SessionMailCopy{}, w.now)
			w.pump()
			if len(w.b.known) != 1 {
				t.Fatalf("the library keeps %d numbers after the entry of a gap, want that one", len(w.b.known))
			}
			p := pageOf(2)
			p.MailboxID, p.Gaps = store, pageGaps(caseGap(1))
			w.pageElsewhere(p)
			if seq := w.b.numberOf(withoutID); seq != 0 {
				t.Fatalf("the number %d is held, and a page has gone over it", seq)
			}
		})
	}
}

func TestInbox_LV12_AConfirmedPlaceSaysNothingOfTheNextMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(3))
	w.confirms()
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 3))
	w.receiptsAt(spotOf(3))
	if w.receipt.MailboxID != storeTwo {
		t.Fatalf("the receipt %+v goes, want one for the new mailbox", w.receipt)
	}
}

func TestInbox_RD14_ADroppedPageOfAnotherMailboxTakesNoPlaceBack(t *testing.T) {
	t.Parallel()
	w, _ := inPauseAfterOtherMailbox(t)
	w.says(1, boxHandled)
	w.confirms()
	w.opens()
	if w.mail == nil || w.mail.MailboxID != "" {
		t.Fatalf("the read is %+v, want one that names no mailbox", w.mail)
	}
	w.getsDropped(pageWith(storeTwo, 0))
	if w.receipt != nil {
		t.Fatalf("the receipt %+v goes, though no page of this mailbox has shown a lower place", w.receipt)
	}
}

func TestInbox_RD3_TheReadAfterARecoveryWaitsForNoNotNowFromBefore(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(2, 1, 2)
	w.page(p)
	w.reconnect()
	w.page(p)
	w.says(1, boxNotNow)
	w.calls = nil
	w.after(time.Second)
	w.opens()
	w.sees("mail after=map[] reach=2", "copy 1; copy 2")
}

func TestInbox_LV12_ANotNowDoesNotHoldTheRepeatOfTheReadForAnotherMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(1, 1)
	w.page(p)
	w.reconnect()
	w.page(p)
	w.livesAs(6, 7, "another", storeTwo)
	if w.mail == nil {
		t.Fatal("no read goes for the other mailbox")
	}
	w.after(3 * time.Second)
	w.says(1, boxNotNow)
	w.calls = nil
	w.after(2*time.Second - time.Nanosecond)
	if len(w.calls) != 0 {
		t.Fatalf("%q goes before the pause of the read without an answer is over", w.calls)
	}
	w.after(time.Nanosecond)
	if len(w.calls) != 1 {
		t.Fatalf("the calls are %q five seconds after the read without an answer, want it once more", w.calls)
	}
}

func TestInbox_HB12_AHigherAnswerForgetsNoMessageAboveTheOwnPlace(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		first    uint64
		answered uint64
	}{
		"the answer lies beyond the reading": {41, 50},
		"no own place is known":              {1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			p := pageOf(run.first+1, run.first, run.first+1)
			w.page(p)
			w.says(run.first+1, boxHandled)
			w.receiptStandsAt(spotOf(run.answered))
			w.reconnect()
			w.page(p)
			w.hears(nameOf(run.first) + "; " + nameOf(run.first+1))
		})
	}
}

func TestInbox_RD5_ANotNowMovesNoFirstReadThatOnlyWaitsForTheService(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.pump()
	w.isRefused(native.SessionCallRefusalUnavailable, 4000)
	w.after(time.Second)
	w.reconnect()
	w.says(1, boxNotNow)
	w.calls = nil
	w.after(3*time.Second - time.Nanosecond)
	w.sees("", "copy 1")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=1", "copy 1")
}

func TestInbox_LV12_ANotNowMovesNoReadThatAChangeOfTheMailboxOwes(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.pump()
	if w.mail == nil {
		t.Fatal("no read goes for the gap")
	}
	w.beats(boxBeat{store: storeTwo})
	w.beats(boxBeat{store: storeOne, newest: 1})
	w.after(time.Second)
	w.says(1, boxNotNow)
	w.calls = nil
	w.after(4*time.Second - time.Nanosecond)
	w.sees("", "copy 1")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=1", "copy 1")
}

func TestInbox_RD11_ANotNowBringsNoSecondReadBesideOneThatIsOut(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2))
	w.live(2, 3)
	w.beats(boxBeat{store: storeOne, newest: 3, gaps: true, receipts: w.b.receipts})
	w.pump()
	if w.mail == nil {
		t.Fatal("no read goes for the gap")
	}
	w.live(0, 1)
	w.calls = nil
	w.says(3, boxNotNow)
	w.after(5*time.Second - time.Nanosecond)
	w.sees("", "copy 3")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=3", "copy 3")
}

func TestInbox_RD5_TheReadOfANotNowComesBeforeALaterRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.b.known[nameOf(1)].end = endHandled
	w.b.receipt = boxCall{at: w.now, tries: 2}
	if !w.b.next(w.now).unsafe {
		t.Fatal("the check before the receipt passes")
	}
	w.b.known[nameOf(1)].end = endNone
	w.says(1, boxNotNow)
	w.calls = nil
	w.after(5*time.Second - time.Nanosecond)
	w.sees("", "copy 1")
	w.after(time.Nanosecond)
	w.sees("mail after=map[] reach=1", "copy 1")
}

func TestInbox_RD5_TheFirstReadOfAConnectionWaitsForNoEarlierNotNow(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(1, 1)
	w.page(p)
	w.reconnect()
	w.page(p)
	w.says(1, boxNotNow)
	w.after(time.Second)
	w.calls = nil
	w.reconnect()
	w.sees("mail after=map[] reach=1", "copy 1")
}

func (w *inboxCase) refuses(want ...uint64) {
	w.t.Helper()
	var got []uint64
	for _, r := range w.refusals {
		got = append(got, r.Seq)
	}
	if !slices.Equal(got, want) {
		w.t.Fatalf("the numbers refused are %v, want %v", got, want)
	}
}

func TestInbox_HB5_ALateAnswerToTheRefusalInAnotherMailboxShortensNoNamedWait(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	first := w.b.refusals["X"].number
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 1, numbered(1, "X")))
	w.b.refusalAnswered("X", w.b.refusals["X"].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalUnavailable, RetryAfterMs: 60_000,
	}}, w.now)
	w.b.refusalAnswered("X", first, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
	w.refusals = nil
	w.pump()
	w.after(time.Minute - time.Nanosecond)
	w.refuses()
	w.after(time.Nanosecond)
	w.refuses(1)
}

func TestInbox_LV12_ARefusalThatWasAnsweredWaitsForNoAnswer(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.after(5 * time.Second)
	w.refuses(1, 1)
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.pump()
	p := pageOf(1)
	p.RetryAfterMs = 60_000
	w.page(p)
	w.refusals = nil
	w.refusalHears("X", w.b.refusals["X"].number, native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{
		Code: native.SessionCallRefusalOtherMailbox, MailboxID: storeTwo,
	}})
	w.after(5*time.Second - time.Nanosecond)
	w.refuses()
	w.after(time.Nanosecond)
	w.refuses(1)
}

func TestInbox_NF7_NoRefusalStarvesWhileTheMailboxesAnswerInTurn(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	present, other := storeOne, storeTwo
	page := func() { w.page(pageWith(present, 2, numbered(1, "a"), numbered(2, "b"))) }
	page()
	w.saysKey("a", boxNever)
	w.saysKey("b", boxNever)
	went := map[uint64]int{}
	for end := w.now.Add(10 * time.Minute); w.now.Before(end); {
		sent := w.refusals
		w.refusals = nil
		for _, r := range sent {
			went[r.Seq]++
		}
		switch {
		case len(sent) > 0:
			w.after(time.Second)
			id := map[uint64]string{1: "a", 2: "b"}[sent[0].Seq]
			if w.b.refusals[id].number == 0 {
				continue
			}
			present, other = other, present
			w.b.refusalAnswered(id, w.b.refusals[id].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{
				Code: native.SessionCallRefusalOtherMailbox, MailboxID: present,
			}}, w.now)
			w.pump()
		case w.mail != nil:
			page()
		default:
			w.after(time.Second)
		}
	}
	if went[1] < 5 || went[2] < 5 {
		t.Fatalf("in ten minutes the two refusals go %d and %d times", went[1], went[2])
	}
}

func TestInbox_LV12_APageThatBringsNothingEndsNoReadForAnotherMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageOf(1, 1))
	w.livesAs(6, 7, "another", storeTwo)
	if w.mail == nil {
		t.Fatal("no read goes for the other mailbox")
	}
	w.live(2, 3)
	w.after(5 * time.Second)
	w.page(pageOf(1))
	w.calls = nil
	w.after(time.Minute)
	if len(w.calls) == 0 {
		t.Fatal("no read goes for the other mailbox after a page that ended below what was heard of")
	}
}

func TestInbox_RD5_APageGivesNothingAtOrBelowWhereItsReadBegan(t *testing.T) {
	t.Parallel()
	gap := caseGap(1)
	for name, run := range map[string]struct {
		page  native.SessionMailPage
		gaps  []native.SessionMailPageGap
		hears string
		isDue bool
	}{
		"a page below the reach":             {pageOf(1, 1), nil, "copy 1", true},
		"a page below the reach, with a gap": {pageOf(1, 1), pageGaps(gap), "copy 1; " + gapKey(gap.GapID), true},
		"a page with new messages":           {pageOf(3, 1, 2, 3), nil, "copy 1; copy 2; copy 3", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.says(1, boxHandled)
			w.confirms()
			w.live(2, 3)
			run.page.Gaps = run.gaps
			w.calls = nil
			w.page(run.page)
			w.hears(run.hears)
			w.after(5*time.Second - time.Nanosecond)
			w.sees("", run.hears)
			w.after(time.Nanosecond)
			if run.isDue {
				w.sees("mail after=map[ses_a:1] reach=3", run.hears)
			} else {
				w.sees("", run.hears)
			}
		})
	}
}

func TestInbox_LV12_AReceiptsAnswerOfAnotherMailboxConfirmsNothing(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(1, 1)
	w.page(p)
	w.says(1, boxHandled)
	other := native.SessionPlaces{MailboxID: storeTwo, LogID: logOne, Places: map[string]native.SessionPlace{me: spotOf(1)}}
	for _, pause := range []time.Duration{5, 10, 20} {
		w.calls = nil
		w.b.receipted(w.b.receipt.number, &native.SessionCallAnswer[native.SessionPlaces]{Result: &other}, w.now)
		w.after(pause*time.Second - time.Nanosecond)
		w.sees("", "copy 1")
		w.after(time.Nanosecond)
		w.sees("receipt 1 gaps=0", "copy 1")
	}
	w.reconnect()
	w.page(p)
	w.hears("copy 1")
}

func TestInbox_LV12_AForeignAnswerToAReceiptOfTheMailboxBeforeHoldsNoOther(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]native.SessionCallAnswer[native.SessionPlaces]{
		"the place in another mailbox": {Result: &native.SessionPlaces{
			MailboxID: storeTwo, LogID: logOne, Places: map[string]native.SessionPlace{me: spotOf(1)},
		}},
		"its own mailbox as another one": sentToOne[native.SessionPlaces](),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.says(1, boxHandled)
			number := w.b.receipt.number
			w.beats(boxBeat{store: storeTwo})
			w.pump()
			w.page(pageWith(storeTwo, 1, numbered(1, nameOf(1))))
			w.calls = nil
			w.b.receipted(number, &answer, w.now)
			w.pump()
			w.sees("receipt 1 gaps=0", "copy 1")
		})
	}
}

func TestInbox_GP1_AGapComesAlsoAfterAHeartbeatThatNamedTooHighANumber(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.confirms()
	w.beats(boxBeat{store: storeOne, newest: 10, receipts: w.b.receipts})
	w.pump()
	w.page(pageOf(1))
	w.after(time.Hour)
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.pump()
	gap := caseGap(1)
	p := pageOf(1)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.hears("copy 1; " + gapKey(gap.GapID))
}

func TestInbox_RD5_APageGivesWhatLiesBelowALiveCopyThatCameDuringTheRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.confirms()
	w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
	w.pump()
	w.live(1, 3)
	w.hears("copy 1; copy 3")
	w.page(pageOf(3, 2, 3))
	w.hears("copy 1; copy 3; copy 2")
}

func TestInbox_LV12_ARefusalThatHearsOfItsOwnMailboxKeepsItsPause(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(2, 1, 2))
	w.says(1, boxNever)
	w.says(2, boxNever)
	hearsOfItself := func() {
		w.refusalHears(nameOf(1), w.b.refusals[nameOf(1)].number, sentToOne[native.SessionRefuseResult]())
	}
	hearsOfItself()
	w.refusals = nil
	w.refusalHears(nameOf(2), w.b.refusals[nameOf(2)].number, native.SessionCallAnswer[native.SessionRefuseResult]{
		Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused},
	})
	for _, pause := range []time.Duration{5, 10, 20, 30, 30} {
		w.after(pause*time.Second - time.Nanosecond)
		w.refuses()
		w.after(time.Nanosecond)
		w.refuses(1)
		w.refusals = nil
		hearsOfItself()
	}
}

func TestInbox_GP1_AReceiptWithoutAGapEndsNoReadForOne(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageOf(2, 1, 2))
	w.beats(boxBeat{store: storeOne, newest: 2, gaps: true, receipts: w.b.receipts})
	w.says(1, boxHandled)
	w.confirms()
	w.calls = nil
	w.says(2, boxHandled)
	w.sees("mail after=map[ses_a:2] reach=0; receipt 2 gaps=0", "copy 1; copy 2")
}

func TestInbox_LV12_ACallThatIsSentToItsOwnMailboxHoldsNoOther(t *testing.T) {
	t.Parallel()
	t.Run("a receipt goes again at once on a new connection", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.says(1, boxHandled)
		answer := sentToOne[native.SessionPlaces]()
		w.b.receipted(w.b.receipt.number, &answer, w.now)
		w.reconnect()
		w.calls = nil
		w.page(pageOf(1))
		w.sees("receipt 1 gaps=0", "copy 1")
	})
	t.Run("the refusal of another message goes at once", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(2, 1, 2))
		w.says(1, boxNever)
		w.refusalHears(nameOf(1), w.b.refusals[nameOf(1)].number, sentToOne[native.SessionRefuseResult]())
		w.says(2, boxNever)
		w.refuses(1, 2)
	})
	t.Run("the read of a new connection names its number", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.says(1, boxHandled)
		w.confirms()
		w.beats(boxBeat{store: storeOne, newest: 1, gaps: true, receipts: w.b.receipts})
		w.pump()
		answer := sentToOne[native.SessionMailPage]()
		if _, err := w.b.paged(w.b.read.number, &answer, w.now); err != nil {
			t.Fatal(err)
		}
		w.calls = nil
		w.reconnect()
		w.sees("mail after=map[] reach=1", "copy 1")
	})
}

func TestInbox_RD14_ALiveCopyWithoutAReadableIdHoldsThePlaceByItsNumber(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(7, 7))
	w.says(7, boxHandled)
	w.confirms()
	w.live(7, 8)
	w.calls = nil
	w.getsDamaged(6, storeOne)
	w.sees("mail after=map[] reach=8", "copy 7; copy 8")
	w.says(8, boxHandled)
	w.namesNoPlaceFrom(6)
	w.page(pageOf(8, 6))
	w.hears("copy 7; copy 8; copy 6")
	w.namesNoPlaceFrom(6)
	w.confirms()
	w.says(6, boxHandled)
	w.receiptsAt(spotOf(8))
}

func TestInbox_RD14_ARefusalUnderTheNumberOfADamagedCopyWaitsForAPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.getsDamaged(1, storeOne)
	w.livesAs(0, 1, "X", storeOne)
	w.saysKey("X", boxNever)
	if len(w.refusals) != 0 {
		t.Fatalf("%+v goes, and the damaged copy can be another message under this number", w.refusals)
	}
	for n := 0; w.mail != nil && n < 3; n++ {
		w.page(pageWith(storeOne, 1, numbered(1, "X")))
	}
	if len(w.refusals) != 1 || w.refusals[0].Seq != 1 {
		t.Fatalf("after the page that shows X under 1 the refusals %+v go, want the one for 1", w.refusals)
	}
}

func TestInbox_RD14_APageEndsTheHoldOfANumberWithoutAnId(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		isOut bool
		page  native.SessionMailPage
		hears string
	}{
		"a later read goes over it":                 {false, pageOf(7), "copy 7"},
		"the page of the read that is out shows it": {true, pageOf(7, 6), "copy 7; copy 6"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(7, 7))
			w.says(7, boxHandled)
			w.confirms()
			if run.isOut {
				w.reconnect()
			}
			w.getsDamaged(6, storeOne)
			w.calls = nil
			w.page(run.page)
			w.hears(run.hears)
			if run.isOut {
				w.says(6, boxHandled)
				w.page(pageOf(7))
				w.confirms()
				w.calls = nil
			}
			w.after(time.Minute)
			if w.b.answered() != 7 || slices.ContainsFunc(w.calls, func(c string) bool { return strings.HasPrefix(c, "mail ") }) {
				t.Fatalf("the place that both know is %d and %q goes, want 7 and no further read", w.b.answered(), w.calls)
			}
			if len(w.b.known) != 0 {
				t.Fatalf("the library still keeps %v, and all is confirmed", w.b.known)
			}
		})
	}
}

func TestInbox_HB11_ADroppedLateCopyIsMissingUntilAPageHasGoneOverIt(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(w *inboxCase){
		"with its id":           func(w *inboxCase) { w.live(1, 2) },
		"without a readable id": func(w *inboxCase) { w.getsDamaged(2, storeOne) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(3, 1, 3))
			w.says(1, boxHandled)
			w.says(3, boxHandled)
			w.confirms()
			isMissingSince := func(want time.Time) {
				t.Helper()
				w.beats(boxBeat{store: storeOne, newest: 3, confirms: true, receipts: w.b.receipts})
				if want.IsZero() {
					want = w.b.beatAt
				}
				if got := w.b.nothingMissing; !got.Equal(want) {
					t.Fatalf("nothing was missing at %v, want %v", got, want)
				}
			}
			isMissingSince(time.Time{})
			before := w.b.nothingMissing
			w.after(time.Second)
			comes(w)
			isMissingSince(before)
			w.after(time.Second)
			isMissingSince(before)
			w.page(pageOf(3, 2))
			isMissingSince(time.Time{})
		})
	}
}

func TestInbox_RD14_ANumberWithoutAnIdIsForgottenByItself(t *testing.T) {
	t.Parallel()
	m := newMessages()
	m.enters(storeOne)
	m.isTold(withoutID, storeOne, spot{Seq: 7}, 1)
	m.enters(storeTwo)
	for _, seq := range []uint64{3, 4, 9} {
		m.isTold(withoutID, storeTwo, spot{Seq: seq}, 2)
	}
	m.forgets(map[*messages]uint64{m: 5}, true, func(string) bool { return false })
	var kept []string
	for _, c := range m.known[withoutID].copies {
		kept = append(kept, fmt.Sprint(c.store, ":", c.Seq))
	}
	if want := []string{storeOne + ":7", storeTwo + ":9"}; !slices.Equal(kept, want) {
		t.Fatalf("the numbers without an id that are kept are %q, want %q", kept, want)
	}
}

func TestInbox_RD14_ANumberWithoutAnIdHoldsInItsOwnMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.reconnect()
	w.getsDamaged(2, storeTwo)
	w.page(pageWith(storeTwo, 3, numbered(3, "three")))
	w.page(pageWith(storeTwo, 3, numbered(2, "two"), numbered(3, "three")))
	w.hears("three; two")
}

func TestInbox_HB4_AfterABreakACallGoesAtOnceAndItsPausesBeginAtFiveSeconds(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		call, heard string
		word        boxWord
	}{
		"a read":    {call: "mail after=map[] reach=0"},
		"a receipt": {"receipt 1 gaps=0", "copy 1", boxHandled},
		"a refusal": {"refuse 1 host_refused", "copy 1", boxNever},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			if run.heard != "" {
				w.page(pageOf(1, 1))
				w.says(1, run.word)
			}
			goesAfter := func(pauses ...time.Duration) {
				t.Helper()
				for _, pause := range pauses {
					w.calls = nil
					w.after(pause*time.Second - time.Nanosecond)
					w.sees("", run.heard)
					w.after(time.Nanosecond)
					w.sees(run.call, run.heard)
				}
			}
			goesAfter(5, 10, 20)
			w.calls = nil
			w.reconnect()
			if run.heard != "" {
				w.calls = nil
				w.page(pageOf(1, 1))
			}
			w.sees(run.call, run.heard)
			goesAfter(5, 10, 20, 30, 30)
		})
	}
}

func TestInbox_LO1_ANumberFromADroppedPageCountsForARefusalOnlyIfThePageAfterItShowsIt(t *testing.T) {
	t.Parallel()
	for _, isShown := range []bool{true, false} {
		t.Run(fmt.Sprint(isShown), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.says(1, boxNever)
			w.beats(boxBeat{store: storeTwo})
			w.pump()
			w.refusals = nil
			w.getsDropped(pageWith(storeTwo, 3, numbered(3, nameOf(1))))
			p := pageWith(storeTwo, 4, numbered(3, nameOf(1)), numbered(4, nameOf(4)))
			if !isShown {
				p.Copies = p.Copies[1:]
			}
			w.page(p)
			w.says(4, boxHandled)
			if isShown {
				w.namesNoPlaceFrom(3)
				w.refuses(3)
				w.endsRefusal(1)
				if w.receipt != nil && w.b.receipt.number != 0 {
					w.confirms()
				}
			} else {
				w.refuses()
			}
			if w.receipt == nil || w.receipt.Places[me].Seq != 4 {
				t.Fatalf("the receipt is %+v, want one that names 4", w.receipt)
			}
			w.hears("copy 1; copy 4")
		})
	}
}

func TestInbox_LO1_NoRefusalGoesUnderANumberThatAnotherMessageHasNow(t *testing.T) {
	t.Parallel()
	both := pageWith(storeOne, 2, numbered(1, "Y"), numbered(2, "X"))
	t.Run("a page shows it", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 1)
		w.page(pageOf(1))
		w.confirms()
		w.livesAs(1, 2, "X", storeOne)
		w.livesAs(0, 1, "X", storeOne)
		w.reconnect()
		w.page(both)
		w.b.shuts()
		w.saysKey("X", boxNever)
		w.refuses(2)
	})
	for name, shown := range map[string]struct {
		page native.SessionMailPage
		want uint64
	}{
		"a late copy tells of it, and it is so":     {both, 2},
		"a late copy tells of it, and it is not so": {pageWith(storeOne, 2, numbered(1, "X"), numbered(2, "Y")), 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageWith(storeOne, 1, numbered(1, "X")))
			w.livesAs(0, 1, "Y", storeOne)
			w.saysKey("X", boxNever)
			w.refuses()
			w.page(shown.page)
			w.refuses(shown.want)
			w.hears("X; Y")
		})
	}
	t.Run("a late copy tells of a finished one, and it is not so", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		p := pageWith(storeOne, 2, numbered(1, "X"), numbered(2, "Y"))
		w.page(p)
		w.saysKey("Y", boxHandled)
		w.livesAs(0, 1, "Y", storeOne)
		w.saysKey("X", boxNever)
		w.refuses()
		w.reconnect()
		w.page(p)
		w.refuses(1)
	})
}

func TestInbox_LO1_NoRefusalGoesUnderANumberThatTheReadingHasNotReached(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.refuses(1)
	w.reconnect()
	w.refusals = nil
	w.page(pageOf(0))
	w.refuses()
	w.livesAs(0, 1, "Y", storeOne)
	w.after(5 * time.Second)
	w.page(pageWith(storeOne, 1, numbered(1, "Y")))
	w.refuses()
	w.hears("X; Y")
}

func TestInbox_LO1_AMessageOfAnotherMailboxPutsNoNumberInDoubt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "Y")))
	w.saysKey("Y", boxHandled)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.refuses(1)
}

func TestInbox_RC7_ARefusalHoldsNoPlaceOnceAPageHasGoneOverItsNumber(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		late, through uint64
		isRefused     bool
	}{
		"the mailbox ends below its other number":           {late: 1, through: 1},
		"the page goes over its other number":               {late: 1, through: 2},
		"the page comes after the refusal":                  {through: 2, isRefused: true},
		"the page comes after the refusal, and ends before": {late: 1, through: 1, isRefused: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1))
			w.confirms()
			w.livesAs(1, 2, "X", storeOne)
			if run.late != 0 {
				w.livesAs(run.late-1, run.late, "X", storeOne)
			}
			if run.isRefused {
				w.saysKey("X", boxNever)
			}
			w.reconnect()
			w.refusals = nil
			p := pageWith(storeOne, run.through, numbered(1, "Y"))
			p.Copies[0].LogSeq = 110
			p.Through[me] = spot{Seq: run.through, LogID: logOne, LogSeq: 100*run.through + 10}
			w.page(p)
			if !run.isRefused {
				w.saysKey("X", boxNever)
			}
			w.refuses()
			w.saysKey("Y", boxHandled)
			w.receiptNames(map[string]spot{me: p.Through[me]})
			w.confirms()
			w.beats(boxBeat{store: storeOne, newest: 4})
			w.pump()
			w.page(pageWith(storeOne, 4, numbered(3, "Z"), numbered(4, "X")))
			w.refuses(4)
			w.hears("X; Y; Z")
		})
	}
}

func TestInbox_EN4_TheEndReadsOnToWhatStillWaits(t *testing.T) {
	t.Parallel()
	page := func(store string, seq uint64, isMore bool, copies ...uint64) native.SessionMailPage {
		p := pageOf(seq, copies...)
		p.MailboxID, p.More = store, isMore
		return p
	}
	hasTold := func(words ...boxWord) *inboxCase {
		w := newInboxCase(t, 16)
		var all []uint64
		for i := range words {
			all = append(all, uint64(i+1))
		}
		w.page(pageOf(uint64(len(words)), all...))
		w.calls = nil
		for i, word := range words {
			w.says(uint64(i+1), word)
		}
		w.reconnect()
		return w
	}
	ends := func(w *inboxCase) {
		w.b.ending, w.calls = true, nil
		w.pump()
	}
	for name, run := range map[string]struct {
		words []boxWord
		pages []native.SessionMailPage
		want  string
		place uint64
	}{
		"to a refused message": {
			words: []boxWord{boxHandled, boxNever},
			pages: []native.SessionMailPage{page(storeOne, 1, true, 1), page(storeOne, 2, true, 2)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0; refuse 2 host_refused", place: 2,
		},
		"to a handled message": {
			words: []boxWord{boxHandled, boxHandled},
			pages: []native.SessionMailPage{page(storeOne, 1, true, 1), page(storeOne, 2, true, 2)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0", place: 2,
		},
		"past one that the host has put off": {
			words: []boxWord{boxHandled, boxNotNow, boxNever},
			pages: []native.SessionMailPage{page(storeOne, 1, true, 1), page(storeOne, 2, true, 2), page(storeOne, 3, true, 3)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0; mail after=map[ses_a:2]; refuse 3 host_refused", place: 1,
		},
		"not to a handled message behind one that holds the place": {
			words: []boxWord{boxHandled, boxNotNow, boxHandled},
			pages: []native.SessionMailPage{page(storeOne, 2, true, 1, 2)},
			want:  "receipt 1 gaps=0", place: 1,
		},
		"not beyond the number of one that is gone": {
			words: []boxWord{boxHandled, boxNever},
			pages: []native.SessionMailPage{page(storeOne, 1, true, 1), page(storeOne, 3, true, 3)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0", place: 1,
		},
		"after a page that is behind": {
			words: []boxWord{boxHandled, boxNever},
			pages: []native.SessionMailPage{page(storeOne, 1, false, 1), page(storeOne, 2, false, 2)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0; refuse 2 host_refused", place: 2,
		},
		"not in another mailbox that has no more": {
			words: []boxWord{boxHandled, boxNever},
			pages: []native.SessionMailPage{page(storeTwo, 1, false, 1)},
			want:  "receipt 1 gaps=0", place: 1,
		},
		"to a handled message in another mailbox": {
			words: []boxWord{boxHandled, boxHandled},
			pages: []native.SessionMailPage{page(storeTwo, 1, true, 1), page(storeTwo, 2, true, 2)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0", place: 2,
		},
		"in another mailbox, where its number is not known": {
			words: []boxWord{boxHandled, boxNever},
			pages: []native.SessionMailPage{page(storeTwo, 1, true, 1), page(storeTwo, 2, true, 2)},
			want:  "mail after=map[ses_a:1]; receipt 1 gaps=0; refuse 2 host_refused", place: 2,
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := hasTold(run.words...)
			ends(w)
			waits := func() bool { return w.b.owes() || w.b.awaitsPage() }
			if w.mail == nil || !waits() {
				t.Fatalf("the read %+v is out and the end waits %t, want the first page", w.mail, waits())
			}
			w.calls = nil
			for i, p := range run.pages {
				if w.mail == nil {
					t.Fatalf("after %d pages no read goes, and %q", i, w.calls)
				}
				if !waits() {
					t.Fatalf("a read is out after %d pages, and the end does not wait for it", i)
				}
				if i == 0 {
					w.pageElsewhere(p)
					w.calls = slices.DeleteFunc(w.calls, func(call string) bool { return call == "mail after=map[] reach=0" })
					continue
				}
				w.page(p)
			}
			if got := regexp.MustCompile(` reach=\d+`).ReplaceAllString(strings.Join(w.calls, "; "), ""); got != run.want {
				t.Errorf("after the first page %q goes, want %q", got, run.want)
			}
			for range 4 {
				if w.receipt != nil {
					w.confirms()
				}
				for id, r := range w.b.refusals {
					if r.number == 0 {
						continue
					}
					w.b.refusalAnswered(id, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
				}
				w.pump()
			}
			if w.mail != nil || waits() {
				t.Errorf("all has its answer, the read %+v goes and the end waits %t, want neither", w.mail, waits())
			}
			if got := w.b.stands.Seq; got != run.place {
				t.Errorf("the service has place %d, want %d", got, run.place)
			}
		})
	}
	t.Run("without the pause of one that is put off", func(t *testing.T) {
		w := newInboxCase(t, 16)
		w.page(pageOf(2, 1, 2))
		w.says(2, boxNever)
		w.reconnect()
		w.page(page(storeOne, 1, true, 1))
		w.says(1, boxNotNow)
		ends(w)
		w.page(page(storeOne, 2, true, 2))
		if w.mail == nil {
			t.Fatal("after a page that was read before the not now no read goes, though the host gets nothing any more")
		}
	})
	t.Run("to nothing once all is confirmed", func(t *testing.T) {
		w := newInboxCase(t, 16)
		w.page(pageOf(1, 1))
		w.says(1, boxNever)
		w.b.refusalAnswered(nameOf(1), w.b.refusals[nameOf(1)].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
		w.pump()
		w.confirms()
		w.reconnect()
		ends(w)
		if w.b.owes() || w.b.awaitsPage() {
			t.Error("the end waits, and the refusal and the receipt are answered")
		}
	})
	t.Run("to a second number of a handled message, which only a push has named", func(t *testing.T) {
		w := newInboxCase(t, 1)
		w.page(pageOf(1, 1))
		w.livesAs(1, 2, nameOf(1), storeOne)
		ends(w)
		w.says(1, boxHandled)
		if w.mail == nil {
			t.Fatal("no read goes for the second number")
		}
		w.page(pageWith(storeOne, 2, numbered(2, nameOf(1))))
		for w.receipt != nil {
			w.confirms()
		}
		if got := w.b.stands.Seq; got != 2 || w.b.awaitsPage() || w.b.owes() {
			t.Errorf("the service has place %d and the end still waits %t, want 2 and nothing left", got, w.b.awaitsPage() || w.b.owes())
		}
	})
	for _, slots := range []int{1, 2} {
		t.Run(fmt.Sprintf("beside an open call, with %d slots", slots), func(t *testing.T) {
			w := newInboxCase(t, slots)
			w.page(pageOf(1, 1))
			if slots == 1 {
				w.b.limits.open = 2
			}
			w.live(1, 2)
			w.says(2, boxNever)
			w.b.limits.open = slots
			w.reconnect()
			ends(w)
			w.page(page(storeOne, 1, true, 1))
			if goes := w.mail != nil; goes != (slots == 2) {
				t.Fatalf("beside the open call the next page is read %t, want %t", goes, slots == 2)
			}
			w.says(1, boxHandled)
			if w.mail == nil {
				t.Fatal("the host has answered, and no read goes for the refused message")
			}
		})
	}
}

func TestInbox_GP8_ASavedGapWhoseReceiptIsOutHoldsNoTimeBack(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		isSaved, saysGaps bool
	}{
		"the heartbeat says that no gap is left":      {isSaved: true},
		"the heartbeat still names it":                {isSaved: true, saysGaps: true},
		"the host has not saved it, and none is left": {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			g := caseGap(1)
			p := pageOf(40)
			p.Gaps = pageGaps(g)
			w.page(p)
			w.confirms()
			if run.isSaved {
				w.saysKey(gapKey(g.GapID), boxHandled)
				w.receiptNames(map[string]spot{me: spotOf(40)}, g)
			}
			at := boxStart.Add(time.Minute)
			w.calls = nil
			w.b.beats(boxBeat{at: at, store: storeOne, newest: 40, confirms: true, gaps: run.saysGaps, receipts: w.b.receipts}, w.now)
			w.pump()
			want := time.Time{}
			if run.isSaved && !run.saysGaps {
				want = at
			}
			if got := w.b.nothingMissing; !got.Equal(want) {
				t.Errorf("nothing was missing at %v, want %v", got, want)
			}
			if len(w.calls) != 0 {
				t.Errorf("after the heartbeat %q goes, want nothing: the host has the gap", w.calls)
			}
		})
	}
}

func TestInbox_LO1_APageThatCannotBeReadEndsNoPauseAfterAnotherMailbox(t *testing.T) {
	t.Parallel()
	hasNoMailbox := pageOf(1)
	hasNoMailbox.Through = nil
	getsNoFurther := pageOf(1)
	getsNoFurther.More = true
	isFull := pageOf(1)
	isFull.GapsFull, isFull.RetryAfterMs = true, 5000
	for name, run := range map[string]struct {
		page  native.SessionMailPage
		gate  bool
		waits bool
	}{
		"it says more and gets no further": {page: getsNoFurther, waits: true},
		"it does not name the mailbox":     {page: hasNoMailbox, waits: true},
		"it is of a full record":           {page: isFull},
		"it is dropped":                    {page: pageOf(2, 2), gate: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			shown := pageOf(1, 1)
			shown.More = true
			w.page(shown)
			for _, pause := range []time.Duration{5, 10} {
				w.isRefusedBy(storeTwo)
				w.page(shown)
				w.after(pause * time.Second)
			}
			if w.mail == nil || w.mail.After[me] != 1 {
				t.Fatalf("the read %+v is out, want the third one after copy 1", w.mail)
			}
			if run.gate {
				w.b.shuts()
			}
			w.mail, w.calls = nil, nil
			_, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Result: &run.page}, w.now)
			if waits := len(w.b.sentAway) != 0; waits != run.waits || (err != nil) != run.waits {
				t.Fatalf("after the page the pauses %+v wait and it is read with %v, want pauses only behind one that cannot be read", w.b.sentAway, err)
			}
			if !run.waits {
				return
			}
			w.after(20*time.Second - time.Nanosecond)
			w.sees("", "copy 1")
			w.after(time.Nanosecond)
			w.sees("mail after=map[ses_a:1] reach=0", "copy 1")
		})
	}
}

func (w *inboxCase) isRefusedBy(store string) {
	w.t.Helper()
	w.mail = nil
	if _, err := w.b.paged(w.b.read.number, &native.SessionCallAnswer[native.SessionMailPage]{Refusal: otherMailbox(store)}, w.now); err != nil {
		w.t.Fatal(err)
	}
	w.pump()
}

func TestInbox_EN4_NoReadOfTheEndGoesRound(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.livesAs(1, 2, "X", storeOne)
	for _, move := range []struct{ store, message string }{{storeTwo, "Y"}, {storeOne, "Z"}} {
		w.livesAs(0, 1, move.message, move.store)
		w.pageElsewhere(pageWith(move.store, 1, numbered(1, move.message)))
		w.saysKey(move.message, boxHandled)
		if move.store == storeTwo {
			w.confirms()
		}
	}
	w.namesNoPlaceFrom(1)
	w.b.ending = true
	w.calls = nil
	w.saysKey("X", boxNever)
	w.receiptNames(map[string]spot{me: spotOf(1)})
	w.confirms()
	w.calls = nil
	for n := 0; w.mail != nil && n < 5; n++ {
		w.page(pageOf(1))
	}
	if len(w.calls) != 0 || w.b.owes() || w.b.awaitsPage() {
		t.Fatalf("%q goes and the end waits %t, want neither: a page has ended the mailbox without the refused message", w.calls, w.b.owes() || w.b.awaitsPage())
	}
}

func TestInbox_EN4_BeforeTheFirstPageTheEndWaitsForARefusal(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.reconnect()
	if !w.b.owes() {
		t.Fatal("the end waits for nothing, though a refusal has no answer")
	}
	w.page(pageOf(1))
	w.confirms()
	if w.b.owes() {
		t.Fatal("the end waits for a refusal of a message that the page no longer shows")
	}
}

func TestInbox_NF7_ARefusalWithoutAnAnswerIsNotKeptBackByOneThatIsAnswered(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	present, other := storeOne, storeTwo
	page := func() { w.page(pageWith(present, 2, numbered(1, "b"), numbered(2, "a"))) }
	page()
	w.saysKey("b", boxNever)
	w.saysKey("a", boxNever)
	went, last, wasLate := map[uint64]int{}, w.now, false
	for end := w.now.Add(10 * time.Minute); w.now.Before(end); {
		for _, r := range w.refusals {
			if went[r.Seq]++; r.Seq == 1 {
				last = w.now
			}
		}
		w.refusals = nil
		if w.now.Sub(last) > 90*time.Second {
			t.Fatalf("the refusal without an answer has not gone for %s, and the other one %d times", w.now.Sub(last), went[2])
		}
		switch {
		case w.mail != nil && !wasLate:
			wasLate = true
			w.after(time.Second)
		case w.mail != nil:
			page()
		case w.b.refusals["a"].number != 0:
			present, other = other, present
			w.b.refusalAnswered("a", w.b.refusals["a"].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Refusal: &native.SessionCallRefusal{
				Code: native.SessionCallRefusalOtherMailbox, MailboxID: present,
			}}, w.now)
			w.pump()
		default:
			w.after(time.Second)
		}
	}
}

func TestInbox_LO1_ANumberBeyondTheReadingWaitsForItsPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.reconnect()
	w.page(pageOf(1))
	w.refusals = nil
	w.livesAs(3, 4, "X", storeOne)
	w.refuses()
	w.after(5 * time.Second)
	w.page(pageWith(storeOne, 4, numbered(4, "X")))
	w.refuses(4)
	w.hears("X")
}

func TestInbox_RC4_ARefusalThatIsOverGivesNoPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 2, numbered(2, "X")))
	w.saysKey("X", boxNever)
	w.reconnect()
	w.page(pageWith(storeOne, 3, numbered(1, "Y"), numbered(3, "Z")))
	w.saysKey("Y", boxHandled)
	w.receiptNames(map[string]spot{me: spotOf(1)})
}

func TestInbox_HB4_AnAnswerSettlesOnlyWhatIsThrough(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	settles := func(want uint64, what string) {
		t.Helper()
		if w.b.settled != want {
			t.Fatalf("%d answers have settled something after %s, want %d", w.b.settled, what, want)
		}
	}
	w.page(pageOf(1))
	w.confirms()
	settles(0, "the receipt of a place for which the host has finished nothing")
	w.beats(boxBeat{store: storeOne, newest: 3, gaps: true, receipts: w.b.receipts})
	w.pump()
	gap := caseGap(1)
	p := pageOf(3, 2, 3)
	p.Gaps = pageGaps(gap)
	w.page(p)
	w.saysKey(gapKey(gap.GapID), boxHandled)
	w.confirms()
	settles(1, "the receipt of a gap")
	w.says(2, boxHandled)
	w.receiptHearsOf(storeTwo)
	settles(1, "a receipt that hears of another mailbox")
	w.page(pageWith(storeTwo, 3, numbered(2, nameOf(2)), numbered(3, nameOf(3))))
	w.confirms()
	settles(2, "the receipt of a handled message")
	w.says(3, boxNever)
	w.refusalHears(nameOf(3), w.b.refusals[nameOf(3)].number, native.SessionCallAnswer[native.SessionRefuseResult]{
		Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused},
	})
	settles(3, "an answered refusal")
	w.confirms()
	settles(4, "the receipt that passes a refused message")
}

func TestInbox_RC4_AMessageThatHasLostItsNumberGivesNoPlaceAndHoldsNone(t *testing.T) {
	t.Parallel()
	inPlaceOfX := spot{Seq: 1, LogID: logOne, LogSeq: 110}
	isSetBack := func(t *testing.T, slots int) *inboxCase {
		w := newInboxCase(t, slots)
		w.page(pageWith(storeOne, 2, numbered(1, "X"), numbered(2, "Z")))
		w.reconnect()
		p := pageWith(storeOne, 2, numbered(1, "Y"), numbered(2, "Z"))
		p.Copies[0].LogSeq = inPlaceOfX.LogSeq
		w.page(p)
		return w
	}
	hasPlace := func(w *inboxCase, want spot) {
		w.t.Helper()
		if at := w.b.ownPlace(); at != want {
			w.t.Fatalf("the place is %+v, want %+v", at, want)
		}
	}
	for name, comes := range map[string]func(*inboxCase){
		"no more word of it":              func(*inboxCase) {},
		"a late copy names it once again": func(w *inboxCase) { w.livesAs(0, 1, "X", storeOne) },
	} {
		t.Run("another program confirms its successor, "+name, func(t *testing.T) {
			t.Parallel()
			w := isSetBack(t, 2)
			w.reconnect()
			w.page(pageOf(2))
			comes(w)
			w.saysKey("X", boxHandled)
			if w.receipt != nil && len(w.receipt.Places) > 0 {
				t.Fatalf("a receipt names %+v, want no place while Z is open", w.receipt.Places)
			}
			hasPlace(w, spot{})
		})
	}
	t.Run("it is forgotten", func(t *testing.T) {
		t.Parallel()
		w := isSetBack(t, 2)
		w.reconnect()
		w.page(pageOf(2))
		w.saysKey("X", boxHandled)
		w.confirms()
		w.saysKey("Z", boxHandled)
		w.confirms()
		w.reconnect()
		w.page(pageOf(2))
		if w.b.known["X"] != nil {
			t.Fatal("the library still knows X, whose number is confirmed")
		}
		w.reconnect()
		w.page(pageWith(storeOne, 2, numbered(2, "W")))
		hasPlace(w, spot{})
	})
	t.Run("the host still has it", func(t *testing.T) {
		t.Parallel()
		w := isSetBack(t, 16)
		w.saysKey("Y", boxHandled)
		hasPlace(w, spot{})
		w.saysKey("X", boxHandled)
		hasPlace(w, inPlaceOfX)
	})
	t.Run("it is being refused, and a late copy names it before a later read of the same reading", func(t *testing.T) {
		t.Parallel()
		w := newInboxCase(t, 16)
		w.page(pageWith(storeOne, 1, numbered(1, "X")))
		w.saysKey("X", boxNever)
		w.reconnect()
		p := pageOf(1)
		p.More = true
		w.page(p)
		w.livesAs(1, 2, "X", storeOne)
		w.isRefused(native.SessionCallRefusalUnavailable, 1000)
		w.after(2 * time.Second)
		w.page(pageWith(storeOne, 2, numbered(2, "Y")))
		w.saysKey("Y", boxHandled)
		hasPlace(w, spotOf(2))
	})
}

func TestInbox_RD14_AMessageHeardOfWhileAReadIsOutOutlivesItsPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(7, 7)
	p.More = true
	w.page(p)
	w.says(7, boxHandled)
	w.livesAs(7, 8, "the new one", storeOne)
	w.page(pageWith(storeOne, 8, numbered(8, "an old one")))
	if w.mail == nil || len(w.mail.After) > 0 {
		t.Fatalf("after the page the read %+v is out, want one from the start: the word of the new message at 8 is younger than the page's read", w.mail)
	}
	w.page(pageWith(storeOne, 8, numbered(8, "the new one")))
	w.hears("copy 7; an old one; the new one")
}

func TestInbox_RC4_ALiveWordOfANewerMessageTakesThePlaceOfItsNumber(t *testing.T) {
	t.Parallel()
	for name, isForgotten := range map[string]bool{"the older one is known": false, "the older one is forgotten": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(2, 1, 2))
			w.says(1, boxHandled)
			if isForgotten {
				w.confirms()
				w.b.forgets(map[*messages]uint64{w.b.messages: 1}, true, w.b.isHeld)
			}
			if isKnown := w.b.known[nameOf(1)] != nil; isKnown == isForgotten {
				t.Fatalf("the library knows the older one: %t, want %t", isKnown, !isForgotten)
			}
			c := copyOf(1)
			c.MessageID, c.LogSeq = "the newer one", 110
			at := spot{Seq: 1, LogID: logOne, LogSeq: 110}
			w.b.live(liveCopy{seenCopy: seenCopy{at, c.MessageID}, store: storeOne, before: 0, list: w.b.first}, c, w.now)
			w.pump()
			w.page(pageOf(2))
			if at := w.b.ownPlace(); at != (spot{}) {
				t.Fatalf("the place below 2 is %+v, want none: 1 belongs to a message that another program has confirmed", at)
			}
		})
	}
}

func TestInbox_RC4_TheEndOfALaterPageGivesTheLogPlaceOfItsNumber(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(41, 41))
	w.says(41, boxHandled)
	w.confirms()
	w.reconnect()
	w.page(pageOf(41))
	if len(w.b.known) != 0 {
		t.Fatalf("the library still keeps %v, and all is confirmed", w.b.known)
	}
	w.reconnect()
	want := spot{Seq: 41, LogID: logOne, LogSeq: 4110}
	isSetBack := pageOf(41)
	isSetBack.Through[me] = want
	w.page(isSetBack)
	w.reconnect()
	w.page(pageOf(42, 42))
	if at := w.b.ownPlace(); at != want {
		t.Fatalf("the place below 42 is %+v, want the end of the later page %+v", at, want)
	}
}

func TestInbox_RC4_ALateNumberOfARefusedMessageTakesNoPlaceFromTheOneThatHasIt(t *testing.T) {
	t.Parallel()
	ofY := spot{Seq: 41, LogID: logOne, LogSeq: 4110}
	for shown, want := range map[uint64]spot{40: ofY, 41: spotOf(41)} {
		for range 16 {
			w := newInboxCase(t, 16)
			p := pageWith(storeOne, 41, numbered(40, "X"), numbered(41, "Y"))
			p.Copies[1].LogSeq = ofY.LogSeq
			w.page(p)
			w.saysKey("X", boxNever)
			w.saysKey("Y", boxHandled)
			w.reconnect()
			w.page(pageOf(42))
			w.livesAs(40, 41, "X", storeOne)
			w.refuses(40)
			w.readsFromTheStart()
			w.page(pageWith(storeOne, 42, numbered(shown, "X")))
			w.refuses(40, shown)
			w.b.refusalAnswered("X", w.b.refusals["X"].number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
			if at := w.b.placeBelow(42); at != want {
				t.Fatalf("a page shows X as %d, and the place below 42 is %+v, want %+v", shown, at, want)
			}
		}
	}
}

func (w *inboxCase) readsFromTheStart() {
	w.t.Helper()
	if w.mail == nil || len(w.mail.After) > 0 {
		w.t.Fatalf("the read %+v is out, want one from the start", w.mail)
	}
}

func TestInbox_RD14_ADamagedLiveCopyOutlivesThePageOfAnOlderRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	p := pageOf(7, 7)
	p.More = true
	w.page(p)
	w.says(7, boxHandled)
	w.getsDamaged(8, storeOne)
	w.page(pageWith(storeOne, 8, numbered(8, "an old one")))
	w.hears("copy 7; an old one")
	w.saysKey("an old one", boxHandled)
	if at := w.b.ownPlace(); at.Seq > 7 {
		t.Fatalf("the place is %d, want none above 7: the page's read went out before the damaged copy at 8", at.Seq)
	}
	if w.mail == nil || len(w.mail.After) > 0 {
		t.Fatalf("after the page the read %+v is out, want one from the start", w.mail)
	}
	w.page(pageWith(storeOne, 8, numbered(8, "the new one")))
	w.hears("copy 7; an old one; the new one")
}

func TestInbox_RD4_WhatWasPutOffComesAgainOnceNothingLaterIsOpen(t *testing.T) {
	t.Parallel()
	const five = 5 * time.Second
	gap := gapKey(caseGap(1).GapID)
	withGap := func(p native.SessionMailPage) native.SessionMailPage {
		p.Gaps = pageGaps(caseGap(1))
		return p
	}
	for name, run := range map[string]func(w *inboxCase) (hears []string){
		"on a page without copies a gap stands behind all that the page has gone over": func(w *inboxCase) []string {
			w.page(pageOf(43, 43))
			w.beats(boxBeat{store: storeOne, newest: 43, gaps: true, receipts: w.b.receipts})
			w.pump()
			w.page(withGap(pageOf(43)))
			w.saysKey(gap, boxNotNow)
			w.after(five)
			w.saysKey(gap, boxNotNow)
			w.says(43, boxNotNow)
			w.after(five)
			return []string{"copy 43", gap, gap, "copy 43", gap}
		},
		"a gap waits for no copy of its page that the host has open already": func(w *inboxCase) []string {
			w.page(pageOf(5, 5))
			w.reconnect()
			w.page(withGap(pageOf(7, 5, 6, 7)))
			for _, key := range []string{gap, nameOf(6), nameOf(7)} {
				w.saysKey(key, boxNotNow)
			}
			w.after(five)
			return []string{"copy 5", gap, "copy 6", "copy 7", gap, "copy 6", "copy 7"}
		},
		"a gap waits for the copies that came behind it": func(w *inboxCase) []string {
			w.page(withGap(pageOf(6, 5, 6)))
			w.saysKey(gap, boxNotNow)
			w.says(5, boxHandled)
			w.after(time.Minute)
			w.hears(gap + "; copy 5; copy 6")
			w.says(6, boxHandled)
			return []string{gap, "copy 5", "copy 6", gap}
		},
		"a new read brings a copy back, and a later one is still open": func(w *inboxCase) []string {
			w.page(pageOf(42, 41, 42))
			w.reconnect()
			w.page(pageOf(42, 41, 42))
			w.says(41, boxNotNow)
			w.after(five)
			w.page(pageOf(42, 41, 42))
			w.after(time.Minute)
			w.hears("copy 41; copy 42")
			w.says(42, boxHandled)
			return []string{"copy 41", "copy 42", "copy 41"}
		},
		"a page under fewer rights has not shown it, and it comes to light again": func(w *inboxCase) []string {
			w.page(pageOf(42, 41, 42))
			w.reconnect()
			w.says(41, boxNotNow)
			w.after(five)
			w.page(pageOf(42, 42))
			w.live(0, 41)
			w.page(pageOf(42, 41, 42))
			w.hears("copy 41; copy 42")
			w.says(42, boxHandled)
			return []string{"copy 41", "copy 42", "copy 41"}
		},
		"what is open is of the mailbox before": func(w *inboxCase) []string {
			second := pageWith(storeTwo, 2, numbered(1, nameOf(41)), numbered(2, nameOf(42)))
			w.page(pageOf(42, 41, 42))
			w.b.beats(boxBeat{at: w.now.Add(time.Second), store: storeTwo, newest: 1}, w.now)
			w.pump()
			w.page(second)
			w.says(41, boxNotNow)
			w.after(five)
			w.page(second)
			return []string{"copy 41", "copy 42", "copy 41"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			hears := run(w)
			w.hears(strings.Join(hears, "; "))
		})
	}
}

func TestInbox_RC4_ANumberThatGoesToAnotherMessageKeepsNothingOfTheOlder(t *testing.T) {
	t.Parallel()
	const X, Y = "X", "Y"
	older, newer := spot{Seq: 1, LogID: logOne, LogSeq: 100}, spot{Seq: 1, LogID: logOne, LogSeq: 110}
	crossed := func(t *testing.T) *inboxCase {
		w := newInboxCase(t, 16)
		w.page(pageOf(0))
		w.beats(boxBeat{store: storeOne, newest: 1, receipts: w.b.receipts})
		w.pump()
		w.livesAs(0, 1, X, storeOne)
		p := pageWith(storeOne, 1, numbered(1, Y))
		p.Copies[0].LogSeq, p.Through[me] = newer.LogSeq, newer
		w.page(p)
		w.hears(X + "; " + Y)
		return w
	}
	hasPlace := func(t *testing.T, w *inboxCase, want spot) {
		t.Helper()
		if at := w.b.ownPlace(); at != want {
			t.Fatalf("the place is %+v, want %+v", at, want)
		}
	}
	t.Run("a refusal without a number holds no place", func(t *testing.T) {
		t.Parallel()
		w := crossed(t)
		w.saysKey(X, boxNever)
		w.saysKey(Y, boxHandled)
		hasPlace(t, w, spot{})
		p := pageWith(storeOne, 1, numbered(1, Y))
		p.Copies[0].LogSeq, p.Through[me] = newer.LogSeq, newer
		w.page(p)
		hasPlace(t, w, newer)
	})
	t.Run("the reading ends at the message that has the number", func(t *testing.T) {
		t.Parallel()
		w := crossed(t)
		w.saysKey(X, boxHandled)
		w.saysKey(Y, boxHandled)
		hasPlace(t, w, newer)
	})
	t.Run("an older page takes nothing back", func(t *testing.T) {
		t.Parallel()
		m := newMailbox(me)
		m.enters(storeOne)
		m.log, m.reading, m.number = logOne, readingStands, newer
		from := uint64(0)
		if _, err := m.page(pageOf(1), &from, time.Time{}, 1, 0, false, func(string) bool { return false }); err != nil {
			t.Fatal(err)
		}
		if m.number != newer {
			t.Fatalf("the reading ends at %+v, want %+v", m.number, newer)
		}
	})
	for name, says := range map[string]func(m *mailbox){
		"a live copy": func(m *mailbox) {
			m.arrives(liveCopy{seenCopy: seenCopy{newer, Y}, store: storeOne}, listNumber{}, false, 2, func(string) bool { return false })
		},
		"a page that is dropped": func(m *mailbox) {
			p := pageWith(storeOne, 1, numbered(1, Y))
			p.Copies[0].LogSeq = newer.LogSeq
			m.pageIsDropped(p, nil, 2)
		},
	} {
		t.Run(name+" says it while another mailbox is read", func(t *testing.T) {
			t.Parallel()
			m := newMailbox(me)
			m.log = logOne
			m.enters(storeOne)
			m.shows(X, older, 1)
			m.isHandled(X)
			m.enters(storeTwo)
			says(m)
			m.enters(storeOne)
			m.passes(0, 2, 3, func(string) bool { return false })
			if at := m.placeBelow(2); at != (spot{}) {
				t.Fatalf("the place below 2 is %+v, want none: 1 belongs to Y", at)
			}
		})
	}
}

func TestInbox_HB13_TheHighestThatTheHostWasGivenNeverGoesBack(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.b.hearsOf("Y", storeOne, spot{Seq: 1, LogID: logOne, LogSeq: 110}, 2)
	w.b.hearsOf("X", storeOne, spot{Seq: 1, LogID: logOne, LogSeq: 100}, 2)
	if at := w.b.atHost(); at != 1 {
		t.Fatalf("the host was given %d at most, want 1", at)
	}
}

func TestInbox_LV1_ACopyInLineReachesTheHostAlsoWhereItsNumberIsInDoubt(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		through uint64
		copies  []seenCopy
	}{
		"the page does not bring it":         {41, []seenCopy{numbered(41, "m2")}},
		"the page brings it once more":       {42, []seenCopy{numbered(41, "m2"), numbered(42, "m1")}},
		"the page brings neither of the two": {41, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(40))
			w.confirms()
			w.livesAs(39, 41, "m2", storeOne)
			w.livesAs(40, 41, "m1", storeOne)
			w.hears("m1")
			w.saysKey("m1", boxHandled)
			w.namesNoPlaceFrom(41)
			for n := 0; w.mail != nil && n < 3; n++ {
				w.page(pageWith(storeOne, run.through, run.copies...))
			}
			if run.copies != nil {
				w.hears("m1; m2")
				w.saysKey("m2", boxHandled)
			}
			w.reaches(run.through)
			w.after(time.Minute)
			if n := len(w.heard); n > 2 {
				t.Fatalf("the host has heard %q, want each message once", w.heard)
			}
		})
	}
}

func TestInbox_LV1_ACopyInLineWaitsForNoMessageThatWasPutOffUnderItsNumber(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 41, numbered(41, "X")))
	w.saysKey("X", boxNotNow)
	w.reconnect()
	w.page(pageOf(40))
	w.livesAs(40, 41, "Y", storeOne)
	for n := 0; w.mail != nil && n < 3; n++ {
		w.page(pageWith(storeOne, 41, numbered(41, "Y")))
	}
	w.hears("X; Y")
	w.saysKey("Y", boxHandled)
	w.reaches(41)
}

func (w *inboxCase) reaches(seq uint64) {
	w.t.Helper()
	for n := 0; w.receipt != nil && n < 5; n++ {
		w.confirms()
	}
	if at := w.b.stands.Seq; at != seq {
		w.t.Fatalf("the service has place %d, want %d", at, seq)
	}
}

func TestInbox_RC7_WhereTwoMessagesHaveOneNumberAReadGoesBeforeTheRefusal(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		through uint64
		copies  []seenCopy
		refuses []uint64
	}{
		"the page shows the refused one there":              {2, []seenCopy{numbered(1, "X"), numbered(2, "Y")}, []uint64{1}},
		"the page shows the refused one under another":      {3, []seenCopy{numbered(1, "Y"), numbered(3, "X")}, []uint64{3}},
		"the page shows the other one there":                {2, []seenCopy{numbered(1, "Y")}, nil},
		"the page goes past the number without the message": {2, nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageWith(storeOne, 2, numbered(1, "X"), numbered(2, "Y")))
			w.saysKey("Y", boxHandled)
			w.livesAs(0, 1, "Y", storeOne)
			w.saysKey("X", boxNever)
			w.refuses()
			w.namesNoPlaceFrom(1)
			if w.mail == nil || len(w.mail.After) != 0 {
				t.Fatalf("the read %+v is out, want one from the start: X and Y are both known as 1", w.mail)
			}
			w.page(pageWith(storeOne, run.through, run.copies...))
			w.refuses(run.refuses...)
			for id, r := range w.b.refusals {
				w.b.refusalAnswered(id, r.number, &native.SessionCallAnswer[native.SessionRefuseResult]{Result: &native.SessionRefuseResult{Status: native.SessionRefuseStatusRefused}}, w.now)
			}
			w.pump()
			w.reaches(run.through)
		})
	}
}

func TestInbox_RC7_ARefusalGoesUnderNoNumberThatAPageHasGonePast(t *testing.T) {
	t.Parallel()
	for _, isRefused := range []bool{false, true} {
		t.Run(fmt.Sprintf("the host refuses it before the page %t", isRefused), func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageWith(storeOne, 1, numbered(1, "X")))
			w.reconnect()
			w.livesAs(0, 1, "X", storeOne)
			if isRefused {
				w.saysKey("X", boxNever)
			}
			first := pageOf(0)
			first.More = true
			w.page(first)
			w.page(pageWith(storeOne, 3, numbered(2, "Z"), numbered(3, "X")))
			if !isRefused {
				w.saysKey("X", boxNever)
			}
			w.refuses(3)
			w.namesNoPlaceFrom(1)
		})
	}
}

func TestInbox_HB6_ALateCopyOfALostNumberTakesNothingFromWhatTheHostWasGiven(t *testing.T) {
	t.Parallel()
	b := inboxForCase(t, 16)
	inboxPage(t, b, pageWith(storeOne, 1, numbered(1, "X")), boxStart)
	g := b.next(boxStart).gives[0]
	comes := func(id string, at spot) {
		b.live(liveCopy{seenCopy: seenCopy{at, id}, store: storeOne, list: b.first}, native.SessionMailCopy{}, boxStart)
	}
	comes("Y", spot{Seq: 1, LogID: logOne, LogSeq: 110})
	comes("X", spotOf(1))
	inboxGave(t, b, g, false, boxStart)
	if at := b.atHost(); at != 1 {
		t.Fatalf("at_host names %d, want 1: the host was given X under that number", at)
	}
}

func TestInbox_LV16_APagesMessageReachesTheHostAlsoWhereItsNumberIsInDoubt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(40))
	w.confirms()
	w.reconnect()
	w.livesAs(40, 41, "m2", storeOne)
	w.page(pageWith(storeOne, 41, numbered(41, "m1")))
	w.hears("m1")
	w.saysKey("m1", boxHandled)
	w.namesNoPlaceFrom(41)
	w.page(pageWith(storeOne, 41, numbered(41, "m2")))
	w.hears("m1; m2")
	w.saysKey("m2", boxHandled)
	w.reaches(41)
}

func TestInbox_LO17_AHiddenCopyBelowTheConfirmedPlaceReachesTheHostAfterARestore(t *testing.T) {
	t.Parallel()
	restored := func(t *testing.T) *inboxCase {
		w := newInboxCase(t, 16)
		w.page(pageOf(7))
		w.confirms()
		w.calls = nil
		return w
	}
	for name, comes := range map[string]func(w *inboxCase) (bringsGap bool){
		"a heartbeat names a gap then": func(w *inboxCase) bool {
			w.beats(boxBeat{store: storeOne, newest: 7, gaps: true, receipts: w.b.receipts})
			w.pump()
			return true
		},
		"8 comes before any word on a gap": func(w *inboxCase) bool {
			w.livesAs(7, 8, "eight", storeOne)
			if slices.Contains(w.heard, "eight") {
				w.saysKey("eight", boxHandled)
			}
			return false
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := restored(t)
			w.livesAs(5, 6, "six", storeOne)
			hasGap := comes(w)
			w.namesNoPlaceFrom(6)
			p := pageWith(storeOne, 8, numbered(6, "six"), numbered(8, "eight"))
			if hasGap {
				p.Gaps = pageGaps(caseGap(1))
			}
			for n := 0; w.mail != nil && n < 3; n++ {
				w.page(p)
			}
			if !slices.Contains(w.heard, "six") || hasGap && !slices.Contains(w.heard, gapKey(caseGap(1).GapID)) {
				t.Fatalf("the host has heard %q, want six, and the gap if one is named", w.heard)
			}
		})
	}
	t.Run("6 comes without a readable id", func(t *testing.T) {
		t.Parallel()
		w := restored(t)
		w.getsDamaged(6, storeOne)
		w.sees("mail after=map[] reach=7", "")
		w.page(pageWith(storeOne, 7, numbered(6, "six")))
		w.hears("six")
		w.namesNoPlaceFrom(6)
		w.saysKey("six", boxHandled)
		w.reaches(7)
	})
	t.Run("nothing is restored, and 5 comes once more", func(t *testing.T) {
		t.Parallel()
		w := restored(t)
		w.livesAs(4, 5, "five", storeOne)
		w.page(pageOf(7))
		if w.receipt != nil {
			w.confirms()
		}
		w.after(time.Hour)
		w.hears("")
		if len(w.calls) > 2 {
			t.Fatalf("%q go, want one read and one receipt at most", w.calls)
		}
	})
}

func TestInbox_RC4_OnlyAPageEndsTheHoldOfADroppedCopy(t *testing.T) {
	t.Parallel()
	const at = 41
	for place, dropped := range map[string]spot{
		"older": {Seq: at, LogID: logOne, LogSeq: spotOf(at).LogSeq + 10},
		"newer": {Seq: at, LogID: logOne, LogSeq: spotOf(at).LogSeq - 10},
	} {
		t.Run("the late copy is "+place+" in the log", func(t *testing.T) {
			t.Parallel()
			holdsTheDroppedCopy(t, dropped)
		})
	}
}

func holdsTheDroppedCopy(t *testing.T, dropped spot) {
	const at = 41
	comes := func(w *inboxCase, before uint64, list listNumber) {
		c := copyOf(at)
		c.MessageID, c.LogSeq = "X", dropped.LogSeq
		w.b.live(liveCopy{seenCopy: seenCopy{dropped, "X"}, store: storeOne, before: before, list: list}, c, w.now)
		w.pump()
	}
	entry := func(w *inboxCase) {
		w.b.live(liveCopy{seenCopy: seenCopy{spot: dropped}, store: storeOne, before: at - 1, list: w.b.first, isGap: true}, native.SessionMailCopy{}, w.now)
		w.pump()
	}
	older := func(w *inboxCase) { w.livesAs(at-1, at, "Y", storeOne) }
	idle := func(w *inboxCase) {
		w.page(pageOf(at-1, at-1))
		w.says(at-1, boxHandled)
		w.confirms()
	}
	reads := func(w *inboxCase) { w.page(pageOf(at - 1)) }
	named := func() native.SessionMailPage {
		p, g := pageOf(at), caseGap(1)
		g.LastLost = at
		p.Gaps = pageGaps(g, native.SessionMailPageGap{GapID: callID(2), Kind: native.SessionMailGapKindWentBack, Session: me, MailboxID: storeOne, Since: 2})
		return p
	}
	readsForGaps := func(w *inboxCase) {
		w.beats(boxBeat{store: storeOne, newest: at - 1, gaps: true, receipts: w.b.receipts})
		w.pump()
	}
	for name, run := range map[string]struct {
		slots int
		isGap bool
		drop  func(w *inboxCase)
	}{
		"the number before it does not fit": {drop: func(w *inboxCase) {
			idle(w)
			comes(w, at-2, w.b.first)
			older(w)
		}},
		"its list is below the threshold": {drop: func(w *inboxCase) {
			idle(w)
			comes(w, at-1, listNumber{logOne, w.b.first.seq - 1})
			older(w)
		}},
		"its list is of another log": {drop: func(w *inboxCase) {
			idle(w)
			comes(w, at-1, listNumber{logTwo, w.b.first.seq})
			older(w)
		}},
		"the row is full": {slots: 1, drop: func(w *inboxCase) {
			w.page(pageOf(at-1, at-1))
			comes(w, at-1, w.b.first)
			w.says(at-1, boxHandled)
			older(w)
		}},
		"a copy is put off": {drop: func(w *inboxCase) {
			w.page(pageOf(at-1, at-1))
			w.says(at-1, boxNotNow)
			comes(w, at-1, w.b.first)
			w.after(5 * time.Second)
			reads(w)
			w.says(at-1, boxHandled)
			older(w)
		}},
		"the page says that there is more": {drop: func(w *inboxCase) {
			p := pageOf(at-2, at-2)
			p.More = true
			w.page(p)
			comes(w, at-1, w.b.first)
			w.page(pageOf(at-1, at-1))
			w.says(at-2, boxHandled)
			w.says(at-1, boxHandled)
			older(w)
		}},
		"no page has come on this connection": {drop: func(w *inboxCase) {
			idle(w)
			w.reconnect()
			comes(w, at-1, w.b.first)
			reads(w)
			older(w)
		}},
		"a read from the start is owed": {drop: func(w *inboxCase) {
			idle(w)
			w.b.resets()
			comes(w, at-1, w.b.first)
			reads(w)
			older(w)
		}},
		"the list gate is shut": {drop: func(w *inboxCase) {
			idle(w)
			w.b.shuts()
			comes(w, at-1, w.b.first)
			w.opens()
			reads(w)
			older(w)
		}},
		"the read after a sign-in for another log is out": {drop: func(w *inboxCase) {
			idle(w)
			w.b.shuts()
			w.opens()
			comes(w, at-1, w.b.first)
			reads(w)
			older(w)
		}},
		"it is damaged": {drop: func(w *inboxCase) {
			idle(w)
			w.getsDamaged(at, storeOne)
			older(w)
		}},
		"it is damaged, and the older one is still open": {drop: func(w *inboxCase) {
			idle(w)
			older(w)
			w.getsDamaged(at, storeOne)
		}},
		"the older one is open": {drop: func(w *inboxCase) {
			idle(w)
			older(w)
			comes(w, at-1, w.b.first)
		}},
		"it is the entry of a gap": {isGap: true, drop: func(w *inboxCase) {
			idle(w)
			entry(w)
			older(w)
		}},
		"it is the entry of a gap, and the older one is still open": {isGap: true, drop: func(w *inboxCase) {
			idle(w)
			older(w)
			entry(w)
		}},
		"only a dropped page has named a gap": {isGap: true, drop: func(w *inboxCase) {
			idle(w)
			readsForGaps(w)
			w.getsDropped(named())
			reads(w)
			older(w)
		}},
		"only a dropped page has named a gap, and the older one is still open": {isGap: true, drop: func(w *inboxCase) {
			idle(w)
			readsForGaps(w)
			older(w)
			w.getsDropped(named())
		}},
		"only the dropped page of a full record has named a gap": {isGap: true, drop: func(w *inboxCase) {
			idle(w)
			readsForGaps(w)
			p := named()
			p.GapsFull, p.Through = true, nil
			w.getsDropped(p)
			w.after(10 * time.Second)
			reads(w)
			older(w)
		}},
		"only a dropped page has named a gap, and its mailbox counts later": {isGap: true, drop: func(w *inboxCase) {
			w.livesAs(1, 2, "Z", storeTwo)
			w.page(named())
			w.pageElsewhere(pageOf(at - 1))
			older(w)
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, cmp.Or(run.slots, 16))
			run.drop(w)
			if slices.Contains(w.heard, "Y") {
				w.saysKey("Y", boxHandled)
			}
			for range 3 {
				w.namesNoPlaceFrom(at)
				if w.receipt != nil {
					w.confirms()
				}
				w.after(10 * time.Second)
			}
			g := caseGap(1)
			want, p := "X", pageWith(storeOne, at, seenCopy{dropped, "X"})
			if run.isGap {
				want, p = gapKey(g.GapID), pageOf(at)
				p.Gaps = pageGaps(g)
			}
			for n := 0; n < 3 && !slices.Contains(w.heard, want); n++ {
				if w.mail == nil {
					t.Fatal("no read goes for the number of the dropped copy")
				}
				w.page(p)
			}
			w.saysKey(want, boxHandled)
			for n := 0; n < 5 && w.b.stands.Seq != at; n++ {
				if w.receipt != nil {
					w.confirms()
				}
				if w.mail != nil {
					p.Gaps = nil
					w.page(p)
				}
				w.after(10 * time.Second)
			}
			if got := w.b.stands.Seq; got != at {
				t.Errorf("the service has place %d, want %d once the host has what the dropped copy spoke of", got, at)
			}
		})
	}
}

func TestInbox_RC4_AGapOfAnotherMailboxOrSessionHoldsNoNumberHere(t *testing.T) {
	t.Parallel()
	const at = 41
	for name, isOf := range map[string]func(g *native.SessionMailPageGap){
		"another mailbox": func(g *native.SessionMailPageGap) { g.MailboxID = storeTwo },
		"another session": func(g *native.SessionMailPageGap) { g.Session = "ses_b" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(at - 1))
			w.confirms()
			w.beats(boxBeat{store: storeOne, newest: at - 1, gaps: true, receipts: w.b.receipts})
			w.pump()
			p, g := pageOf(at), caseGap(1)
			g.LastLost = at
			isOf(&g)
			p.Gaps = pageGaps(g)
			w.getsDropped(p)
			w.page(pageOf(at - 1))
			w.live(at-1, at)
			w.says(at, boxHandled)
			w.receiptNames(map[string]spot{me: spotOf(at)})
		})
	}
}

func TestInbox_RD14_ADamagedCopysMessageComesAlsoIfTheOpenReadIsLost(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.getsDamaged(1, storeOne)
	w.livesAs(0, 1, "X", storeOne)
	w.saysKey("X", boxHandled)
	place := uint64(0)
	if w.receipt != nil {
		place = w.receipt.Places[me].Seq
		w.confirms()
	}
	w.mail = nil
	w.after(time.Minute)
	if w.mail == nil {
		t.Fatal("no read goes in the minute after the lost answer")
	}
	if after, isNamed := w.mail.After[me]; isNamed {
		place = after
	}
	if place == 0 {
		w.page(pageWith(storeOne, 1, numbered(1, "Y")))
	} else {
		w.page(pageWith(storeOne, 1))
	}
	w.hears("X; Y")
}

func TestInbox_RD14_AReadableCopyEndsNoHoldOfADamagedOne(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(w *inboxCase){
		"it is an older message, which the host has": func(w *inboxCase) {
			w.page(pageWith(storeOne, 1, numbered(1, "X")))
			w.getsDamaged(1, storeOne)
			w.livesAs(0, 1, "X", storeOne)
		},
		"it comes in its turn": func(w *inboxCase) {
			w.page(pageOf(0))
			w.getsDamaged(1, storeOne)
			w.livesAs(0, 1, "X", storeOne)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			comes(w)
			w.saysKey("X", boxHandled)
			w.namesNoPlaceFrom(1)
			for n := 0; w.mail != nil && n < 3; n++ {
				w.page(pageWith(storeOne, 1, numbered(1, "Y")))
				w.pump()
			}
			w.hears("X; Y")
		})
	}
}

func TestInbox_RC7_APageThatShowsARefusedMessageEndsTheDoubtOfADamagedCopy(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	w.getsDamaged(1, storeOne)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.namesNoPlaceFrom(1)
	if len(w.refusals) != 1 || w.refusals[0].Seq != 1 {
		t.Fatalf("the refusals %+v go, want one of 1", w.refusals)
	}
}

func TestInbox_RC4_TheSignInNamesTheLogThatDecidesWhichMessageIsNewer(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 2, numbered(1, "X"), numbered(2, "Z")))
	w.b.disconnect()
	w.b.connect(w.now)
	w.b.opens(2, listNumber{logTwo, 1})
	w.b.live(liveCopy{seenCopy: seenCopy{spot{Seq: 1, LogID: logTwo, LogSeq: 110}, "Y"}, store: storeOne, list: listNumber{logTwo, 1}}, copyOf(1), w.now)
	w.saysKey("X", boxHandled)
	w.b.passes(0, 2, w.b.calls+1, w.b.isHeld)
	if at := w.b.placeBelow(2); at != (spot{}) {
		t.Fatalf("the place below 2 is %+v, want none: 1 belongs to Y since the log was restored", at)
	}
}

func TestInbox_LO18_NoReceiptPassesARefusalFromBeforeTheBreak(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		page    native.SessionMailPage
		refuses []uint64
	}{
		"the page shows the refused one there": {pageWith(storeOne, 1, numbered(1, "X")), []uint64{1}},
		"the page shows the other one there":   {pageWith(storeOne, 1, numbered(1, "Y")), nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageWith(storeOne, 1, numbered(1, "X")))
			w.saysKey("X", boxNever)
			w.reconnect()
			w.refusals = nil
			w.page(pageOf(0))
			w.livesAs(0, 1, "Y", storeOne)
			w.saysKey("Y", boxHandled)
			w.refuses()
			w.namesNoPlaceFrom(1)
			if w.mail == nil {
				t.Fatal("no read goes, and two messages are known as 1")
			}
			for n := 0; w.mail != nil && n < 3; n++ {
				w.page(run.page)
			}
			w.refuses(run.refuses...)
			w.hears("X; Y")
			if run.refuses == nil {
				w.reaches(1)
				w.beats(boxBeat{store: storeOne, newest: 2})
				w.pump()
				w.page(pageWith(storeOne, 2, numbered(2, "X")))
				w.refuses(2)
			}
		})
	}
}

func TestInbox_LO18_ARefusalHoldsNoPlaceInTheNextMailbox(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.saysKey("X", boxNever)
	w.beats(boxBeat{store: storeTwo})
	w.pump()
	w.page(pageWith(storeTwo, 2, numbered(1, "Y")))
	w.saysKey("Y", boxHandled)
	w.reaches(2)
}

func TestInbox_LV1_ALiveCopyInLineBehindAPageBelowTheReachGoesToTheHost(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]struct {
		says  func(p *native.SessionMailPage)
		heard string
	}{
		"only our own number lies further": {func(*native.SessionMailPage) {}, "three"},
		"the service says more":            {func(p *native.SessionMailPage) { p.More = true }, ""},
		"the service names a wait":         {func(p *native.SessionMailPage) { p.RetryAfterMs = 60_000 }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1))
			w.confirms()
			w.beats(boxBeat{store: storeOne, newest: 5})
			w.pump()
			p := pageOf(2)
			run.says(&p)
			w.page(p)
			w.livesAs(2, 3, "three", storeOne)
			w.hears(run.heard)
		})
	}
}

func TestInbox_RC7_NoRefusalGoesUnderANumberInDoubtAfterThePageOfAnEarlierRead(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageWith(storeOne, 1, numbered(1, "X")))
	w.reconnect()
	ofY := spot{Seq: 1, LogID: logOne, LogSeq: 110}
	p := pageWith(storeOne, 1, numbered(1, "Y"))
	p.Copies[0].LogSeq, p.Through[me] = ofY.LogSeq, ofY
	w.page(p)
	w.getsDamaged(1, storeOne)
	w.saysKey("X", boxNever)
	w.livesAs(0, 1, "X", storeOne)
	w.refusals = nil
	none := pageOf(1)
	none.Through[me] = ofY
	w.page(none)
	w.refuses()
	if w.mail == nil || len(w.mail.After) > 0 {
		t.Fatalf("the read %+v is out, want one from the start: X and Y are both known as 1", w.mail)
	}
	w.page(none)
	w.refuses()
	w.saysKey("Y", boxHandled)
	w.receiptNames(map[string]spot{me: ofY})
	w.hears("X; Y")
}

func TestInbox_ASavedNoticeAsksForTheNumberThatItsRefusalLacks(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.b.limits.judge = func(c native.SessionMailCopy) *mailFault {
		if c.MessageID != nameOf(1) {
			return nil
		}
		return &mailFault{format: 9}
	}
	w.page(pageOf(1, 1))
	w.hears("copy 1")
	w.b.disconnect()
	w.b.connect(w.now)
	w.mail, w.receipt = nil, nil
	w.pump()
	w.livesAs(1, 2, nameOf(1), storeOne)
	w.page(pageOf(2))
	w.says(1, boxHandled)
	if w.mail == nil {
		t.Fatalf("the notice is saved, its refusal has no number, and no read asks for one: %q", w.calls)
	}
	w.page(pageOf(2))
	w.settles(map[string]spot{me: spotOf(2)})
}

func TestInbox_ReadsFromTheStartKeepNoMoreThanAPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(0))
	for seq := uint64(1); seq <= 16; seq++ {
		w.live(seq-1, seq)
	}
	w.b.readsAgain(w.now)
	w.pump()
	rounds, newest := 0, uint64(16)
	for range 400 {
		if w.mail == nil {
			break
		}
		rounds++
		w.live(newest, newest+1)
		w.live(newest+1, newest+2)
		newest += 2
		w.page(pageOf(newest, newest-1))
	}
	t.Logf("%d rounds, %d items", rounds, len(w.b.items))
	if most := 16 + native.SessionMailPageMaxCopies; len(w.b.items) > most {
		t.Fatalf("after %d reads from the start %d messages wait, want %d at most", rounds, len(w.b.items), most)
	}
}

func TestInbox_RC22_WhatTheHostPutsOffComesAgainAlsoWhereTheNewPageLacksIt(t *testing.T) {
	t.Parallel()
	other, moved := pageOf(2, 2), pageOf(1)
	other.Copies[0].MessageID, moved.MailboxID = "another message", storeTwo
	for _, run := range []struct {
		name    string
		page    native.SessionMailPage
		happens func(w *inboxCase)
		heard   string
		place   uint64
	}{
		{"the mailbox ends below it", pageOf(1), nil, "copy 1; copy 2; copy 2", 1},
		{"the page passes its number", pageOf(2), nil, "copy 1; copy 2; copy 2", 2},
		{"the page shows it", pageOf(2, 2), nil, "copy 1; copy 2; copy 2", 2},
		{"another message has its number", other, nil, "copy 1; copy 2; copy 2; another message", 2},
		{"another mailbox lacks it", moved, nil, "copy 1; copy 2", 1},
		{"the connection changes", pageOf(1), (*inboxCase).reconnect, "copy 1; copy 2", 1},
		{"a sign-in is owed", pageOf(1), func(w *inboxCase) {
			w.b.shuts()
			w.opens()
		}, "copy 1; copy 2", 1},
	} {
		for _, isLate := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, put off after it %t", run.name, isLate), func(t *testing.T) {
				t.Parallel()
				w := newInboxCase(t, 16)
				w.page(pageOf(1, 1))
				w.says(1, boxHandled)
				w.live(1, 2)
				w.b.readsAgain(w.now)
				w.pump()
				if !isLate {
					w.says(2, boxNotNow)
				}
				if run.happens != nil {
					run.happens(w)
				}
				if isLate {
					w.says(2, boxNotNow)
				}
				for range 6 {
					if w.mail != nil {
						w.pageElsewhere(run.page)
					}
					w.after(5 * time.Second)
				}
				w.hears(run.heard)
				for _, key := range []string{nameOf(2), "another message"} {
					if w.b.isHeld(key) {
						w.saysKey(key, boxHandled)
					}
				}
				w.settles(nil)
				if at, _ := w.b.place(); at.Seq != run.place {
					t.Errorf("the place is %d, want %d", at.Seq, run.place)
				}
			})
		}
	}
}

func TestInbox_RD3_ADroppedPageLosesNoMessageThatTheServiceHasLostSince(t *testing.T) {
	t.Parallel()
	other, moved := pageOf(2, 2), pageOf(1)
	other.Copies[0].MessageID, moved.MailboxID = "another message", storeTwo
	for _, run := range []struct {
		name  string
		page  native.SessionMailPage
		heard string
	}{
		{"the mailbox ends below it", pageOf(1), "copy 1; copy 2"},
		{"the next page shows it", pageOf(2, 2), "copy 1; copy 2"},
		{"another program has confirmed it", pageOf(2), "copy 1"},
		{"another message has its number", other, "copy 1; another message; copy 2"},
		{"another mailbox lacks it", moved, "copy 1"},
	} {
		t.Run(run.name, func(t *testing.T) {
			t.Parallel()
			w := newInboxCase(t, 16)
			w.page(pageOf(1, 1))
			w.says(1, boxHandled)
			w.b.readsAgain(w.now)
			w.pump()
			w.b.read.stale = true
			w.page(pageOf(2, 2))
			w.hears("copy 1")
			for range 4 {
				if w.mail != nil {
					w.pageElsewhere(run.page)
				}
				w.after(5 * time.Second)
			}
			w.hears(run.heard)
		})
	}
}

func TestInbox_RC22_APutOffMessageThatNoCallIsFreeForIsKeptToo(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 1)
	w.page(pageOf(0))
	w.live(0, 1)
	w.says(1, boxNotNow)
	w.b.hears(2)
	w.b.items[0].state = waiting
	w.b.limits.open = 0
	w.b.readsAgain(w.now)
	w.pump()
	w.page(pageOf(0))
	w.b.limits.open = 1
	w.after(5 * time.Second)
	w.hears("copy 1; copy 1")
}

func (w *inboxCase) serves(d time.Duration, newest uint64, has ...uint64) {
	w.t.Helper()
	for end := w.now.Add(d); w.now.Before(end); w.after(time.Second) {
		if w.mail == nil {
			continue
		}
		after, p := w.mail.After[me], pageOf(newest)
		for _, seq := range has {
			if seq > after {
				p.Copies = append(p.Copies, copyOf(seq))
			}
		}
		if w.mail.Reach > newest {
			p.RetryAfterMs = 1000
		}
		w.page(p)
	}
}

func TestInbox_ALostMessageThatIsPutOffHoldsUpNothingBesideAnOpenOne(t *testing.T) {
	t.Parallel()
	for _, newest := range []uint64{1, 2} {
		t.Run(fmt.Sprintf("the mailbox is at %d", newest), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(0))
			w.live(0, 1)
			w.live(1, 2)
			w.b.readsAgain(w.now)
			w.pump()
			w.says(2, boxNotNow)
			w.serves(time.Minute, newest, 1)
			w.live(w.b.number.Seq, 3)
			w.serves(time.Minute, 3, 1, 3)
			w.hears("copy 1; copy 2; copy 2; copy 3")
		})
	}
}

func TestInbox_WhatIsPutOffFromTheEndComesAgainInItsOrder(t *testing.T) {
	t.Parallel()
	for _, has := range [][]uint64{nil, {1, 2}, {1, 2, 3}} {
		t.Run(fmt.Sprintf("the service still has %v", has), func(t *testing.T) {
			w := newInboxCase(t, 16)
			w.page(pageOf(0))
			w.live(0, 1)
			w.live(1, 2)
			w.live(2, 3)
			w.b.readsAgain(w.now)
			w.pump()
			w.says(3, boxNotNow)
			w.says(2, boxNotNow)
			w.says(1, boxNotNow)
			w.serves(time.Minute, 3, has...)
			w.hears("copy 1; copy 2; copy 3; copy 1; copy 2; copy 3")
		})
	}
}

func TestInbox_ASignInThatIsOwedKeepsNoPage(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.b.readsAgain(w.now)
	w.pump()
	w.b.shuts()
	w.page(pageOf(2, 2))
	w.opens()
	for range 6 {
		if w.mail != nil {
			w.page(pageOf(1))
		}
		w.after(5 * time.Second)
	}
	w.hears("copy 1")
}

func TestInbox_ALostMessageThatIsPutOffAgainKeepsItsPlace(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.settles(map[string]spot{me: spotOf(1)})
	w.live(1, 2)
	w.b.readsAgain(w.now)
	w.pump()
	w.says(2, boxNotNow)
	w.serves(10*time.Second, 2)
	w.hears("copy 1; copy 2; copy 2")
	before := w.b.nothingMissing
	w.says(2, boxNotNow)
	w.live(2, 3)
	w.beats(boxBeat{store: storeOne, newest: 3, receipts: w.b.receipts, confirms: true, at: w.now})
	if !w.b.nothingMissing.Equal(before) {
		t.Error("nothing is missing, while the host has put a message off")
	}
	w.hears("copy 1; copy 2; copy 2")
	w.serves(10*time.Second, 3, 3)
	w.hears("copy 1; copy 2; copy 2; copy 2; copy 3")
}

func TestInbox_AMessageThatIsPutOffInTwoReadingsComesOnce(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.live(1, 2)
	w.b.readsAgain(w.now)
	w.pump()
	w.says(2, boxNotNow)
	w.after(5 * time.Second)
	p := pageOf(2, 2)
	p.More = true
	w.page(p)
	w.b.readsAgain(w.now)
	w.pump()
	w.says(2, boxNotNow)
	w.serves(30*time.Second, 2)
	w.hears("copy 1; copy 2; copy 2; copy 2")
	w.says(2, boxHandled)
	w.settles(map[string]spot{me: spotOf(2)})
	w.serves(30*time.Second, 2)
	w.hears("copy 1; copy 2; copy 2; copy 2")
}

func TestInbox_WhatIsPutOffStaysKeptAlsoOnceAPageHasBroughtIt(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.live(1, 2)
	w.says(2, boxNotNow)
	w.b.readsAgain(w.now)
	w.pump()
	w.page(pageOf(2, 2))
	w.b.readsAgain(w.now)
	w.pump()
	w.serves(30*time.Second, 2)
	w.hears("copy 1; copy 2; copy 2")
}

func TestInbox_APutOffMessageThatIsHandledInALongReadingComesNoMore(t *testing.T) {
	t.Parallel()
	w := newInboxCase(t, 16)
	w.page(pageOf(1, 1))
	w.says(1, boxHandled)
	w.settles(nil)
	w.live(1, 2)
	w.b.readsAgain(w.now)
	w.pump()
	w.says(2, boxNotNow)
	w.after(5 * time.Second)
	p := pageOf(2, 2)
	p.More = true
	w.page(p)
	w.after(6 * time.Second)
	w.hears("copy 1; copy 2; copy 2")
	w.says(2, boxHandled)
	w.settles(nil)
	w.serves(30*time.Second, 3, 3)
	w.hears("copy 1; copy 2; copy 2; copy 3")
}
