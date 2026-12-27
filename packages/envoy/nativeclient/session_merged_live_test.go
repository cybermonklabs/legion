//go:build natslive

package nativeclient_test

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The scope moves, watermark and retention-gap cases of libs-v-merged-view-go, which takes
// libs-v-merged-view-ts's cases, on the live rig (session_live_test.go): the real catch-up service
// on the three-server catch-up cluster applies the merged view's floors and filter, answers each
// registration with its first watermark and carries a retention gap on its first eligible copy's
// frame, or in its answer when it returns no such copy. The session's clock is held until the test
// moves it. The test plays fan-out: it stores each copy, as
// fan-out stores one, in the mailbox of each context fan-out would copy it to (liveRig.copyIn), and
// each new registration's marker in the new context's mailbox. Where a case judges what the host
// handled once by its digest record, the host is durableHost's stand-in, whose record lives outside
// every session and NATS server. What the session sent and was answered is read off its own
// connection (wireTap). A wait for the service's work moves the session's clock to each retry the
// session arms meanwhile (moveRetries), as the service answers a request unavailable when one of
// its own reads fails.

// gatedHost is a run of the host process over durableHost's record (standIn) whose answer for the
// copy of each event id gates names waits until the test closes that id's channel, or the session
// closes: a host slow to answer one copy it has shown and recorded.
type gatedHost struct {
	*standIn
	gates map[string]chan struct{}
}

func (g gatedHost) Handle(ctx context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
	outcome, err := g.standIn.Handle(ctx, c)
	if gate := g.gates[c.Envelope.EventID]; gate != nil {
		select {
		case <-gate:
		case <-ctx.Done():
			return nativeclient.HostWait, ctx.Err()
		}
	}
	return outcome, err
}

// mailOf is the peer session's nth publication to the session's own agent subject under project,
// from sequence n of the source stream "source-stream" (newPublication).
func mailOf(project string, n int) publication {
	p := newPublication(n)
	p.subject = contracts.AgentSubject(project, liveSession)
	return p
}

// viewOf waits until session s holds context ctx in a state holds reports true of, moving the
// session's clock to each retry it arms meanwhile (moveRetries), and returns that state.
func (r *liveRig) viewOf(s *nativeclient.Session, ctx, what string, holds func(nativeclient.ContextView) bool) nativeclient.ContextView {
	r.t.Helper()
	var got nativeclient.ContextView
	r.until(what, func() bool {
		v, ok := r.views(s)[ctx]
		got = v
		return ok && holds(v)
	})
	return got
}

// released waits until session s holds context ctx no more: its retirement had its final answer
// and its connection closed.
func (r *liveRig) released(s *nativeclient.Session, ctx, what string) {
	r.t.Helper()
	r.until(what, func() bool {
		_, held := r.views(s)[ctx]
		return !held
	})
}

// registered waits until session s holds context ctx registered under the identity it holds, and
// returns the registration's sequence.
func (r *liveRig) registered(s *nativeclient.Session, ctx string) uint64 {
	r.t.Helper()
	return r.viewOf(s, ctx, "context "+ctx+"'s registration in force", func(v nativeclient.ContextView) bool {
		return v.Registered && v.Held != ""
	}).RegistrationSeq
}

// gapLine is the line shown writes for a retention gap under the mailbox stream's identity now.
func (r *liveRig) gapLine() string {
	r.t.Helper()
	return "gap " + native.GapKindRetention + " " + r.writer.MailboxIdentity()
}

// settled waits until the session's clock holds no deadline within nativeclient.DefaultStoreAnswer
// of its present, moving it to each retry it arms meanwhile (moveRetries): no position write
// waits for its answer and no retry is due, so a test's long move of the clock ends no answer wait
// of a write whose answer is on its way.
func (r *liveRig) settled() {
	r.t.Helper()
	r.until("no answer wait or retry pending", func() bool {
		return len(armedBetween(r.clock.Armed(), time.Time{}, r.clock.Now().Add(nativeclient.DefaultStoreAnswer))) == 0
	})
}

// prefixOf is the reply prefix of the session's context ctx.
func prefixOf(t *testing.T, ctx string) string {
	t.Helper()
	prefix, err := native.SessionReplyPrefix(liveSession, ctx)
	if err != nil {
		t.Fatal(err)
	}
	return prefix
}

// libs-v-merged-view-go, the scope move "W{A,B} leaves B10 unread, O{A} handles A20, then
// N{A,B,C}" / "native merged views give the host every eligible copy, handled once by its digest
// record in mailbox stream order", with the mutant "Restoring the inherited source_seq skip loses
// B mail". A is INFRA, B DOCS and C OPS, and every copy comes from one source stream. The session
// starts in context W{DOCS,INFRA}, registers it and holds W1, a copy of source 1, with the host when
// B10, a copy of source 10, is stored in W's mailbox; it moves to O{INFRA} then, so W stops with B10
// unread. O's merged view excludes B10, whose project O's scope does not permit, and O handles
// A20, a copy of source 20 in its own mailbox. The session then moves to N{DOCS,INFRA,OPS}: N's
// merged view reads W's mailbox above W's floor, so the host gets B10, though its source is below
// O's source_seq 20, and does not get A20 again. The host was shown W1, A20 and B10 once each, and
// N's position names B10's source pair. Catches: a library that hands a new context the source_seq
// of the context it moves from and skips a copy at or below it, which loses B10.
func TestLibsVMergedViewMailOneContextLeftUnreadReachesTheHostAfterTwoMoves(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	w, o := contextOf(t, "DOCS", "INFRA"), r.ctx
	host := r.durableHost()
	first, b10, a20 := newPublication(1), mailOf("DOCS", 10), newPublication(20)
	firstSeq := r.copyIn(w, first, "")
	holding := make(chan struct{})
	token := liveToken
	token.Projects = []string{"DOCS", "INFRA"}
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Token = token
		cfg.Host = gatedHost{standIn: host.run(nil), gates: map[string]chan struct{}{"live-event-1": holding}}
	})
	r.hostShown(0, copyLine(firstSeq, 1))
	bSeq := r.copyIn(w, b10, "")
	if moved := r.moveTo(s, "INFRA"); moved != o {
		t.Fatalf("the move to INFRA named context %s, want %s", moved, o)
	}
	close(holding)
	r.released(s, w, "W retired")
	aSeq := r.copyIn(o, a20, "")
	r.hostShown(1, copyLine(aSeq, 20))
	if p := r.positionOf(o, "A20's write", func(p native.NativePosition) bool { return p.MailboxSeq == aSeq }); p.SourceStreamID != a20.source || p.SourceSeq != a20.sourceSeq {
		t.Fatalf("O's position after A20 is %s, want A20's source pair", writeLine(p))
	}

	n := r.moveTo(s, "DOCS", "INFRA", "OPS")
	r.viewOf(s, n, "N's merged read past B10", func(v nativeclient.ContextView) bool {
		return v.Registered && v.ReadSeq >= bSeq && !v.Reading
	})
	if calls, want := shown(r.host.calls.all()), []string{copyLine(firstSeq, 1), copyLine(aSeq, 20), copyLine(bSeq, 10)}; !slices.Equal(calls, want) {
		t.Fatalf("with N's merged read past B10 at %d the host was shown %q, want %q", bSeq, calls, want)
	}
	host.shownOnce(t, first, a20, b10)
	p := r.positionOf(n, "B10's write", func(p native.NativePosition) bool { return p.ReadSeq >= bSeq })
	if mailbox, err := native.SessionMailboxSubject(liveSession, n); err != nil || p.MailboxSubject != mailbox || p.MailboxSeq != 0 || p.SourceStreamID != b10.source || p.SourceSeq != b10.sourceSeq {
		t.Fatalf("N's position is %s, want its own mailbox at mailbox_seq 0 with B10's source pair %s/%d", writeLine(p), b10.source, b10.sourceSeq)
	}
}

