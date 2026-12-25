//go:build natslive

package nativeclient_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natsdial"
)

// The go-v-role-pages cases on real NATS, on the role cases' session and role service stand-in
// (session_roles_live_test.go): the stand-in pages each ordered role read by the request's frame
// and byte bounds, measuring each frame as the role service does (serviceFrameBytes), and answers
// each page with its gap evidence at or below the page's last frame. Each case sets the session's
// RoleBuffer, and its clock moves only where the case moves it.

// roleBufferOf is the session config change that sets its role buffer to b.
func roleBufferOf(b nativeclient.RoleBuffer) func(*nativeclient.SessionConfig) {
	return func(cfg *nativeclient.SessionConfig) { cfg.RoleBuffer = b }
}

// store adds items to the stand-in's mailbox, above what it holds.
func (svc *roleService) store(items ...stored) {
	svc.set(func(s *roleService) { s.items = append(s.items, items...) })
}

// pushNow sends the live role frame of each item at the stand-in's identity and epoch pair, as push
// does, from a goroutine of the stand-in's own: a failure fails the test without stopping it.
func (svc *roleService) pushNow(items ...stored) {
	svc.mu.Lock()
	stream, generation, epoch := svc.stream, svc.generation, svc.epoch
	svc.mu.Unlock()
	for _, item := range items {
		msg, err := svc.frame(native.ServiceFrame{Kind: native.FrameKindRole, Holder: liveSession, HolderGeneration: generation, HolderEpoch: epoch}, item, stream)
		if err == nil {
			err = svc.conn.PublishMsg(msg)
		}
		if err != nil {
			svc.t.Errorf("the live role frame of %+v: %v", item, err)
			return
		}
	}
}

// paddedEnvelope is envelopeBody's envelope of seq with a payload of pad bytes.
func paddedEnvelope(t *testing.T, seq uint64, pad int) []byte {
	t.Helper()
	body, err := json.Marshal(listenerwire.Envelope{
		EventID:        fmt.Sprintf("event-%d", seq),
		Source:         "agent",
		SourceEventID:  fmt.Sprintf("source-%d", seq),
		Topic:          originTopic,
		DedupeKey:      fmt.Sprintf("dedupe-%d", seq),
		IssuedAt:       t0.Unix(),
		PayloadSummary: fmt.Sprintf("message %d", seq),
		TraceID:        "trace",
		Payload:        strings.Repeat("x", pad),
	})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// sizedCopy is copy seq of predecessor pred whose catch-up frame, in a page whose last frame is
// pred, the role service measures at size bytes: its body is an envelope padded to reach it.
func (svc *roleService) sizedCopy(seq, pred uint64, size int) stored {
	svc.t.Helper()
	svc.mu.Lock()
	stream := svc.stream
	svc.mu.Unlock()
	item := roleCopy(seq, pred)
	measure := func(pad int) int {
		svc.t.Helper()
		item.body = paddedEnvelope(svc.t, seq, pad)
		msg, err := svc.frame(native.ServiceFrame{Kind: native.FrameKindCatchup, RequestID: strings.Repeat("0", 32), LastSequence: pred}, item, stream)
		if err != nil {
			svc.t.Fatal(err)
		}
		n, err := serviceFrameBytes(msg)
		if err != nil {
			svc.t.Fatal(err)
		}
		return n
	}
	pad := 1 + size - measure(1)
	if got := measure(pad); got != size {
		svc.t.Fatalf("copy %d measures %d bytes, want %d", seq, got, size)
	}
	return item
}

// requests is the ordered role reads the stand-in took, in order.
func (svc *roleService) requests() []native.RoleCatchupRequest {
	var out []native.RoleCatchupRequest
	for _, c := range svc.reads.all() {
		out = append(out, c.req)
	}
	return out
}

// servedPages waits until the stand-in has answered n role reads, and returns them in order.
func (svc *roleService) servedPages(n int) []servedPage {
	svc.t.Helper()
	return awaitRecorded(svc.t, fmt.Sprintf("%d role reads answered", n), svc.pages, func(all []servedPage) ([]servedPage, bool) {
		return all, len(all) >= n
	})
}

// positionsOf is each request's requested position, in order.
func positionsOf(reqs []native.RoleCatchupRequest) []uint64 {
	var out []uint64
	for _, req := range reqs {
		out = append(out, req.Position)
	}
	return out
}

// wantBounds requires each of reqs to carry the frame bound frames and the byte bound bytes, at
// most capacity less reserve bytes.
func wantBounds(t *testing.T, reqs []native.RoleCatchupRequest, frames int, bytes int64, capacity, reserve int) {
	t.Helper()
	for i, req := range reqs {
		if req.MaxFrames != frames || req.MaxBytes != bytes || req.MaxBytes > int64(capacity-reserve) {
			t.Fatalf("role read %d bounds its page by %d frames and %d bytes, want %d frames and %d bytes, at most the buffer's %d bytes less the reserve's %d", i+1, req.MaxFrames, req.MaxBytes, frames, bytes, capacity, reserve)
		}
	}
}

// settle waits until the stand-in has taken at least n role reads and the session's read of its
// role mailbox has ended, until it has taken more than n, or until the session's clock holds a
// deadline Periods.Retry after a moment from since on, as a page that asks again from where the
// last one started waits, or as a request that failed waits, which the held clock does not reach.
// It returns the mailbox's view.
func (r *roleLive) settle(what string, n int, since time.Time) nativeclient.RoleView {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (nativeclient.RoleView, bool) {
		v := r.roleView()
		reads := len(r.svc.reads.all())
		waiting := len(armedBetween(r.clock.Armed(), since.Add(sessionPeriods.Retry), r.clock.Now().Add(sessionPeriods.Retry))) > 0
		return v, waiting || reads > n || (reads == n && !v.Reading)
	})
}

// overflows is the detail of each CountBufferOverflow the session made.
func (r *roleLive) overflows() []string {
	var out []string
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountBufferOverflow {
			out = append(out, c.Detail)
		}
	}
	return out
}

// go-v-role-pages case 1 on real NATS, first run: the holder's position 10 is below a role backlog
// of three pages, 250 stored copies with a retention gap (110, 130] between pages one and two, the
// frame bound at 100 frames, the live buffer at 120 frames and the reserve at 20. The stand-in
// pushes one live role frame of the mailbox, stored above the backlog's tail 280, during each of
// the first two requests, and 25 during the third, more than the reserve holds beside the two that
// wait. The library asks from 10, then from each page's last_seq, 110 and 230, and then from 300,
// its released head once the live frames that waited were released after the third page; that
// fourth page brings the 7 live frames the reserve discarded. The session's start is a hold, whose
// read asks once more, from 307, and ends on that answer, which brings no frame. Each request
// carries both bounds; the host gets nothing of a page before its answer, and every copy once in
// stored order with the retention gap before 131. Catches: a library that ignores the page bound,
// gives the host a copy of a page before the answer, lets a live frame displace a page's frame or
// restarts the read when one is discarded (either asks again from where the third page started,
// which waits for a clock the case never moves), or ends a hold's read before a page brings no
// frame.
func TestGoVRolePagesCase1ABacklogOfThreePagesIsReadPageByPagePastEveryDiscardedLiveFrame(t *testing.T) {
	t.Parallel()
	b := nativeclient.RoleBuffer{Frames: 120, Bytes: 4 << 20, PageFrames: 100, PageBytes: 2 << 20, ReserveFrames: 20, ReserveBytes: 2 << 20}
	r := startRoleSession(t, liveHeldRole(1, 7, 10), roleBufferOf(b), func(svc *roleService) {
		svc.items = append(copyChain(11, 110, 10), copyChain(131, 280, 130)...)
		svc.gaps = []native.FrameGap{rangeGap(110, 130)}
		svc.holdReads = true
	})
	// shown is how many copies and gaps the host had been shown when the stand-in took the page it
	// serves: the session asks for a page only once the host has answered all it was given.
	shown := 0
	r.svc.set(func(svc *roleService) {
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			var live []stored
			switch n {
			case 1:
				live = copyChain(281, 281, 280)
			case 2:
				live = copyChain(282, 282, 281)
			case 3:
				live = copyChain(283, 307, 282)
			}
			svc.store(live...)
			svc.pushNow(live...)
			// The session takes the stand-in's frames in the order it sent them, so once this frame of
			// an older pair is counted, it has taken each frame of the page.
			svc.send(svc.roleFrameAt(roleCopy(1000, 999), svc.stream, 1, 6))
			r.countOf(nativeclient.CountWrongPair, n)
			if got := r.lines(false); len(got) != shown {
				t.Fatalf("the host was shown %q of page %d before its answer", got[shown:], n)
			}
		}
	})
	since := r.clock.Now()
	for n := 1; n <= 5; n++ {
		// Read 1 can come before the view shows the read. A later read stays unsent when the read
		// has ended or its next page would ask again from where the last one started, which waits
		// for a clock the case never moves; settle sees both.
		if n > 1 {
			if v := r.settle(fmt.Sprintf("role read %d", n), n-1, since); len(r.svc.reads.all()) < n {
				t.Fatalf("role view %+v after role reads %v: want role read %d, not a read that ended or waits to ask again from where a page started", v, positionsOf(r.svc.requests()), n)
			}
		}
		read := r.svc.read(n)
		shown = len(r.lines(false))
		r.svc.serve(read)
	}
	if v := r.awaitRole("the backlog's ordered read to end", func(v nativeclient.RoleView) bool { return !v.Reading }); v.Passed != 307 {
		t.Fatalf("role view %+v when the read ended, want the stored order passed through 307", v)
	}
	reqs := r.svc.requests()
	wantBounds(t, reqs, 100, 2<<20, b.Bytes, b.ReserveBytes)
	if got := positionsOf(reqs); !slices.Equal(got, []uint64{10, 110, 230, 300, 307}) {
		t.Fatalf("the role reads asked from %v, want 10, then each page's last_seq 110 and 230, then the released heads 300 and 307, each position once", got)
	}
	pages := r.svc.servedPages(5)
	var last []uint64
	for _, p := range pages {
		last = append(last, p.lastSeq)
	}
	if !slices.Equal(last, []uint64{110, 230, 282, 307, 307}) {
		t.Fatalf("the pages' last_seq were %v, want 110, 230, 282, 307 and 307", last)
	}
	r.wantShown(slices.Concat(copyLines(11, 110), []string{"gap retention (110,130]"}, copyLines(131, 307))...)
	r.wantRepeats()
	if got := r.overflows(); !slices.Equal(got, []string{"reserve", "reserve", "reserve", "reserve", "reserve", "reserve", "reserve"}) {
		t.Fatalf("the session discarded %q, want the 7 live frames past the reserve during the third page", got)
	}
	if !slices.Equal(pages[3].seqs, seqRange(301, 307)) || len(pages[4].seqs) != 0 {
		t.Fatalf("the fourth page brought %v and the fifth %v, want the discarded live frames 301 to 307, then no frame", pages[3].seqs, pages[4].seqs)
	}
}