// libs-v-merged-view-go, the scope move "O{A} to N{A,B} with B mail between N's cut and O's last
// handled copy" / "native merged views give the host every eligible copy, handled once by its
// digest record in mailbox stream order". A is INFRA and B DOCS. O handles A1 and holds A2, its
// last copy, with the host when the session moves to N{DOCS,INFRA}, which registers. Fan-out then
// stores N's registration marker and the mail published after N's cut: B3 in N's mailbox alone,
// and A4 in O's and in N's. N holds those live frames and hands the host none while O holds A2.
// Once O's write of A2 is durable N reads its merged view: O's mailbox above A2, then its own
// marker, its activation point, then B3 and its own copy of A4; O's copy of A4, a frame of another
// mailbox after the marker, is dropped and counted. The host was shown A1, A2, B3 and A4 once each,
// in that order, N's position is its own mailbox at A4, and O's stays at A2. Catches: a library
// that reads N's merged view before O's last write is durable, which hands the host A2 again; one
// that loses the B mail stored meanwhile; and one that reads O's copy of A4 after N's activation
// point, which hands the host A4 twice.
func TestLibsVMergedViewBMailStoredWhileTheOldContextHoldsItsLastCopyReachesTheHostOnceInOrder(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	a1, a2, b3, a4 := newPublication(1), newPublication(2), mailOf("DOCS", 3), newPublication(4)
	held := []uint64{r.copyIn(r.ctx, a1, ""), r.copyIn(r.ctx, a2, "")}
	holding := make(chan struct{})
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		cfg.Host = gatedHost{standIn: host.run(nil), gates: map[string]chan struct{}{"live-event-2": holding}}
	})
	r.hostShown(0, copyLine(held[0], 1), copyLine(held[1], 2))
	n := r.moveTo(s, "DOCS", "INFRA")
	marker := r.writer.RegistrationMarker(liveSession, n, r.registered(s, n))
	bSeq := r.copyIn(n, b3, "")
	oA4 := r.copyIn(r.ctx, a4, "")
	nA4 := r.copyIn(n, a4, "")
	r.viewOf(s, n, "N's live frames of its marker, B3 and A4 held", func(v nativeclient.ContextView) bool {
		return slices.Equal(v.Live, []uint64{marker, bSeq, nA4})
	})
	if calls := shown(r.host.calls.all()); len(calls) != len(held) {
		t.Fatalf("with O holding A2 the host was shown %q, want A1 and A2 alone", calls)
	}
	close(holding)

	r.viewOf(s, n, "N's merged read past its own copy of A4", func(v nativeclient.ContextView) bool {
		return v.Activated && v.MailboxSeq >= nA4 && !v.Reading
	})
	want := []string{copyLine(held[0], 1), copyLine(held[1], 2), copyLine(bSeq, 3), copyLine(nA4, 4)}
	if calls := shown(r.host.calls.all()); !slices.Equal(calls, want) {
		t.Fatalf("with N's read past A4 at %d the host was shown %q, want %q", nA4, calls, want)
	}
	host.shownOnce(t, a1, a2, b3, a4)
	if c := r.countOf(nativeclient.CountNotInView, 1); c.Context != n || c.Detail != r.mailbox {
		t.Fatalf("the session counted %+v, want N's drop of O's copy of A4 at %d, a frame of %s after its activation point", c, oA4, r.mailbox)
	}
	if p := r.positionOf(n, "N's write of A4", func(p native.NativePosition) bool { return p.MailboxSeq == nA4 }); p.ReadSeq < nA4 || p.SourceSeq != a4.sourceSeq {
		t.Fatalf("N's position is %s, want its own mailbox at A4 %d with A4's source", writeLine(p), nA4)
	}
	if p := r.positionOf(r.ctx, "O's position", func(native.NativePosition) bool { return true }); p.MailboxSeq != held[1] {
		t.Fatalf("O's position is %s, want A2 %d, the last copy O handled", writeLine(p), held[1])
	}
}

// libs-v-merged-view-go, the scope move "O with backlog before N's cut, whose retirement fails and
// is retried while live copies arrive" / "native merged views give the host every eligible copy,
// handled once by its digest record in mailbox stream order". O handles A1 and holds it with the
// host while A2 and A3, its backlog, are stored; the session moves to N{DOCS,INFRA}, which
// registers, and fan-out stores N's marker, B4 in N's mailbox and A5 in O's and N's. O's first
// retirement fails: the network loses it on its way (liveWire), as the real service fails a
// registered context's retirement only when it cannot read its stores. While that retirement waits
// for its answer, N reads O's backlog, its marker, B4 and its copy of A5, and B6, stored after the
// loss, reaches the host live; O is still held. Once the retirement's answer wait passes on the
// session's clock the retirement goes again, under a new request id, the real service retires O,
// and O's connection closes. The host was shown A1 to B6 once each, in stored order, before the
// retry. Catches: a library whose new context waits for the old one's retirement, so a failed
// retirement holds its mail; one that loses the old context's backlog; and one that never retires
// the old context again after a failed attempt.
func TestLibsVMergedViewTheOldContextsBacklogReachesTheHostWhileItsFailedRetirementIsRetried(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	a1, a2, a3, b4, a5, b6 := newPublication(1), newPublication(2), newPublication(3), mailOf("DOCS", 4), newPublication(5), mailOf("DOCS", 6)
	first := r.copyIn(r.ctx, a1, "")
	holding := make(chan struct{})
	wire := newLiveWire()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		wire.on(cfg)
		cfg.Host = gatedHost{standIn: host.run(nil), gates: map[string]chan struct{}{"live-event-1": holding}}
	})
	r.hostShown(0, copyLine(first, 1))
	backlog := []uint64{r.copyIn(r.ctx, a2, ""), r.copyIn(r.ctx, a3, "")}
	retire := serviceSubject(t, listenerwire.CatchupVerbRetire, r.ctx)
	lost := wire.loseNext(retire)
	n := r.moveTo(s, "DOCS", "INFRA")
	r.writer.RegistrationMarker(liveSession, n, r.registered(s, n))
	bSeq := r.copyIn(n, b4, "")
	r.copyIn(r.ctx, a5, "")
	nA5 := r.copyIn(n, a5, "")
	before := r.clock.Now()
	close(holding)
	testwait.Receive(t, "O's first retirement lost on its way", lost)

	r.hostShown(1, copyLine(backlog[0], 2), copyLine(backlog[1], 3), copyLine(bSeq, 4), copyLine(nA5, 5))
	b6Seq := r.copyIn(n, b6, "")
	r.hostShown(5, copyLine(b6Seq, 6))
	if _, held := r.views(s)[r.ctx]; !held {
		t.Fatal("the session dropped O before its failed retirement went again")
	}
	if sent := sentOn(wire.tap.carried.all(), retire); len(sent) != 1 {
		t.Fatalf("before its answer wait passed the session sent %d retirements of O, want the lost one", len(sent))
	}
	r.settled()
	retryAt := armedWithin(t, r.clock, "O's retirement's answer wait", before.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))
	r.clock.Set(retryAt)
	r.released(s, r.ctx, "O retired by its retry")
	if tail := r.tailOf(r.ctx); tail.Challenge == nil || tail.Challenge.Challenge.Reason != native.ContextChallengeRetired {
		t.Fatalf("O's tail answers %+v, want a retired challenge", tail)
	}
	sent := sentOn(wire.tap.carried.all(), retire)
	var ids []string
	for _, m := range sent {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](m.body)
		if err != nil {
			t.Fatalf("the session sent %q on %s, which is no retirement: %v", m.body, retire, err)
		}
		ids = append(ids, req.RequestID)
	}
	if len(ids) != 2 || ids[0] == ids[1] {
		t.Fatalf("the session sent the retirements %q of O, want the lost one and its retry under a new request id", ids)
	}
	if calls := shown(r.host.calls.all()); len(calls) != 6 {
		t.Fatalf("the host was shown %q, want each copy once", calls)
	}
	host.shownOnce(t, a1, a2, a3, b4, a5, b6)
}