// go-v-role-pages case 1 on real NATS, second run: the session starts holding the role at 10 with
// nothing stored above it, so its hold's read ends on its first answer, which brings no frame. The
// stand-in then stores the first run's backlog and pushes live copy 281, whose predecessor 280 is
// above the position, and that frame starts a read. The stand-in pushes live copy 282 during the
// read's second request and 283 to 307 during its third, as the first run does. The library asks
// from 10, 110 and 230, then from 300, its released head, whose page brings the 7 live frames the
// reserve discarded; once the stored order is passed through them, it ends the read with no further
// request, since the mailbox owes no read to its tail here. The pages, the host's order
// and the discards are the first run's. Catches: a library that ends the read at the tail it
// started from, or does not read on past a discarded live frame; either sends no fourth request.
func TestGoVRolePagesCase1AReadALiveFrameStartsEndsOncePastEveryDiscardedLiveFrame(t *testing.T) {
	t.Parallel()
	b := nativeclient.RoleBuffer{Frames: 120, Bytes: 4 << 20, PageFrames: 100, PageBytes: 2 << 20, ReserveFrames: 20, ReserveBytes: 2 << 20}
	r := startRoleSession(t, liveHeldRole(1, 7, 10), roleBufferOf(b), func(svc *roleService) { svc.holdReads = true })
	// shown is how many copies and gaps the host had been shown when the stand-in took the page it
	// serves: the session asks for a page only once the host has answered all it was given.
	shown := 0
	r.svc.set(func(svc *roleService) {
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			var live []stored
			switch n {
			case 3:
				live = copyChain(282, 282, 281)
			case 4:
				live = copyChain(283, 307, 282)
			}
			svc.store(live...)
			svc.pushNow(live...)
			// The session takes the stand-in's frames in the order it sent them, so once this frame of
			// an older pair is counted, it has taken each frame of the page.
			svc.send(svc.roleFrameAt(roleCopy(1000, 999), svc.stream, 1, 6))
			r.countOf(nativeclient.CountWrongPair, n)
			if got := r.lines(false); len(got) != shown {
				t.Fatalf("the host was shown %q of page %d before its answer", got[shown:], n)
			}
		}
	})
	since := r.clock.Now()
	r.svc.serve(r.svc.read(1))
	if v := r.settle("the hold's read to end", 1, since); v.Reading || len(r.svc.reads.all()) != 1 {
		t.Fatalf("role view %+v after role reads %v: want the hold's read from 10 ended on its answer, which brought no frame", v, positionsOf(r.svc.requests()))
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, r.svc.live)
	r.svc.set(func(svc *roleService) {
		svc.items = append(copyChain(11, 110, 10), copyChain(131, 281, 130)...)
		svc.gaps = []native.FrameGap{rangeGap(110, 130)}
	})
	r.svc.push(roleCopy(281, 280))
	for n := 2; n <= 5; n++ {
		// Read 2, the first of the read live copy 281 starts, can come before the view shows that
		// read. A later read stays unsent when the read has ended or waits to ask again from where
		// the last page started; settle sees both.
		if n > 2 {
			if v := r.settle(fmt.Sprintf("role read %d", n), n-1, since); len(r.svc.reads.all()) < n {
				t.Fatalf("role view %+v after role reads %v: want role read %d, not a read that ended or waits to ask again from where a page started", v, positionsOf(r.svc.requests()), n)
			}
		}
		read := r.svc.read(n)
		shown = len(r.lines(false))
		r.svc.serve(read)
	}
	if v := r.settle("the read past the last discarded live frame to end", 5, since); v.Reading || v.Passed != 307 {
		t.Fatalf("role view %+v after role reads %v: want the read ended with the stored order passed through 307", v, positionsOf(r.svc.requests()))
	}
	wantBounds(t, r.svc.requests(), 100, 2<<20, b.Bytes, b.ReserveBytes)
	reqs := r.svc.requests()[1:]
	if got := positionsOf(reqs); !slices.Equal(got, []uint64{10, 110, 230, 300}) {
		t.Fatalf("after the hold's read, the role reads asked from %v, want 10, then each page's last_seq 110 and 230, then the released head 300, each position once and none once the read passed 307", got)
	}
	all := r.svc.servedPages(5)
	if len(all[0].seqs) != 0 {
		t.Fatalf("the hold's page brought %v, want no frame", all[0].seqs)
	}
	pages := all[1:]
	var last []uint64
	for _, p := range pages {
		last = append(last, p.lastSeq)
	}
	if !slices.Equal(last, []uint64{110, 230, 282, 307}) {
		t.Fatalf("the pages' last_seq were %v, want 110, 230, 282 and 307", last)
	}
	r.wantShown(slices.Concat(copyLines(11, 110), []string{"gap retention (110,130]"}, copyLines(131, 307))...)
	r.wantRepeats()
	if got := r.overflows(); !slices.Equal(got, []string{"reserve", "reserve", "reserve", "reserve", "reserve", "reserve", "reserve"}) {
		t.Fatalf("the session discarded %q, want the 7 live frames past the reserve during the third page", got)
	}
	if !slices.Equal(pages[3].seqs, seqRange(301, 307)) {
		t.Fatalf("the fourth page brought %v, want the discarded live frames 301 to 307", pages[3].seqs)
	}
}

// go-v-role-pages case 2 on real NATS: the frame bound stays 100 and the byte bound is twice the
// largest role service frame, within the live buffer of three such frames less a reserve of one.
// The stand-in stores copies 11 to 30 whose catch-up frames it measures at 45,000 bytes each, but
// copy 20, at native.RoleServiceFrameMaxBytes, and pushes live copy 30. The library asks from 10, 14,
// 18, 21 and 25, each from the page's last_seq before it: the byte bound ends each page at four
// frames, or three with copy 20, which its page holds whole. Every page keeps within the byte bound,
// no frame overflows a buffer, and the host gets copies 11 to 30 in order. Catches: a library that
// sends no byte bound, or one larger than its buffer leaves for a page.
func TestGoVRolePagesCase2EachPageKeepsToTheByteBoundAndHoldsTheLargestFrameWhole(t *testing.T) {
	t.Parallel()
	b := nativeclient.RoleBuffer{Bytes: 3 * native.RoleServiceFrameMaxBytes, PageBytes: 2 * native.RoleServiceFrameMaxBytes, ReserveBytes: native.RoleServiceFrameMaxBytes}
	start := time.Now()
	r := startRoleSession(t, liveHeldRole(1, 7, 10), roleBufferOf(b))
	if v := r.settle("the first role read's end", 1, start); v.Reading || len(r.svc.reads.all()) != 1 {
		t.Fatalf("role view %+v after role reads %v: want the first role read sent and ended", v, positionsOf(r.svc.requests()))
	}
	r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, r.svc.live)
	var items []stored
	for seq := uint64(11); seq <= 30; seq++ {
		size := 45000
		if seq == 20 {
			size = native.RoleServiceFrameMaxBytes
		}
		items = append(items, r.svc.sizedCopy(seq, seq-1, size))
	}
	r.svc.set(func(svc *roleService) { svc.items = items })
	since := r.clock.Now()
	r.svc.push(items[len(items)-1])
	if v := r.settle("the byte-bounded read to end", 6, since); v.Reading {
		t.Fatalf("role view %+v after role reads %v: the read waits to ask again from where a page started", v, positionsOf(r.svc.requests()))
	}
	wantBounds(t, r.svc.requests(), native.StoredReadPageMaxItems, 2*native.RoleServiceFrameMaxBytes, b.Bytes, b.ReserveBytes)
	reqs := r.svc.requests()[1:]
	if got := positionsOf(reqs); !slices.Equal(got, []uint64{10, 14, 18, 21, 25}) {
		t.Fatalf("the role reads asked from %v, want 10, 14, 18, 21 and 25, each from the last page's last_seq", got)
	}
	want := [][]uint64{seqRange(11, 14), seqRange(15, 18), seqRange(19, 21), seqRange(22, 25), seqRange(26, 29)}
	for i, p := range r.svc.servedPages(6)[1:] {
		total := 0
		for _, size := range p.sizes {
			total += size
		}
		if !slices.Equal(p.seqs, want[i]) || int64(total) > p.req.MaxBytes || len(p.seqs) >= native.StoredReadPageMaxItems {
			t.Fatalf("page %d holds %v in %d bytes, want %v within %d bytes and fewer than %d frames", i+1, p.seqs, total, want[i], p.req.MaxBytes, native.StoredReadPageMaxItems)
		}
		if at := slices.Index(p.seqs, 20); at >= 0 && p.sizes[at] != native.RoleServiceFrameMaxBytes {
			t.Fatalf("page %d holds copy 20 at %d bytes, want the largest role service frame whole, %d bytes", i+1, p.sizes[at], native.RoleServiceFrameMaxBytes)
		}
	}
	r.wantShown(copyLines(11, 30)...)
	if got := r.overflows(); len(got) != 0 {
		t.Fatalf("the session discarded frames %q, want none", got)
	}
}