// libs-v-merged-view-go, "N handles no live copy before read_seq reaches its registration marker
// and reads no other mailbox after it", with the mutant "Letting a live copy bypass the merged read
// before the marker delivers out of order". O handles A1 and the session moves to N{DOCS,INFRA},
// whose first merged read ends before fan-out has stored N's marker. Fan-out then stores, late, A2
// in O's mailbox, a copy of a source before N's cut, then N's marker and B3 in N's mailbox. The
// marker's live frame starts N's next merged read, which the proxy holds back: N holds the live
// frames of its marker and of B3 and hands the host nothing. Once the read goes on, the host gets
// A2, then B3. After the marker, A4 is stored in O's mailbox, where N's merged view would take it,
// and C5 in N's, whose republish the proxy loses; the heartbeat's tail check finds C5, and N reads
// its own mailbox from mailbox_seq: the host gets C5 and never A4. Catches: a library that hands
// the host a live copy, or takes its marker, before its merged read reaches the marker, which
// activates N on the live marker and loses A2; and one that reads another mailbox after its
// activation point, which hands the host A4.
func TestLibsVMergedViewTheNewContextHandsNoLiveCopyBeforeItsMarkerAndReadsNoOtherMailboxAfter(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	host := r.durableHost()
	a1, a2, b3, a4, c5 := newPublication(1), newPublication(2), mailOf("DOCS", 3), newPublication(4), mailOf("DOCS", 5)
	first := r.copyIn(r.ctx, a1, "")
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = host.run(nil)
	})
	r.hostShown(0, copyLine(first, 1))
	n := r.moveTo(s, "DOCS", "INFRA")
	v := r.viewOf(s, n, "N's first merged read ended", func(v nativeclient.ContextView) bool {
		return v.Registered && v.ReadSeq >= first && !v.Reading
	})
	if v.Activated {
		t.Fatalf("N is %+v before fan-out stored its marker, want it short of its activation point", v)
	}
	r.released(s, r.ctx, "O retired")
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, n)
	held := proxy.Withhold(read, "")
	late := r.copyIn(r.ctx, a2, "")
	marker := r.writer.RegistrationMarker(liveSession, n, v.RegistrationSeq)
	bSeq := r.copyIn(n, b3, "")
	r.until("N's merged read held back, or a live copy handed", func() bool {
		select {
		case <-held.Held():
			return true
		default:
			return len(r.host.calls.all()) > 1
		}
	})
	if calls := shown(r.host.calls.all()); len(calls) != 1 {
		t.Fatalf("N handed the host %q before its merged read reached its marker at %d", calls[1:], marker)
	}
	r.viewOf(s, n, "N's live frames of its marker and B3 held", func(v nativeclient.ContextView) bool {
		return slices.Equal(v.Live, []uint64{marker, bSeq}) && !v.Activated
	})
	if calls := shown(r.host.calls.all()); len(calls) != 1 {
		t.Fatalf("N handed the host %q from its live frames before its marker", calls[1:])
	}
	held.Release()
	r.hostShown(1, copyLine(late, 2), copyLine(bSeq, 3))
	r.viewOf(s, n, "N activated at its marker, its read ended", func(v nativeclient.ContextView) bool {
		return v.Activated && v.MailboxSeq >= bSeq && !v.Reading
	})

	nLive, err := native.SessionLiveSubject(liveSession, n)
	if err != nil {
		t.Fatal(err)
	}
	// A republish keeps the stored copy's Nats-TTL, which no catch-up frame carries.
	proxy.WithholdServerMessage(nLive, native.HeaderNatsTTL+": ")
	after := r.copyIn(r.ctx, a4, "")
	cSeq := r.copyIn(n, c5, "")
	sentBefore := len(tap.requestsSent(t, read))
	r.settled()
	r.clock.Advance(sessionPeriods.Heartbeat)
	r.hostShown(3, copyLine(cSeq, 5))
	r.viewOf(s, n, "N's read past C5 ended", func(v nativeclient.ContextView) bool { return v.MailboxSeq >= cSeq && !v.Reading })
	if calls := shown(r.host.calls.all()); len(calls) != 4 {
		t.Fatalf("the host was shown %q, want A1, A2, B3 and C5 once each and never A4 at %d", calls, after)
	}
	requests := tap.requestsSent(t, read)[sentBefore:]
	if len(requests) == 0 {
		t.Fatal("N read nothing after the heartbeat, yet the host got C5")
	}
	for _, q := range requests {
		if q.MailboxSeq == nil || *q.MailboxSeq != bSeq || q.ReadSeq != nil {
			t.Fatalf("after its activation point N sent %q, want each a read of its own mailbox from mailbox_seq %d", requestLines(requests), bSeq)
		}
	}
	host.shownOnce(t, a1, a2, b3, c5)
}

// sourcePositionsIn is the path of each value reachable from v, through fields, elements, map
// entries and pointers, that holds one of the source positions: an integer equal to one of seqs, or
// a string or byte slice that names one of streams or the decimal text of one of seqs. A time.Time
// is read as a moment, which holds no source position.
func sourcePositionsIn(v reflect.Value, path string, seqs []uint64, streams []string) []string {
	holds := func(s string) bool {
		for _, stream := range streams {
			if strings.Contains(s, stream) {
				return true
			}
		}
		for _, seq := range seqs {
			if strings.Contains(s, strconv.FormatUint(seq, 10)) {
				return true
			}
		}
		return false
	}
	var found []string
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			found = sourcePositionsIn(v.Elem(), path, seqs, streams)
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return nil
		}
		for i := range v.NumField() {
			found = append(found, sourcePositionsIn(v.Field(i), path+"."+v.Type().Field(i).Name, seqs, streams)...)
		}
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			if holds(string(v.Bytes())) {
				found = append(found, path)
			}
			return found
		}
		for i := range v.Len() {
			found = append(found, sourcePositionsIn(v.Index(i), fmt.Sprintf("%s[%d]", path, i), seqs, streams)...)
		}
	case reflect.Map:
		for it := v.MapRange(); it.Next(); {
			found = append(found, sourcePositionsIn(it.Key(), path+"{key}", seqs, streams)...)
			found = append(found, sourcePositionsIn(it.Value(), fmt.Sprintf("%s[%v]", path, it.Key()), seqs, streams)...)
		}
	case reflect.String:
		if holds(v.String()) {
			found = append(found, path)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if n := v.Int(); n >= 0 && slices.Contains(seqs, uint64(n)) {
			found = append(found, path)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		if slices.Contains(seqs, v.Uint()) {
			found = append(found, path)
		}
	}
	return found
}