// go-v-role-pages case 3 on real NATS: past copies 11 to 110, whose page is the first, the role
// mailbox holds 100 expired markers, 211 to 310, for copies 111 to 210 that expired, and then copies
// 311 to 340; the stand-in pushes live copy 340. The second page holds that gap evidence alone. The
// request after it names that page's last_seq, 310, and gets copies 311 to 340, not the same page;
// the host gets copies 11 to 110, each expired gap in order, then copies 311 to 340. Catches: a
// library that asks again after a gap-only page from its last released copy, and gets the same page
// for ever.
func TestGoVRolePagesCase3TheRequestAfterAGapOnlyPageNamesItsLastSeq(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	items := copyChain(11, 110, 10)
	var gaps []string
	for seq, pred := uint64(211), uint64(110); seq <= 310; seq, pred = seq+1, seq {
		items = append(items, roleGap(seq, pred, native.GapKindExpired, seq-100))
		gaps = append(gaps, fmt.Sprintf("gap expired %d", seq-100))
	}
	items = append(items, copyChain(311, 340, 310)...)
	r.svc.set(func(svc *roleService) { svc.items = items })
	since := r.clock.Now()
	r.svc.push(items[len(items)-1])
	if v := r.settle("the read past the gap-only page to end", 4, since); v.Reading {
		t.Fatalf("role view %+v after role reads %v: the read waits to ask again from where a page started", v, positionsOf(r.svc.requests()))
	}
	reqs := r.svc.requests()[1:]
	wantBounds(t, reqs, nativeclient.DefaultRolePageFrames, nativeclient.DefaultRolePageBytes, nativeclient.DefaultBufferBytes, nativeclient.DefaultBufferBytes-nativeclient.DefaultRolePageBytes)
	pages := r.svc.servedPages(4)[1:]
	if got := positionsOf(reqs); !slices.Equal(got, []uint64{10, 110, 310}) || pages[1].lastSeq != 310 || !slices.Equal(pages[1].seqs, seqRange(211, 310)) {
		t.Fatalf("the role reads asked from %v, the second page held %v to last_seq %d; want reads from 10, 110 and the gap-only page's last_seq 310", got, pages[1].seqs, pages[1].lastSeq)
	}
	if !slices.Equal(pages[2].seqs, seqRange(311, 340)) {
		t.Fatalf("the page after the gap-only page held %v, want copies 311 to 340", pages[2].seqs)
	}
	r.wantShown(slices.Concat(copyLines(11, 110), gaps, copyLines(311, 340))...)
}