// libs-v-merged-view-go, the move "to the legacy path from two contexts that handled different
// sources, with retained unread legacy mail below both native source positions" / "the library
// gives its host no native source position of either context as a resume hint, and no native
// position by which retained legacy mail could be filtered", with the mutant "gives its host either
// context's native source_seq as a resume hint on the move to the legacy path". The library has no
// legacy transport: the retained-start replay and the delivery of the legacy mail are the move
// tool's and the listener's, and this test proves neither. O handles a copy of source 7,000,001 of
// source-legacy-o, the session moves to N, which handles a copy of source 8,000,002 of
// source-legacy-n, and ENVOY_NOTIFICATIONS holds legacy mail on the session's legacy subject at
// sequences below both. The session then ends, as a host ends it to move to the legacy path. Each
// copy names its own source place in Copy.Source, by which the host files its record of that
// message, and no other value the host was handed, a gap, a control, a start's saved source place or
// the end's report among them, holds either source stream or either source sequence, though each
// context's position record names its own. The host was shown nothing of the legacy mail. Catches: a
// library that hands its host a native source position at the end or outside the copy it belongs to,
// which a move tool would take as the legacy resume hint or filter, and which skips the earlier
// unread legacy mail.
func TestLibsVMergedViewTheMoveToTheLegacyPathHandsTheHostNoNativeSourcePosition(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	po, pn := newPublication(1), newPublication(2)
	po.source, po.sourceSeq = "source-legacy-o", 7_000_001
	pn.source, pn.sourceSeq = "source-legacy-n", 8_000_002
	for i := range 2 {
		r.writer.Notification(contracts.LegacyAgentSubject(liveSession), r.envelope(100+i))
	}
	oSeq := r.copyIn(r.ctx, po, "")
	s := r.start(r.cluster.URLs(), "nativeclient-"+t.Name())
	r.hostShown(0, copyLine(oSeq, 1))
	r.positionOf(r.ctx, "O's copy handled", func(p native.NativePosition) bool {
		return p.SourceStreamID == po.source && p.SourceSeq == po.sourceSeq
	})
	n := r.moveTo(s, "DOCS", "INFRA")
	nSeq := r.copyIn(n, pn, "")
	r.hostShown(1, copyLine(nSeq, 2))
	r.positionOf(n, "N's copy handled", func(p native.NativePosition) bool {
		return p.SourceStreamID == pn.source && p.SourceSeq == pn.sourceSeq
	})
	r.released(s, r.ctx, "O retired")

	report := endedWell(t, testwait.Receive(t, "the session's end, the move to the legacy path", endOf(t, s)))
	if len(report.Retirements) != 1 || report.Retirements[0].Context != n || report.Retirements[0].Result == nil {
		t.Fatalf("the end reported %+v, want N's retirement", report.Retirements)
	}
	seqs, streams := []uint64{po.sourceSeq, pn.sourceSeq}, []string{po.source, pn.source}
	found := sourcePositionsIn(reflect.ValueOf(report), "EndReport", seqs, streams)
	calls := r.host.calls.all()
	own := map[uint64]nativeclient.SourcePlace{oSeq: {StreamID: po.source, Seq: po.sourceSeq}, nSeq: {StreamID: pn.source, Seq: pn.sourceSeq}}
	for i, c := range calls {
		if c.copy != nil {
			rest := *c.copy
			if want := own[rest.MailboxSeq]; rest.Source == nil || *rest.Source != want {
				t.Fatalf("host call %d gave copy %d with source place %+v, want its own, %+v", i, rest.MailboxSeq, rest.Source, want)
			}
			rest.Source = nil
			found = append(found, sourcePositionsIn(reflect.ValueOf(rest), fmt.Sprintf("host call %d: Copy", i), seqs, streams)...)
		}
		found = append(found, sourcePositionsIn(reflect.ValueOf(c.gap), fmt.Sprintf("host call %d: Gap", i), seqs, streams)...)
		found = append(found, sourcePositionsIn(reflect.ValueOf(c.control), fmt.Sprintf("host call %d: AgentStreamControl", i), seqs, streams)...)
	}
	for _, start := range r.host.sources.all() {
		found = append(found, sourcePositionsIn(reflect.ValueOf(start.source), "SavedSourcePlace of "+start.context, seqs, streams)...)
	}
	if len(found) > 0 {
		t.Fatalf("the host was handed a native source position of %q at %d or %d in %q", streams, po.sourceSeq, pn.sourceSeq, found)
	}
	if got := shown(calls); !slices.Equal(got, []string{copyLine(oSeq, 1), copyLine(nSeq, 2)}) {
		t.Fatalf("the host was shown %q, want O's and N's copies alone, nothing of the legacy mail", got)
	}
	if _, err := s.View(testwait.Context(t)); err == nil {
		t.Fatal("the ended session still answers View")
	}
}

// deliveredAnswer decodes, as an answer of type A, the message the server delivered to the session
// under prefix that answers request id, which matches reports; false while none has come.
func deliveredAnswer[A listenerwire.CatchupWireType](all []carried, prefix, id string, matches func(A) bool) (A, bool) {
	for _, m := range messagesOf(all, false) {
		if !strings.HasPrefix(m.subject, prefix+".") || !strings.Contains(string(m.body), id) {
			continue
		}
		if a, err := listenerwire.DecodeCatchup[A](m.body); err == nil && matches(a) {
			return a, true
		}
	}
	var none A
	return none, false
}

// readResult waits until a catch-up read the session sent on subject, from its fromth (from 0), is
// answered with a result under prefix, moving the session's clock to each retry it arms meanwhile,
// and returns the first such read's index, request and result: the real service answers a read
// unavailable when one of its own reads fails, and the session asks again.
func (r *liveRig) readResult(tap *wireTap, subject, prefix string, from int) (int, listenerwire.CatchupCatchupRequest, listenerwire.CatchupFramesResult) {
	r.t.Helper()
	var (
		at      int
		request listenerwire.CatchupCatchupRequest
		result  listenerwire.CatchupFramesResult
	)
	r.until(fmt.Sprintf("a catch-up read from the %dth on %s answered with a result", from, subject), func() bool {
		all := tap.carried.all()
		requests := catchupRequestsIn(r.t, all, subject)
		for i := from; i < len(requests); i++ {
			id := requests[i].RequestID
			a, ok := deliveredAnswer(all, prefix, id, func(a listenerwire.CatchupCatchupAnswer) bool { return a.RequestID == id })
			if ok && a.Result != nil {
				at, request, result = i, requests[i], *a.Result
				return true
			}
		}
		return false
	})
	return at, request, result
}

// tailResult waits until a tail check the session sent on subject, from its fromth (from 0), is
// answered with a result under prefix, moving the session's clock to each retry it arms meanwhile,
// and returns the first such result.
func (r *liveRig) tailResult(tap *wireTap, subject, prefix string, from int) listenerwire.CatchupTailResult {
	r.t.Helper()
	var result listenerwire.CatchupTailResult
	r.until(fmt.Sprintf("a tail check from the %dth on %s answered with a result", from, subject), func() bool {
		all := tap.carried.all()
		sent := sentOn(all, subject)
		for _, m := range sent[min(from, len(sent)):] {
			request, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](m.body)
			if err != nil {
				r.t.Fatalf("the session sent %q on %s, which is no tail request: %v", m.body, subject, err)
			}
			a, ok := deliveredAnswer(all, prefix, request.RequestID, func(a listenerwire.CatchupTailAnswer) bool { return a.RequestID == request.RequestID })
			if ok && a.Result != nil {
				result = *a.Result
				return true
			}
		}
		return false
	})
	return result
}

// watermarkLine is a position write as one line: its outcome and its watermark.
func watermarkLine(p native.NativePosition) string {
	return fmt.Sprintf("%s, watermark %d at %s", p.Outcome, p.AccountedSeq, p.AccountedAt.UTC().Format(time.RFC3339Nano))
}

// The heartbeat of the session of the watermark cases, and how far the catch-up service's clock
// stands ahead of the session's, so no moment of the session's clock is one the service gives.
const (
	watermarkBeat = 35 * time.Minute
	serviceAhead  = 3 * time.Hour
)

// libs-v-merged-view-go, the watermark cases "a fully accounted read, an empty heartbeat tail check
// included, sets accounted_seq to L and accounted_at to the returned time" and "two fully accounted
// reads within an hour write the watermark once", with the mutants "writes it on every read" and
// "stamps accounted_at from the host clock". The real service's clock stands three hours ahead of
// the session's, and the context's watermark two hours behind the session's when it starts. The
// session's first read is fully accounted: its end writes the watermark at the read's tail L, at
// the time the read's answer returned. The first heartbeat, 35 minutes on, is an empty tail check,
// fully accounted too, within the hour of the watermark: the session writes nothing. The second,
// 70 minutes on, is past that hour: the session writes the watermark at L, at the time the tail
// check's answer returned. Its writes after the start's confirmation are copy 1's receipt and the
// two watermarks, in that order. Catches: a library that moves the watermark at every fully
// accounted read, which writes one more position at the first heartbeat, and one that stamps the
// watermark from its own clock, which a retention decision of the service would misread by the
// skew between the clocks.
func TestLibsVMergedViewTheWatermarkTakesTheServicesTimeAndMovesAtMostOnceAnHour(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) {
		cfg.Now = func() time.Time { return r.clock.Now().Add(serviceAhead) }
	})
	r.position()
	old := r.clock.Now().Add(-2 * time.Hour).UTC().Truncate(time.Millisecond)
	r.storePosition(native.NativePosition{MailboxSeq: r.marker, ReadSeq: r.marker, AccountedAt: old, Outcome: native.OutcomeAccounted, Activated: true})
	first := r.store(1)
	tap := newWireTap()
	before := r.clock.Now()
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Periods.Heartbeat = watermarkBeat
		cfg.PresencePeriod = recordsPresence
	})
	r.hostShown(0, copyLine(first, 1))
	_, _, prefix := r.subjects()
	_, _, read := r.readResult(tap, serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), prefix, 0)
	moved := r.positionOf(r.ctx, "the read's watermark written", func(p native.NativePosition) bool { return !p.AccountedAt.Equal(old) })
	if moved.AccountedSeq != read.TailSeq || !moved.AccountedAt.Equal(read.TailAt) {
		t.Fatalf("after the read the position is %s, want the watermark at the read's tail %d at its returned time %s", watermarkLine(moved), read.TailSeq, read.TailAt.Format(time.RFC3339Nano))
	}

	tail := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
	r.settled()
	beat := armedWithin(t, r.clock, "the first heartbeat", before.Add(watermarkBeat), r.clock.Now().Add(watermarkBeat))
	checks := len(sentOn(tap.carried.all(), tail))
	r.advanceTo(beat)
	quiet := r.tailResult(tap, tail, prefix, checks)
	if quiet.TailSeq != read.TailSeq || quiet.TailAt.Before(read.TailAt) || !quiet.TailAt.Before(read.TailAt.Add(time.Hour)) {
		t.Fatalf("the first heartbeat's tail check was answered %+v, want the tail %d within the hour after %s", quiet, read.TailSeq, read.TailAt.Format(time.RFC3339Nano))
	}
	// The answer is taken once its wait R is no longer armed.
	testwait.Until(t, "the first heartbeat's tail answer taken", func() ([]time.Time, bool) {
		due := armedBetween(r.clock.Armed(), beat.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))
		return due, len(due) == 0
	})
	second := armedWithin(t, r.clock, "the second heartbeat", beat.Add(watermarkBeat), r.clock.Now().Add(watermarkBeat))
	checks = len(sentOn(tap.carried.all(), tail))
	r.settled()
	r.clock.Set(second)
	late := r.tailResult(tap, tail, prefix, checks)
	if late.TailAt.Before(read.TailAt.Add(time.Hour)) {
		t.Fatalf("the second heartbeat's tail check was answered %+v, want a time an hour or more after %s", late, read.TailAt.Format(time.RFC3339Nano))
	}
	again := r.positionOf(r.ctx, "the second heartbeat's watermark written", func(p native.NativePosition) bool { return !p.AccountedAt.Equal(moved.AccountedAt) })
	if again.AccountedSeq != late.TailSeq || !again.AccountedAt.Equal(late.TailAt) || again.Outcome != native.OutcomeAccounted {
		t.Fatalf("after the second heartbeat the position is %s, want accounted, the watermark at its tail %d at its returned time %s", watermarkLine(again), late.TailSeq, late.TailAt.Format(time.RFC3339Nano))
	}
	var got []string
	for _, p := range positionsWritten(t, tap.carried.all(), r.ctx) {
		got = append(got, watermarkLine(p))
	}
	receipt := native.NativePosition{Outcome: native.OutcomeHandled, AccountedAt: old}
	want := []string{watermarkLine(receipt), watermarkLine(moved), watermarkLine(again)}
	if len(got) != len(want)+1 || !slices.Equal(got[1:], want) {
		t.Fatalf("the session wrote\n%s\nwant the start's confirmation, then\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// libs-v-merged-view-go, the watermark case "two fully accounted reads within an hour write the
// watermark once", on the catch-up read path, with the mutant "writes it on every read" at a read's
// end. The real service's clock stands three hours ahead of the session's, and the context's
// watermark two hours behind the session's when it starts. The context is short of its activation
// point, so the live frame of each copy stored in its mailbox starts a merged read. The first read,
// of copy 1, is fully accounted, and its end writes the watermark at its tail at its returned time.
// Thirty minutes on, copy 2's read is fully accounted too, within the hour of that watermark: the
// session writes copy 2's receipt and moves no watermark at the read's end. Seventy minutes after
// the first read, copy 3's read ends past that hour and writes the watermark at its tail at its
// returned time. After the start's confirmation the watermark the session's writes carry moves
// twice, each time in a write of outcome accounted: from the old one to the first read's, and from
// that to the third read's; every write between, copy 2's and copy 3's receipts and the repeats each
// copy's live frame adds once its read handled the copy, carries the first read's. Catches: a
// library that moves the watermark at the end of every fully accounted catch-up read, which writes
// the second read's.
func TestLibsVMergedViewTwoFullyAccountedCatchupReadsWithinAnHourWriteTheWatermarkOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) {
		cfg.Now = func() time.Time { return r.clock.Now().Add(serviceAhead) }
	})
	r.registeredPosition()
	old := r.clock.Now().Add(-2 * time.Hour).UTC().Truncate(time.Millisecond)
	r.storePosition(native.NativePosition{AccountedAt: old, Outcome: native.OutcomeRegistered})
	seqs := []uint64{r.store(1)}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Periods.Heartbeat = recordsBeat
		cfg.PresencePeriod = recordsPresence
	})
	r.hostShown(0, copyLine(seqs[0], 1))
	_, _, prefix := r.subjects()
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	at, _, first := r.readResult(tap, read, prefix, 0)
	moved := r.positionOf(r.ctx, "the first read's watermark written", func(p native.NativePosition) bool { return !p.AccountedAt.Equal(old) })
	if moved.AccountedSeq != first.TailSeq || !moved.AccountedAt.Equal(first.TailAt) {
		t.Fatalf("after the first read the position is %s, want the watermark at the read's tail %d at its returned time %s", watermarkLine(moved), first.TailSeq, first.TailAt.Format(time.RFC3339Nano))
	}
	r.awaitView(s, "the first read ended", func(v nativeclient.ContextView) bool { return !v.Reading && v.ReadSeq >= first.TailSeq })
	r.settled()
	firstAt := r.clock.Now()
	r.clock.Set(firstAt.Add(30 * time.Minute))

	seqs = append(seqs, r.store(2))
	r.hostShown(1, copyLine(seqs[1], 2))
	at, _, second := r.readResult(tap, read, prefix, at+1)
	if second.TailSeq != seqs[1] || !second.TailAt.After(first.TailAt) || !second.TailAt.Before(first.TailAt.Add(time.Hour)) {
		t.Fatalf("copy 2's read was answered %+v, want it fully accounted at copy %d within the hour after %s", second, seqs[1], first.TailAt.Format(time.RFC3339Nano))
	}
	r.awaitView(s, "copy 2's read ended", func(v nativeclient.ContextView) bool { return !v.Reading && v.ReadSeq >= seqs[1] })
	r.settled()
	r.clock.Set(firstAt.Add(70 * time.Minute))

	seqs = append(seqs, r.store(3))
	r.hostShown(2, copyLine(seqs[2], 3))
	_, _, third := r.readResult(tap, read, prefix, at+1)
	if third.TailSeq != seqs[2] || third.TailAt.Before(first.TailAt.Add(time.Hour)) {
		t.Fatalf("copy 3's read was answered %+v, want it fully accounted at copy %d an hour or more after %s", third, seqs[2], first.TailAt.Format(time.RFC3339Nano))
	}
	r.positionOf(r.ctx, "the third read's watermark written", func(p native.NativePosition) bool { return p.AccountedAt.Equal(third.TailAt) })
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	var got []string
	for i, p := range written[1:] {
		if i == 0 || p.AccountedSeq != written[i].AccountedSeq || !p.AccountedAt.Equal(written[i].AccountedAt) {
			got = append(got, watermarkLine(p))
		}
	}
	want := []string{
		watermarkLine(native.NativePosition{Outcome: native.OutcomeHandled, AccountedAt: old}),
		watermarkLine(native.NativePosition{Outcome: native.OutcomeAccounted, AccountedSeq: first.TailSeq, AccountedAt: first.TailAt}),
		watermarkLine(native.NativePosition{Outcome: native.OutcomeAccounted, AccountedSeq: third.TailSeq, AccountedAt: third.TailAt}),
	}
	if !slices.Equal(got, want) {
		t.Fatalf("after the start's confirmation the session's writes carried the watermarks\n%s\nwant copy 1's receipt, then\n%s", strings.Join(got, "\n"), strings.Join(want[1:], "\n"))
	}
}