// go-v-role-pages case 3 on real NATS, second run: the session's hold owes the read, no live frame
// comes, and the role mailbox holds copies 11 to 110 at or below the project's expiry floor and 111
// to 160 above it. The first page's answer names the 100 expired gaps, frames 0 and last_seq 110.
// The library asks from 10, 110 and 160, and the host gets the 100 gaps, then the 50 copies.
// Catches: a library that ends a hold's read at a page with no frame, whatever its last_seq, so the
// 50 copies wait for a live frame.
func TestGoVRolePagesCase3AHoldsReadGoesOnPastAPageOfGapsAlone(t *testing.T) {
	t.Parallel()
	held := liveHeldRole(1, 7, 10)
	held.Claim.Projects[roleProject] = listenerwire.RoleClaimProject{HandledPosition: 10, ExpiryFloor: 110}
	r := startRoleSession(t, held, nil, func(svc *roleService) { svc.items, svc.floor = copyChain(11, 160, 10), 110 })
	var shown []string
	for seq := uint64(11); seq <= 110; seq++ {
		shown = append(shown, fmt.Sprintf("gap expired %d", seq))
	}
	r.wantOwedRead(1, append(shown, copyLines(111, 160)...), 10, 110, 160)
}

// startRefused starts a session of lr's context holding the role at position 10 with role buffer
// b, on real NATS, and returns Start's error.
func startRefused(t *testing.T, lr *liveRig, b nativeclient.RoleBuffer) error {
	t.Helper()
	user := lr.cluster.Session(t, liveSession, lr.ctx)
	s, err := nativeclient.Start(testwait.Context(t), nativeclient.SessionConfig{
		Session:    liveSession,
		Token:      liveToken,
		Topics:     []string{liveSendSubject},
		Activated:  true,
		Roles:      []nativeclient.HeldRole{liveHeldRole(1, 7, 10)},
		Servers:    lr.cluster.URLs(),
		Plan:       natsdial.Plan{DialBound: 10 * time.Second, PassBudget: 30 * time.Second, RedialWait: time.Second},
		NATS:       append(user.Options(t), nats.Name("nativeclient-"+t.Name())),
		Clock:      nativeclient.AdaptClock(lr.clock),
		Host:       lr.host,
		Presence:   native.Presence{ClientInstanceID: liveInstance, Plugin: "nativeclient-live", PluginVersion: "1"},
		Periods:    sessionPeriods,
		RoleBuffer: b,
	})
	if s != nil {
		t.Cleanup(func() { _ = s.Close() })
	}
	return err
}