// libs-v-merged-view-go, the watermark case "a read whose page ends on its byte budget leaves
// accounted_seq below the withheld eligible copy", with the mutant "advances the watermark past a
// withheld eligible copy". The context is short of its activation point, so its reads are merged
// reads, whose page holds at most the real service's byte budget: one source at
// ENVOY_NOTIFICATIONS' source limit, here 64 KiB. Its mailbox holds copies 1 and 2, each past half
// that budget, and its watermark is two hours old. The first read sends copy 1 and ends its page
// there, holding copy 2 back; its answer says so, with the tail at copy 2. The host holds copy 1
// until the session has taken that answer, and every position the session writes until copy 2 is
// handled keeps accounted_seq below copy 2. The next read, from read_seq at copy 1, brings copy 2,
// and its end moves the watermark to its tail. Catches: a library that moves the watermark to the
// tail of a read that ended on its page, past the copy the page held back, so a retention gap that
// takes that copy is never reported.
func TestLibsVMergedViewAReadWhosePageEndsOnItsByteBudgetLeavesTheWatermarkBelowTheWithheldCopy(t *testing.T) {
	t.Parallel()
	const sourceLimit = 64 << 10
	r := newLiveRig(t, false)
	stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
	if err != nil {
		t.Fatalf("open %s: %v", bus.Stream, err)
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read %s: %v", bus.Stream, err)
	}
	config := info.Config
	config.MaxMsgSize = sourceLimit
	if _, err := r.operator.UpdateStream(testwait.Context(t), config); err != nil {
		t.Fatalf("set %s's source limit: %v", bus.Stream, err)
	}
	catchuptest.Start(t, r.cluster)
	budget, err := native.StoredReadPageBudgetBytes(sourceLimit)
	if err != nil {
		t.Fatal(err)
	}
	r.registeredPosition()
	r.storePosition(native.NativePosition{AccountedAt: time.Now().Add(-2 * time.Hour).UTC(), Outcome: native.OutcomeRegistered})
	payload := strings.Repeat("x", int(budget)*6/10)
	large := func(n int) uint64 {
		p := newPublication(n)
		env := r.envelope(n)
		p.body = append(env[:len(env)-1:len(env)-1], []byte(`,"payload":"`+payload+`"}`)...)
		return r.copyIn(r.ctx, p, "")
	}
	seqs := []uint64{large(1), large(2)}
	holding := make(chan struct{})
	tap := newWireTap()
	before := r.clock.Now()
	r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
		cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-1": holding}}
	})
	r.hostShown(0, copyLine(seqs[0], 1))
	_, _, prefix := r.subjects()
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	paged, _, answer := r.readResult(tap, read, prefix, 0)
	if !answer.BoundEnded || answer.LastFrameSeq != seqs[0] || answer.TailSeq < seqs[1] {
		t.Fatalf("the first read was answered %+v, want its page ended at copy %d with copy %d held back below its tail", answer, seqs[0], seqs[1])
	}
	testwait.Until(t, "the first read's answer taken", func() ([]time.Time, bool) {
		due := armedBetween(r.clock.Armed(), before.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))
		return due, len(due) == 0
	})
	close(holding)
	r.hostShown(1, copyLine(seqs[1], 2))
	r.positionOf(r.ctx, "copy 2's receipt", func(p native.NativePosition) bool { return p.MailboxSeq == seqs[1] })
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	receipt := slices.IndexFunc(written, func(p native.NativePosition) bool {
		return p.MailboxSeq == seqs[1] && p.Outcome == native.OutcomeHandled
	})
	if receipt < 0 {
		t.Fatalf("the session wrote no receipt of copy %d among %d writes", seqs[1], len(written))
	}
	for _, p := range written[:receipt+1] {
		if p.AccountedSeq >= seqs[1] {
			t.Fatalf("up to copy %d's receipt the session wrote %s (%s), past the copy the page held back", seqs[1], watermarkLine(p), writeLine(p))
		}
	}
	if end := r.positionOf(r.ctx, "the read that took copy 2 ended", func(p native.NativePosition) bool { return p.AccountedSeq >= seqs[1] }); end.Outcome != native.OutcomeAccounted {
		t.Fatalf("the watermark moved past copy %d with %s, want the end of the read that handled it, written accounted", seqs[1], watermarkLine(end))
	}
	after := tap.requestsSent(t, read)[paged+1:]
	if len(after) == 0 {
		t.Fatal("the session sent no read after the one whose page ended, yet the host got copy 2")
	}
	for _, q := range after {
		if q.ReadSeq == nil || *q.ReadSeq != seqs[0] {
			t.Fatalf("after the read whose page ended the session sent %q, want each from read_seq %d", requestLines(after), seqs[0])
		}
	}
}

// libs-v-merged-view-go, the watermark cases "a scope change takes the first watermark its
// registration answer returns" and "a retried registration answer returns the same one", with the
// mutant "computes a first watermark of its own in place of the answer's". The session handles
// copy 1 in context O, whose watermark is the one its registration stood at, and moves to
// N{DOCS,INFRA}. The session's DOCS context, which no session here holds, registered before and
// holds a watermark an hour older than O's (earlierSibling). N has no head, so its first
// registration meets a challenge, and the registration that acknowledges it is the one that
// commits. The real service stores that registration and answers it with N's first watermark: the
// oldest of N's own captured tail and the earlier contexts' watermarks, so the DOCS context's, which
// is neither O's nor N's own. The proxy holds that answer back; once the registration's answer wait
// passes on the session's clock, the registration goes again, the same change under a new request
// id, and the service answers the retry with the same registration and the same watermark, which N
// takes: its one registered write names that watermark and the registration_seq and
// registration_stream of the commit answer. N's first read then moves the watermark to copy 1,
// stored more than an hour after it, and the late first answer, dropped and counted, leaves it
// there. Catches: a library that writes, on a scope change, a first watermark of its own, such as
// its captured tail or the watermark of the context it moves from, in place of the answer's, so the
// new context's first read reports no retention gap for mail another context never accounted for;
// and one that takes the late answer, which puts the answer's watermark back.
func TestLibsVMergedViewAScopeChangeTakesTheWatermarkItsRetriedRegistrationAnswerReturns(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.position()
	r.earlierSibling(time.Now().Add(-time.Hour).UTC())
	first := r.store(1)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), tap.on)
	r.hostShown(0, copyLine(first, 1))
	r.positionOf(r.ctx, "copy 1's write", func(p native.NativePosition) bool { return p.MailboxSeq == first })
	o := r.view(s, "O's watermark", func(nativeclient.ContextView) bool { return true })
	n := contextOf(t, "DOCS", "INFRA")
	register := serviceSubject(t, listenerwire.CatchupVerbRegister, n)
	acknowledging := func(all []carried) []wireMessage {
		var out []wireMessage
		for _, m := range sentOn(all, register) {
			if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](m.body); err == nil && req.Acknowledges != nil {
				out = append(out, m)
			}
		}
		return out
	}
	held := proxy.Withhold(register, `"acknowledges"`)
	before := r.clock.Now()
	r.moveTo(s, "DOCS", "INFRA")
	testwait.Receive(t, "N's acknowledging registration held back", held.Held())
	sent := awaitRecorded(t, "N's acknowledging registration on the session's wire", tap.carried, func(all []carried) ([]wireMessage, bool) {
		sent := acknowledging(all)
		return sent, len(sent) > 0
	})[0]
	lost := proxy.WithholdServerMessage(sent.reply, "")
	held.Release()
	testwait.Receive(t, "N's registration's answer held back", lost.Held())
	var retryAt time.Time
	testwait.Until(t, "N's registration's answer wait the one deadline R on", func() ([]time.Time, bool) {
		due := armedBetween(r.clock.Armed(), before.Add(sessionPeriods.CatchupAnswer), r.clock.Now().Add(sessionPeriods.CatchupAnswer))
		if len(due) == 1 {
			retryAt = due[0]
		}
		return due, len(due) == 1
	})
	r.settled()
	r.clock.Set(retryAt)
	r.registered(s, n)
	// N's first read follows the registration at once and writes over its position, so its key holds
	// registered only for a moment; the session's wire keeps every write it sent.
	awaitRecorded(t, "N's registered position on the session's wire", tap.carried, func(all []carried) (struct{}, bool) {
		for _, p := range positionsWritten(t, all, n) {
			if p.Outcome == native.OutcomeRegistered {
				return struct{}{}, true
			}
		}
		return struct{}{}, false
	})
	// The first read follows the registration at once, and the late answer waits for its end, so a
	// library that took that answer would put the answer's watermark back over the read's.
	afterRead := r.viewOf(s, n, "the end of N's first read", func(v nativeclient.ContextView) bool { return v.ReadSeq >= first && !v.Reading })
	// Answers of attempts the acknowledging registration replaced can be counted before it; the
	// late answer is the next.
	unmatched := 0
	for _, c := range r.counts.all() {
		if c.Reason == nativeclient.CountReplyUnmatched {
			unmatched++
		}
	}
	lost.Release()
	if c := r.countOf(nativeclient.CountReplyUnmatched, unmatched+1); c.Detail != sent.reply {
		t.Fatalf("the session counted %q as a reply naming no request, want the late answer's subject %s", c.Detail, sent.reply)
	}

	all := tap.carried.all()
	again := acknowledging(all)
	if len(again) != 2 {
		t.Fatalf("the session sent %d acknowledging registrations of N, want the first and its retry", len(again))
	}
	registration, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](again[0].body)
	if err != nil {
		t.Fatal(err)
	}
	retry, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](again[1].body)
	if err != nil {
		t.Fatal(err)
	}
	if retry.Change != registration.Change || retry.RequestID == registration.RequestID || retry.Scope != registration.Scope ||
		!slices.Equal(retry.Projects, registration.Projects) || !slices.Equal(retry.Topics, registration.Topics) {
		t.Fatalf("the retry went as %+v, want the registration %+v again, its change id under a new request id", retry, registration)
	}
	answers := append(registrationAnswers(all, prefixOf(t, n), registration.RequestID), registrationAnswers(all, prefixOf(t, n), retry.RequestID)...)
	if len(answers) != 2 || answers[0].Result == nil || answers[1].Result == nil {
		t.Fatalf("N's registration and its retry were answered %+v, want both admitted", answers)
	}
	a, retried := answers[0].Result, answers[1].Result
	if retried.Commit.RegistrationSeq != a.Commit.RegistrationSeq || retried.Commit.RegistrationStream != a.Commit.RegistrationStream ||
		retried.AccountedSeq != a.AccountedSeq || !retried.AccountedAt.Equal(a.AccountedAt) {
		t.Fatalf("the retry was answered %+v, want the first answer's registration and watermark %+v", retried, a)
	}
	if a.AccountedAt.IsZero() || (a.AccountedSeq == a.Commit.Watermark.Seq && a.AccountedAt.Equal(a.Commit.Watermark.At)) ||
		(a.AccountedSeq == o.AccountedSeq && a.AccountedAt.Equal(o.AccountedAt)) {
		t.Fatalf("N's registration was answered %+v: its first watermark is void, N's own tail or O's %d at %s, so the case cannot tell the answer's from one of the library's own", a, o.AccountedSeq, o.AccountedAt.Format(time.RFC3339Nano))
	}
	var registered []native.NativePosition
	for _, p := range positionsWritten(t, all, n) {
		if p.Outcome == native.OutcomeRegistered {
			registered = append(registered, p)
		}
	}
	if len(registered) != 1 || registered[0].RegistrationSeq != a.Commit.RegistrationSeq || registered[0].RegistrationStream != a.Commit.RegistrationStream ||
		registered[0].AccountedSeq != a.AccountedSeq || !registered[0].AccountedAt.Equal(a.AccountedAt) {
		t.Fatalf("N wrote the registered positions %+v, want one under registration %d of %s with the answer's watermark %d at %s",
			registered, a.Commit.RegistrationSeq, a.Commit.RegistrationStream, a.AccountedSeq, a.AccountedAt.Format(time.RFC3339Nano))
	}
	if v := r.viewOf(s, n, "N's view", func(nativeclient.ContextView) bool { return true }); v.RegistrationSeq != a.Commit.RegistrationSeq || v.AccountedSeq != afterRead.AccountedSeq || !v.AccountedAt.Equal(afterRead.AccountedAt) {
		t.Fatalf("after the late answer N's view is %+v, want registration %d with the watermark its first read left, %d at %s", v, a.Commit.RegistrationSeq, afterRead.AccountedSeq, afterRead.AccountedAt.Format(time.RFC3339Nano))
	}
}

// voidSibling stores the registration record of the session's context of a person's scope of
// DOCS, whose key holds no position, as a context that registered and broke off before its first
// write leaves it: the real service answers a later registration of the session with no first
// watermark, since a context whose mailbox the merged view reads has accounted for nothing. It
// returns the record's sequence.
func (r *liveRig) voidSibling() uint64 {
	r.t.Helper()
	return r.writer.ContextRecord(listenerwire.CatchupContextRecord{
		SessionID: liveSession, ContextID: contextOf(r.t, "DOCS"), Kind: listenerwire.CatchupContextRegistration, Change: id.New(),
		Scope: "person", Projects: []string{"DOCS"}, Topics: []string{contracts.AgentSubject("DOCS", liveSession)},
		MailboxStreamID: r.writer.MailboxIdentity(), TailSeq: r.writer.MailboxTail(), TailAt: time.Now(),
	})
}

// earlierSibling is voidSibling with the position the DOCS context wrote at its registration, under
// the mailbox stream's identity now and with the watermark 0 at at: the real service takes that
// watermark into the first watermark of a later registration of the session where it is the
// oldest.
func (r *liveRig) earlierSibling(at time.Time) {
	r.t.Helper()
	seq := r.voidSibling()
	revision := r.writer.Position(liveSession, contextOf(r.t, "DOCS"), native.NativePosition{
		MailboxStreamID: r.writer.MailboxIdentity(), RegistrationSeq: seq, RegistrationStream: r.writer.RegistrationStream(),
		AccountedAt: at, Outcome: native.OutcomeRegistered,
	})
	r.cluster.AwaitStreamStored(r.t, testnats.CatchupStoreAccount, positionsStream, 3, revision)
}

// registrationOn is the answer that admitted the session's registration of its context, read off
// its wire: a first registration meets a challenge, so the admission answers the registration that
// acknowledges it.
func (r *liveRig) registrationOn(tap *wireTap) listenerwire.CatchupRegisterResult {
	r.t.Helper()
	all := tap.carried.all()
	sent := sentOn(all, serviceSubject(r.t, listenerwire.CatchupVerbRegister, r.ctx))
	if len(sent) == 0 {
		r.t.Fatal("the session sent no registration")
	}
	_, _, prefix := r.subjects()
	var answers []registrationAnswer
	for _, m := range sent {
		registration, err := listenerwire.DecodeCatchup[listenerwire.CatchupRegisterRequest](m.body)
		if err != nil {
			r.t.Fatal(err)
		}
		answers = append(answers, registrationAnswers(all, prefix, registration.RequestID)...)
	}
	if len(answers) == 0 || answers[len(answers)-1].Result == nil {
		r.t.Fatalf("the registration was answered %+v, want its admission", answers)
	}
	return *answers[len(answers)-1].Result
}