// go-v-role-pages case 4 on real NATS: a session configured with a live buffer of 110 frames, less
// than its frame bound of 100 plus its reserve of 20, is refused at its start, and so is one whose
// byte bound is one byte smaller than the largest role service frame; the same session with a
// buffer of 120 frames starts. Catches: a library that starts with either configuration.
func TestGoVRolePagesCase4AStartRefusesABufferThatCannotHoldAPageBesideItsReserve(t *testing.T) {
	t.Parallel()
	lr := newLiveRig(t, true)
	lr.position()
	if err := startRefused(t, lr, nativeclient.RoleBuffer{Frames: 110, PageFrames: 100, ReserveFrames: 20}); err == nil || !strings.Contains(err.Error(), "smaller than its page bound") {
		t.Fatalf("the start with a live buffer of 110 frames, a page bound of 100 and a reserve of 20 = %v, want a refusal of the buffer", err)
	}
	if err := startRefused(t, lr, nativeclient.RoleBuffer{PageBytes: native.RoleServiceFrameMaxBytes - 1}); err == nil || !strings.Contains(err.Error(), "byte bound") {
		t.Fatalf("the start with a byte bound of %d = %v, want a refusal of the byte bound", native.RoleServiceFrameMaxBytes-1, err)
	}
	if err := startRefused(t, lr, nativeclient.RoleBuffer{Frames: 120, PageFrames: 100, ReserveFrames: 20}); err != nil {
		t.Fatalf("the start with a live buffer of 120 frames, a page bound of 100 and a reserve of 20: %v", err)
	}
}

// go-v-role-pages case 5 on real NATS, first run: at position 10 the stand-in stores copies 11, 12,
// 14 and 15, the expired copy 13 gone, and pushes live copy 15. The first page holds 11, 12, 14 and
// 15, and its answer leaves out 13's gap evidence; the next answer carries it. The library releases
// the page up to copy 14, asks again from its released head, 12, below that copy and not from the
// page's last_seq 15, and the host gets copies 11 and 12, the expired gap of 13, then copies 14 and
// 15. Catches: a library that asks again from last_seq, which skips copy 14 and its gap.
func TestGoVRolePagesCase5ACopyWhoseGapEvidenceTheAnswerLeftOutIsAskedForAgain(t *testing.T) {
	t.Parallel()
	r := newRoleLive(t, 10)
	items := []stored{roleCopy(11, 10), roleCopy(12, 11), roleCopy(14, 13), roleCopy(15, 14)}
	r.svc.set(func(svc *roleService) {
		svc.items = items
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			if n == 2 {
				svc.set(func(svc *roleService) { svc.gaps = []native.FrameGap{scalarGap(native.GapKindExpired, 13)} })
			}
		}
	})
	since := r.clock.Now()
	r.svc.push(items[len(items)-1])
	if v := r.settle("the read past copy 14 to end", 3, since); v.Reading {
		t.Fatalf("role view %+v after role reads %v: the read waits to ask again from where a page started", v, positionsOf(r.svc.requests()))
	}
	pages := r.svc.servedPages(3)[1:]
	if got := positionsOf(r.svc.requests()[1:]); !slices.Equal(got, []uint64{10, 12}) || pages[0].lastSeq != 15 {
		t.Fatalf("the role reads asked from %v after a first page to last_seq %d, want 10 and then the released head 12", got, pages[0].lastSeq)
	}
	r.wantShown("copy 11", "copy 12", "gap expired 13", "copy 14", "copy 15")
}