// libs-v-merged-view-go, the watermark case "an answer with no accounted_at makes the first read
// report a retention gap" and the retention gap cases on the real service, which carries the gap
// on the first eligible copy's frame, or in the answer when no such copy was returned:
// "the read returns no copy above accounted_seq and carries the gap in its answer with first_seq
// L + 1" / "gets the answer's gap
// with first_seq L + 1. No receipt counter or mailbox_seq moves with it", with the mutants "one
// that reads a retention gap only from the answer" and "one that drops a gap carried in the
// answer". The context holds no position and registers as it connects; the session holds another
// context that accounted for nothing (voidSibling), so the real service answers the registration
// with no watermark, which the session's registered write names. Then:
//
//   - a copy above the watermark: the mailbox holds copies 1 and 2, and the proxy holds every
//     catch-up answer back. The first copy's frame carries the retention gap from copy 1. The host
//     sees that gap before copy 1; once the answers go on, copies 1 and 2 follow, with no second
//     gap, and the gap writes no position: the write after the registration's is copy 1's receipt,
//     at repeats 0;
//   - no copy above the watermark: the stream holds a copy of another session's alone, so the read
//     returns no copy, and its answer carries the gap with first_seq the captured stream tail + 1.
//     The host is shown that gap alone before the read's end is written, with mailbox_seq 0 and repeats 0.
//
// Catches: a library that takes the void watermark as no gap, which loses the mail retention took
// in silence; one that reports the gap only once the answer comes, after the copy whose frame came
// first; and one that drops the gap of an answer that returns no copy.
func TestLibsVMergedViewARegistrationAnswerWithNoWatermarkMakesTheFirstReadReportARetentionGap(t *testing.T) {
	t.Parallel()
	t.Run("a copy above the watermark", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.voidSibling()
		seqs := []uint64{r.store(1), r.store(2)}
		proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
		answers := proxy.WithholdServerMessage("", `"last_frame_seq"`)
		tap := newWireTap()
		s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			tap.on(cfg)
		})
		r.until("the host shown its first item", func() bool { return len(r.host.calls.all()) > 0 })
		if g := r.host.calls.all()[0].gap; g == nil || g.Kind != native.GapKindRetention || g.FirstSeq != seqs[0] {
			t.Fatalf("with the read's answer held back the host was shown %q first, want the retention gap from copy %d", shown(r.host.calls.all()), seqs[0])
		}
		testwait.Receive(t, "the read's answer held back", answers.Held())
		if a := r.registrationOn(tap); a.AccountedSeq != 0 || !a.AccountedAt.IsZero() {
			t.Fatalf("the registration was answered %+v, want no watermark", a)
		}
		answers.Release()
		r.hostShown(0, r.gapLine(), copyLine(seqs[0], 1), copyLine(seqs[1], 2))
		r.awaitView(s, "the read past copy 2 ended", func(v nativeclient.ContextView) bool { return v.ReadSeq >= seqs[1] && !v.Reading })
		if calls := shown(r.host.calls.all()); len(calls) != 3 {
			t.Fatalf("the host was shown %q, want the one gap, then each copy once", calls)
		}
		written := positionsWritten(t, tap.carried.all(), r.ctx)
		if len(written) < 2 || written[0].Outcome != native.OutcomeRegistered || written[0].AccountedSeq != 0 || !written[0].AccountedAt.IsZero() {
			t.Fatalf("the session wrote %+v, want its registration first, with no watermark", written)
		}
		if p := written[1]; p.Outcome != native.OutcomeHandled || p.MailboxSeq != seqs[0] || p.Repeats != 0 {
			t.Fatalf("after its registration the session wrote %s at repeats %d, want copy %d's receipt: the gap writes nothing", writeLine(p), p.Repeats, seqs[0])
		}
	})
	t.Run("no copy above the watermark", func(t *testing.T) {
		t.Parallel()
		r := newLiveRig(t, true)
		r.voidSibling()
		peerCtx, err := liveToken.ContextID(peerSession)
		if err != nil {
			t.Fatal(err)
		}
		captured := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: peerSession, ContextID: peerCtx, Data: r.envelope(50)})
		tap := newWireTap()
		r.startWith(r.cluster.URLs(), "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
			tap.on(cfg)
		})
		_, _, prefix := r.subjects()
		_, _, read := r.readResult(tap, serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), prefix, 0)
		if read.LastFrameSeq != 0 || read.Gap == nil || read.Gap.Kind != native.GapKindRetention || read.Gap.FirstSeq != captured+1 {
			t.Fatalf("the read was answered %+v, want no frame and the retention gap from captured stream tail %d plus one", read, captured)
		}
		end := r.positionOf(r.ctx, "the read's end written", func(p native.NativePosition) bool {
			return p.ReadSeq >= read.TailSeq && p.Outcome == native.OutcomeAccounted
		})
		calls := r.host.calls.all()
		if len(calls) != 1 || calls[0].gap == nil || calls[0].gap.Kind != native.GapKindRetention || calls[0].gap.FirstSeq != captured+1 {
			t.Fatalf("with the read's end written the host was shown %q, want the retention gap from captured stream tail %d plus one alone", shown(calls), captured)
		}
		if a := r.registrationOn(tap); a.AccountedSeq != 0 || !a.AccountedAt.IsZero() {
			t.Fatalf("the registration was answered %+v, want no watermark", a)
		}
		if end.MailboxSeq != 0 || end.Repeats != 0 {
			t.Fatalf("the read's end wrote %s at repeats %d, want mailbox_seq 0 and repeats 0: the gap moves neither", writeLine(end), end.Repeats)
		}
	})
}

// libs-v-merged-view-go, the third retention gap run: "the stand-in drops a frame after the
// gap-carrying frame, and the next read carries the gap again on its first such copy" / "in the
// third run gets the gap again before that read's first such copy. No receipt counter or
// mailbox_seq moves with it". The real service carries the gap on each read's first copy above
// accounted_seq. The registration is answered with no watermark (voidSibling), the mailbox holds
// copies 1, 2 and 3,
// and the proxy holds back the frames of copy 2 until the session has counted the chain break that
// frame 3 makes. The host is shown the retention gap, then copy 1; the session reads again from
// copy 1, that read's first copy carries the gap again from copy 2, and the host is shown the gap
// again, then copies 2 and 3. Neither gap writes a position: the writes after the
// registration's are the three receipts, at repeats 0. Catches: a library that reports a read's
// retention gap once across its attempts, which hides the gap the next read carries from a host
// that never had it before that read's first copy.
func TestLibsVMergedViewTheNextReadAfterALostFrameReportsTheRetentionGapAgain(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, true)
	r.voidSibling()
	seqs := []uint64{r.store(1), r.store(2), r.store(3)}
	live, _, prefix := r.subjects()
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	middle := proxy.WithholdServerMessage(live, frameOf(seqs[1]))
	tap := newWireTap()
	s := r.startWith([]string{proxy.URL()}, "nativeclient-"+t.Name(), func(cfg *nativeclient.SessionConfig) {
		tap.on(cfg)
	})
	var broken string
	r.until("the session to count a chain break", func() bool {
		for _, c := range r.counts.all() {
			if c.Reason == nativeclient.CountChainBreak {
				broken = c.Detail
				return true
			}
		}
		return false
	})
	middle.Release()
	r.hostShown(0, r.gapLine(), copyLine(seqs[0], 1), r.gapLine(), copyLine(seqs[1], 2), copyLine(seqs[2], 3))
	var firsts []uint64
	for _, c := range r.host.calls.all() {
		if c.gap != nil {
			firsts = append(firsts, c.gap.FirstSeq)
		}
	}
	if !slices.Equal(firsts, []uint64{seqs[0], seqs[1]}) {
		t.Fatalf("the host was shown retention gaps from %v, want from copy %d, then again from copy %d", firsts, seqs[0], seqs[1])
	}
	read := serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx)
	requests := tap.requestsSent(t, read)
	at := slices.IndexFunc(requests, func(q listenerwire.CatchupCatchupRequest) bool { return q.RequestID == broken })
	if at < 0 {
		t.Fatalf("the session counted the break of %q, which it never sent among %q", broken, requestLines(requests))
	}
	_, retry, again := r.readResult(tap, read, prefix, at+1)
	if again.Gap != nil {
		t.Fatalf("the read returning copies was answered with a gap %+v, want the gap on its first eligible copy's frame", again.Gap)
	}
	retried := retry.RequestID
	var gapKind, firstSeq string
	for _, msg := range messagesOf(tap.carried.all(), false) {
		if msg.subject == live && headerValue(msg.header, native.HeaderFrameRequest) == retried &&
			headerValue(msg.header, native.HeaderNatsSequence) == native.FormatSequence(seqs[1]) {
			gapKind = headerValue(msg.header, native.HeaderGapKind)
			firstSeq = headerValue(msg.header, native.HeaderGapFirstSeq)
			break
		}
	}
	if gapKind != native.GapKindRetention || firstSeq != native.FormatSequence(seqs[1]) {
		t.Fatalf("the retried read's first copy carries gap %q from %q, want retention from copy %d", gapKind, firstSeq, seqs[1])
	}
	r.awaitView(s, "the read past copy 3 ended", func(v nativeclient.ContextView) bool { return v.ReadSeq >= seqs[2] && !v.Reading })
	written := positionsWritten(t, tap.carried.all(), r.ctx)
	if len(written) < 4 || written[0].Outcome != native.OutcomeRegistered {
		t.Fatalf("the session wrote %+v, want its registration, then the three receipts", written)
	}
	for i, p := range written[1:4] {
		if p.Outcome != native.OutcomeHandled || p.MailboxSeq != seqs[i] || p.Repeats != 0 {
			t.Fatalf("after its registration the session wrote %s at repeats %d as its write %d, want copy %d's receipt at repeats 0: a gap writes nothing", writeLine(p), p.Repeats, i+1, seqs[i])
		}
	}
}