// go-v-role-pages case 5 on real NATS, second run: with a live buffer of 3 frames, a page bound of 3
// and no reserve, at position 10, the host answers wait for live copy 11, and live copies 12, 13,
// 14 and 16, whose predecessor 15 has expired, wait behind it until the full buffer discards them.
// Once the host takes copy 11 the library reads 12 to 14 in one page, and asks again from 14 past
// the discarded copy 16, the first frame of that page above 14; the stand-in stores 17 and 18 as the
// first page is read, so that page's last_seq, 18, is above both the tail the read started from and
// the last discarded frame. It leaves 15's gap evidence out of the first two answers from 14 and
// sends it in the third. Each request that repeats the last one's start goes only once the session's
// clock has moved Periods.Retry past the answer before it, and the host gets the expired gap of 15,
// then copy 16, from the third answer. Catches: a library that asks again from the same start at
// once, ends the read when an answer reaches the tail while its released head is below copy 16, or
// ends a read once no live frame waits, short of the last frame it discarded, 16.
func TestGoVRolePagesCase5ARepeatedStartWaitsItsRetryPeriodUntilTheEvidenceComes(t *testing.T) {
	t.Parallel()
	r := startRoleLiveWith(t, liveHeldRole(1, 7, 10), roleBufferOf(nativeclient.RoleBuffer{Frames: 3, PageFrames: 3}))
	held := append(copyChain(11, 14, 10), roleCopy(16, 15))
	r.svc.set(func(svc *roleService) {
		svc.items = held
		svc.during = func(n int, _ native.RoleCatchupRequest) {
			if n == 2 {
				svc.store(roleCopy(17, 16), roleCopy(18, 17))
			}
		}
	})
	r.host.down.Store(true)
	before := r.clock.Now()
	r.svc.push(held[0])
	awaitRecorded(t, "the host to answer wait for copy 11", r.host.answers, func(all []hostAnswer) (struct{}, bool) {
		return struct{}{}, slices.ContainsFunc(all, func(a hostAnswer) bool {
			return a.call.copy != nil && a.call.copy.MailboxSeq == 11 && a.outcome == nativeclient.HostWait
		})
	})
	r.svc.push(held[1:]...)
	r.countOf(nativeclient.CountBufferOverflow, 4)
	if got := r.overflows(); !slices.Equal(got, []string{"", "", "", ""}) {
		t.Fatalf("the session discarded %q, want the full buffer's 12, 13 and 14 with 16", got)
	}
	r.host.down.Store(false)
	since := r.fireWithin("copy 11's retry", before.Add(sessionPeriods.Retry), r.clock.Now().Add(sessionPeriods.Retry))

	// Each answer from 14 that leaves the evidence out holds the next request until the clock moves.
	for n := 3; n <= 4; n++ {
		v := r.settle(fmt.Sprintf("role read %d answered", n), n+1, since)
		if reqs := r.svc.requests(); len(reqs) != n || !v.Reading {
			t.Fatalf("after role read %d, role reads %v and role view %+v; want read %d from 14 waiting for its retry period", n, positionsOf(reqs), v, n+1)
		}
		if n == 4 {
			r.svc.set(func(svc *roleService) { svc.gaps = []native.FrameGap{scalarGap(native.GapKindExpired, 15)} })
		}
		since = r.fireWithin(fmt.Sprintf("role read %d's retry period", n+1), since.Add(sessionPeriods.Retry), r.clock.Now().Add(sessionPeriods.Retry))
	}
	if v := r.settle("the read past copy 16 to end", 5, since); v.Reading {
		t.Fatalf("role view %+v after role reads %v: the read waits to ask again from where a page started", v, positionsOf(r.svc.requests()))
	}
	if got := positionsOf(r.svc.requests()[1:]); !slices.Equal(got, []uint64{11, 14, 14, 14}) {
		t.Fatalf("the role reads asked from %v, want 11 and then three times from the released head 14", got)
	}
	if first := r.svc.servedPages(3)[2]; !slices.Equal(first.seqs, []uint64{16, 17, 18}) || first.lastSeq != 18 {
		t.Fatalf("the first page from 14 held %v to last_seq %d, want copy 16 first, to 18", first.seqs, first.lastSeq)
	}
	// Copy 11 went to the host twice: first while its authority was down, which it answered wait.
	r.wantShown("copy 11", "copy 11", "copy 12", "copy 13", "copy 14", "gap expired 15", "copy 16", "copy 17", "copy 18")
	if n := len(slices.DeleteFunc(r.counts.all(), func(c nativeclient.Count) bool { return c.Reason != nativeclient.CountPredecessorMissing })); n != 2 {
		t.Fatalf("the session counted %d pages that let the mailbox go no further, want the two answers without 15's evidence", n)
	}
}
