//go:build natslive

package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
	"github.com/sjawhar/envoy/natscred"
)

const inheritedP = "ses_native_predecessor"
const inheritedP0 = "ses_native_predecessor_zero"

// inheritedContext is the context of predecessor sid under the session's token, whose mailbox holds
// that predecessor's copies.
func inheritedContext(t *testing.T, sid string) string {
	t.Helper()
	ctx, err := liveToken.ContextID(sid)
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

// inheritedChain makes the real service's chain reader link the session to each of predecessors in
// turn, each gone, so catch-up may send its direct mail.
func inheritedChain(chains *catchuptest.Chains, predecessors ...string) {
	rows := make([]catchup.ChainRow, 0, len(predecessors))
	successor := liveSession
	for _, pred := range predecessors {
		rows = append(rows, catchup.ChainRow{Successor: successor, Predecessor: pred, State: catchup.PredecessorGone, EffectiveEnd: time.Now().Add(time.Hour)})
		successor = pred
	}
	chains.Set(liveSession, rows...)
}

// inheritedRequests is each inherited read the session sent on tap for context ctx, decoded.
func inheritedRequests(t *testing.T, tap *wireTap, ctx string) []native.InheritedReadRequest {
	t.Helper()
	var out []native.InheritedReadRequest
	for _, msg := range sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbInherited, ctx)) {
		req, err := native.DecodeInheritedReadRequest(msg.body)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, req)
	}
	return out
}

// inheritedReports is the progress each inherited read and tail check on tap carried.
func inheritedReports(t *testing.T, tap *wireTap, ctx string) []native.ProgressReport {
	t.Helper()
	var out []native.ProgressReport
	for _, req := range inheritedRequests(t, tap, ctx) {
		out = append(out, req.Progress)
	}
	for _, msg := range sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbTail, ctx)) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](msg.body)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, inheritedTailProgress(req))
	}
	return out
}

// inheritedProgress is the predecessor progress key the real service holds for pred.
func inheritedProgress(t *testing.T, r *liveRig, pred string) listenerwire.CatchupPredecessorProgress {
	t.Helper()
	subject, err := native.PredecessorProgressKeySubject(liveSession, r.ctx, pred)
	if err != nil {
		t.Fatal(err)
	}
	msg, err := (&bus.Client{Conn: r.operator.Conn()}).LastBySubject(testwait.Context(t), positionsStream, subject)
	if errors.Is(err, bus.ErrNoMessage) {
		return listenerwire.CatchupPredecessorProgress{}
	}
	if err != nil {
		t.Fatal(err)
	}
	value, err := listenerwire.DecodeCatchup[listenerwire.CatchupPredecessorProgress](msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// inheritedNoNativeReceipts fails t when a position write on tap takes a predecessor copy as the
// context's own receipt, or the session writes a predecessor progress key.
func inheritedNoNativeReceipts(t *testing.T, r *liveRig, tap *wireTap) {
	t.Helper()
	for _, p := range positionsWritten(t, tap.carried.all(), r.ctx) {
		if p.MailboxSeq != r.marker || p.SourceSeq != 1 || p.SourceStreamID != "source-stream" || p.Outcome == native.OutcomeHandled || p.Outcome == native.OutcomeRefused || p.Outcome == native.OutcomeRepeat {
			t.Fatalf("predecessor entered native receipt: %+v", p)
		}
	}
	for _, msg := range messagesOf(tap.carried.all(), true) {
		if strings.HasPrefix(msg.subject, "$KV."+native.PositionsBucket+".p.") {
			t.Fatalf("library wrote predecessor progress key %s", msg.subject)
		}
	}
}

// inheritedTailReports moves the session to its next tail check and waits until the real service
// has stored pred's progress from the session's reports, which must be exactly seq.
func inheritedTailReports(t *testing.T, r *liveRig, tap *wireTap, pred string, seq uint64) {
	t.Helper()
	r.settled()
	r.clock.Advance(sessionPeriods.Heartbeat)
	var got uint64
	r.until("tail stores the handled predecessor progress", func() bool {
		got = inheritedProgress(t, r, pred).Progress
		return got >= seq
	})
	if got != seq {
		t.Fatalf("catch-up stored %s's progress %d from the session's reports, want %d", pred, got, seq)
	}
	want := native.ProgressReport{{Session: pred, LastSeq: seq}}
	if !slices.ContainsFunc(inheritedReports(t, tap, r.ctx), func(report native.ProgressReport) bool { return slices.Equal(report, want) }) {
		t.Fatalf("no request reported handled predecessor progress %v", want)
	}
}

type wireRead struct {
	inherited        bool
	request          native.InheritedReadRequest
	sent, answeredAt int
	refused          bool
	next             string
}

func readsOnWire(t *testing.T, tap *wireTap, ctx string) []wireRead {
	t.Helper()
	inherited, own := serviceSubject(t, listenerwire.CatchupVerbInherited, ctx), serviceSubject(t, listenerwire.CatchupVerbCatchup, ctx)
	var reads []wireRead
	at := map[string]int{}
	for i, e := range wireOrder(tap.carried.all()) {
		switch {
		case e.sent && e.subject == inherited:
			req, err := native.DecodeInheritedReadRequest(e.body)
			if err != nil {
				t.Fatal(err)
			}
			at[req.Request] = len(reads)
			reads = append(reads, wireRead{inherited: true, request: req, sent: i + 1})
		case e.sent && e.subject == own:
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](e.body)
			if err != nil {
				t.Fatal(err)
			}
			at[req.RequestID] = len(reads)
			reads = append(reads, wireRead{sent: i + 1})
		case !e.sent:
			if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](e.body); err == nil {
				if n, ok := at[answer.RequestID]; ok && reads[n].answeredAt == 0 {
					reads[n].answeredAt, reads[n].refused = i+1, answer.Refusal != nil
					if answer.Result != nil {
						reads[n].next = answer.Result.Next
					}
				}
			} else if answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](e.body); err == nil {
				if n, ok := at[answer.RequestID]; ok && reads[n].answeredAt == 0 {
					reads[n].answeredAt, reads[n].refused = i+1, answer.Refusal != nil
				}
			}
		}
	}
	return reads
}

func (w wireRead) answered() bool { return w.answeredAt != 0 && !w.refused }

func ownReadsWait(t *testing.T, reads []wireRead) {
	t.Helper()
	var last *wireRead
	for i, read := range reads {
		if read.inherited {
			last = &reads[i]
			continue
		}
		if last == nil || last.answeredAt == 0 || last.answeredAt > read.sent || !last.refused && last.next != "" {
			t.Fatalf("read %d, of the session's own mailbox, went before an inherited read that was still due: %+v", i, reads)
		}
		last = nil
	}
}

func (r *liveRig) inheritedPending(s *nativeclient.Session) bool {
	r.t.Helper()
	pending, err := nativeclient.InheritedPending(testwait.Context(r.t), s, r.ctx)
	if err != nil {
		r.t.Fatalf("the session's inherited read: %v", err)
	}
	return pending
}

func (r *liveRig) inheritedReadsEnded(s *nativeclient.Session, what string) {
	r.t.Helper()
	r.awaitView(s, what, func(v nativeclient.ContextView) bool {
		return v.Held != "" && !v.Reading && !r.inheritedPending(s)
	})
}

// inheritedInject publishes the copy stored at seq on the context's live subject: as a republished
// live frame for request "", else as a catch-up frame of that request.
func inheritedInject(t *testing.T, r *liveRig, seq uint64, request string) {
	t.Helper()
	stored, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, seq)
	if err != nil {
		t.Fatal(err)
	}
	var frame message
	if request == "" {
		frame = republished(t, stored.Header, stored.Subject, seq, 0, stored.Data)
	} else {
		h, err := native.BuildServiceFrame(native.ServiceFrame{Kind: native.FrameKindCatchup, Stored: native.StoredCopy{Subject: stored.Subject, Sequence: seq, StoredAt: stored.Time, Headers: stored.Header}, ReadStreamID: r.writer.MailboxIdentity(), RequestID: request})
		if err != nil {
			t.Fatal(err)
		}
		frame = message{header: h.Map(), data: stored.Data}
	}
	live, _, _ := r.subjects()
	sender := r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	if err := sender.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(frame.header), Data: frame.data}); err != nil {
		t.Fatal(err)
	}
	if err := sender.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func TestLibsVProtocolInheritedPagesBeforeAndAfterActivation(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "initial-tail-before-activation", true: "heartbeat-after-activation"}[late], func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			stream, err := r.operator.Stream(testwait.Context(t), bus.Stream)
			if err != nil {
				t.Fatal(err)
			}
			info, err := stream.Info(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			config := info.Config
			config.MaxMsgSize = 64 << 10
			if _, err := r.operator.UpdateStream(testwait.Context(t), config); err != nil {
				t.Fatal(err)
			}
			chains := catchuptest.NewChains()
			catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
			if late {
				r.position()
			} else {
				r.registeredPosition()
			}
			proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
			tap, host := newWireTap(), r.durableHost()
			var own *testnats.Withheld
			var s *nativeclient.Session
			if late {
				s = r.startWith([]string{proxy.URL()}, "inherited-"+t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
				v := r.awaitView(s, "active context before predecessor offer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
				if !v.Activated || len(inheritedRequests(t, tap, r.ctx)) != 0 {
					t.Fatalf("inherited read before post-activation offer: %+v", v)
				}
			}
			own = proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), "")
			began := len(readsOnWire(t, tap, r.ctx))
			budget, err := native.StoredReadPageBudgetBytes(64 << 10)
			if err != nil {
				t.Fatal(err)
			}
			large := r.envelope(3)
			large = append(large[:len(large)-1:len(large)-1], []byte(`,"payload":"`+strings.Repeat("x", int(budget))+`"}`)...)
			seqs := []uint64{
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: inheritedContext(t, inheritedP), SourceSeq: 41, Data: r.envelope(1)}),
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: inheritedContext(t, inheritedP), SourceSeq: 42, Data: r.envelope(2)}),
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP0, ContextID: inheritedContext(t, inheritedP0), SourceSeq: 43, Data: large}),
			}
			inheritedChain(chains, inheritedP, inheritedP0)
			var ownTail uint64
			if late {
				live, _, _ := r.subjects()
				r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, live)
				lost := proxy.WithholdServerMessage(live, "\r\n"+native.HeaderNatsTTL+": ")
				mailboxes, err := r.operator.Stream(testwait.Context(t), native.MailboxStream)
				if err != nil {
					t.Fatal(err)
				}
				previous, err := mailboxes.GetMsg(testwait.Context(t), r.marker)
				if err != nil {
					t.Fatal(err)
				}
				ownTail = r.writer.TermMarker(liveSession, r.ctx, native.MailboxPredecessor{Seq: r.marker, UnixMs: previous.Time.UnixMilli()})
				testwait.Receive(t, "the own term marker's republish held", lost.Held())
				lost.Drop()
				r.settled()
				r.clock.Advance(sessionPeriods.Heartbeat)
			} else {
				s = r.startWith([]string{proxy.URL()}, "inherited-"+t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
			}
			r.heldBack("own read after every inherited page", own)
			for r.inheritedPending(s) {
				ownReadsWait(t, readsOnWire(t, tap, r.ctx)[began:])
				own.Drop()
				own = proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbCatchup, r.ctx), "")
				r.settled()
				r.clock.Advance(sessionPeriods.CatchupAnswer)
				r.heldBack("own read after every inherited page", own)
			}
			if got := r.copies(3); !slices.Equal(got, seqs) {
				t.Fatalf("inherited stored host order %v, want %v", got, seqs)
			}
			requests := inheritedRequests(t, tap, r.ctx)
			reads := readsOnWire(t, tap, r.ctx)[began:]
			ownReadsWait(t, reads)
			pages := slices.DeleteFunc(reads, func(w wireRead) bool { return !w.inherited })
			first := slices.IndexFunc(pages, wireRead.answered)
			for i, page := range pages {
				from, progress := "", native.ProgressReport(nil)
				if i > first {
					from, progress = inheritedP0, native.ProgressReport{{Session: inheritedP, LastSeq: seqs[1]}}
				}
				if page.request.From != from || !slices.Equal(page.request.Progress, progress) {
					t.Fatalf("inherited read %d asks from %q with progress %+v, want %q and %+v: %+v", i, page.request.From, page.request.Progress, from, progress, pages)
				}
			}
			if first < 0 || first == len(pages)-1 {
				t.Fatalf("no inherited read goes on from the first page: %+v", pages)
			}
			v, err := s.View(testwait.Context(t))
			if err != nil || v.ReadSeq != r.marker || v.MailboxSeq != r.marker || v.SourceSeq != 1 || v.Activated != late {
				t.Fatalf("predecessor changed native cursors or activation: %+v (%v)", v, err)
			}
			inheritedNoNativeReceipts(t, r, tap)
			beforeOwn := positionsWritten(t, tap.carried.all(), r.ctx)
			var wantOwn native.NativePosition
			if late {
				if len(beforeOwn) == 0 {
					t.Fatal("no native position before releasing the own read")
				}
				wantOwn = beforeOwn[len(beforeOwn)-1]
				wantOwn.ReadSeq, wantOwn.Outcome = ownTail, native.OutcomeAccounted
			}
			own.Release()
			v = r.awaitView(s, "own read complete", func(v nativeclient.ContextView) bool { return !v.Reading })
			if late {
				if v.ReadSeq != ownTail || v.MailboxSeq != r.marker || v.SourceSeq != 1 || v.SourceStreamID != "source-stream" || !v.Activated {
					t.Fatalf("own term marker %d changed more than read_seq: %+v", ownTail, v)
				}
				r.positionOf(r.ctx, "the own term marker's accounted read", func(p native.NativePosition) bool { return p == wantOwn })
			}
			inheritedTailReports(t, r, tap, inheritedP0, seqs[2])
			if got := inheritedProgress(t, r, inheritedP).Progress; got != seqs[1] {
				t.Fatalf("P progress %d, want %d", got, seqs[1])
			}
			inheritedInject(t, r, seqs[0], requests[0].Request)
			r.countOf(nativeclient.CountWrongMailbox, 1)
			inheritedInject(t, r, seqs[0], "")
			r.countOf(nativeclient.CountWrongMailbox, 2)
			if len(host.shown.all()) != 3 || len(r.deadLetters()) != 0 {
				t.Fatalf("live/outside-pending predecessor reached host or intake: %+v; %+v", host.shown.all(), r.deadLetters())
			}
			if late {
				r.flushed(s)
				written := positionsWritten(t, tap.carried.all(), r.ctx)[len(beforeOwn):]
				if len(written) != 1 || written[0] != wantOwn {
					t.Fatalf("native writes after releasing the own read %+v, want only the own term marker's accounted read %+v", written, wantOwn)
				}
				for _, msg := range messagesOf(tap.carried.all(), true) {
					if strings.HasPrefix(msg.subject, "$KV."+native.PositionsBucket+".p.") {
						t.Fatalf("library wrote predecessor progress key %s", msg.subject)
					}
				}
			} else {
				inheritedNoNativeReceipts(t, r, tap)
			}
		})
	}
}

// libs-v-protocol-go, the predecessor restart case: the host records P's copy and the session stops
// before the host answers, so no progress is reported. After a restart catch-up sends the copy
// again, the host's record answers already-applied and shows it once, and the next tail reports
// it. Catches: progress reported before the host's durable answer, and a restart that drops it.
func TestLibsVProtocolInheritedRestartReplaysAnUnreportedHandledCopyOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	chains := catchuptest.NewChains()
	inheritedChain(chains, inheritedP)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: inheritedContext(t, inheritedP), Data: r.envelope(1)})
	host, tap := r.durableHost(), newWireTap()
	crash := newCrash("live-event-1", crashAfterRecord)
	s := r.startWith(r.cluster.URLs(), "inherited-before-crash", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(crash) })
	r.until("host durable record before reporting inherited progress", func() bool {
		select {
		case <-crash.reached:
			return true
		default:
			return false
		}
	})
	if got := inheritedProgress(t, r, inheritedP).Progress; got != 0 {
		t.Fatalf("progress %d reported before host returned", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	before := len(inheritedRequests(t, tap, r.ctx))
	s = r.startWith(r.cluster.URLs(), "inherited-after-crash", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
	r.until("already-applied inherited replay", func() bool {
		return slices.ContainsFunc(host.answers.all(), func(a hostAnswer) bool {
			return a.call.copy != nil && a.call.copy.MailboxSeq == seq && a.outcome == nativeclient.HostAlreadyApplied
		})
	})
	r.inheritedReadsEnded(s, "restart own read complete")
	if shown := host.shown.all(); len(shown) != 1 {
		t.Fatalf("inherited restart repeated a durable effect: %+v", shown)
	}
	requests := inheritedRequests(t, tap, r.ctx)
	if before == 0 || len(requests) <= before || requests[before].Request == requests[0].Request || requests[before].From != "" || len(requests[before].Progress) != 0 {
		t.Fatalf("restart did not begin from service durable progress: %+v", requests)
	}
	inheritedTailReports(t, r, tap, inheritedP, seq)
	inheritedNoNativeReceipts(t, r, tap)
}

// inheritedReportedPast fails t when any tail check or inherited read tap carried reports progress
// of predecessor pred at or past seq.
func inheritedReportedPast(t *testing.T, tap *wireTap, ctx, pred string, seq uint64) {
	t.Helper()
	for _, report := range inheritedReports(t, tap, ctx) {
		for _, p := range report {
			if p.Session == pred && p.LastSeq >= seq {
				t.Fatalf("progress passed refused copy %d before its acknowledgement: %+v", seq, report)
			}
		}
	}
}

// inheritedLetter checks that record is the real intake's dead letter, under the context, of the
// family copy at seq in predecessor mailbox mailbox.
func inheritedLetter(t *testing.T, r *liveRig, record listenerwire.CatchupDeadLetterRecord, mailbox string, seq uint64) {
	t.Helper()
	if record.RecipientSessionID != liveSession || record.RecipientContextID != r.ctx || record.MailboxSubject != mailbox || record.MailboxSeq != seq || record.MailboxStreamID != r.writer.MailboxIdentity() || record.Reason != native.AgentInputRefused || record.Detail != native.AgentInputRefusalOtherSession {
		t.Fatalf("real inherited intake record %+v, want copy %d of %s refused %s", record, seq, mailbox, native.AgentInputRefusalOtherSession)
	}
}

// libs-v-protocol-go, the inherited family-refusal case, against the real catch-up service and its
// real dead-letter intake: P's mailbox holds a direct copy, then an instruction and a control
// addressed to P. The direct copy reaches the host; each family copy reaches no host, goes to the
// intake, and only that intake's acknowledgement lets progress pass it. The instruction's request
// is held, then reaches the intake while its acknowledgement is lost, and the session stops; after
// the restart the inherited read sends it again, the intake answers its one record, and the
// control's request is held in turn. Catches: progress reported past a refusal before its
// acknowledgement, a family copy given to the host, and a refusal stored twice or moving a position.
func TestLibsVProtocolInheritedRefusalLostAcknowledgementRestartUsesRealIntake(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	chains := catchuptest.NewChains()
	inheritedChain(chains, inheritedP)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
	pctx := inheritedContext(t, inheritedP)
	mailbox, err := native.SessionMailboxSubject(inheritedP, pctx)
	if err != nil {
		t.Fatal(err)
	}
	prior := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(1)})
	instruction := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, OriginSubject: familySubject(t, inheritedP, native.AgentInputInstruction), Data: r.envelope(2)})
	control := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, OriginSubject: familySubject(t, inheritedP, native.AgentInputControl), Data: r.envelope(3)})
	deadLetter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	proxy := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	held := proxy.Withhold(deadLetter, "")
	host, tap := r.durableHost(), newWireTap()
	s := r.startWith([]string{proxy.URL()}, "inherited-refusal-before-crash", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
	r.awaitHeld("the instruction's refusal held before the real intake", held, 1)
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("intake has records before the refusal request arrived: %+v", letters)
	}
	inheritedTailReports(t, r, tap, inheritedP, prior)
	inheritedReportedPast(t, tap, r.ctx, inheritedP, instruction)
	inheritedNoNativeReceipts(t, r, tap)
	lost := proxy.WithholdServerMessage("", `"record_seq"`)
	held.Release()
	testwait.Receive(t, "the real intake's acknowledgement lost", lost.Held())
	letters := r.deadLetters()
	if len(letters) != 1 {
		t.Fatalf("real intake records %+v, want the instruction's alone", letters)
	}
	inheritedLetter(t, r, letters[0], mailbox, instruction)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	inheritedReportedPast(t, tap, r.ctx, inheritedP, instruction)
	if got := inheritedProgress(t, r, inheritedP).Progress; got != prior {
		t.Fatalf("a lost acknowledgement left progress %d, want %d", got, prior)
	}

	restarted := testnats.StartProxy(t, r.cluster.Servers[0].URL())
	heldControl := restarted.Withhold(deadLetter, fmt.Sprintf(`"mailbox_seq":%d,`, control))
	again := newWireTap()
	s = r.startWith([]string{restarted.URL()}, "inherited-refusal-after-crash", func(cfg *nativeclient.SessionConfig) { again.on(cfg); cfg.Host = host.run(nil) })
	r.awaitHeld("the control's refusal held after the instruction's was sent again", heldControl, 1)
	instructionSent := false
	for _, msg := range sentOn(again.carried.all(), deadLetter) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](msg.body)
		if err != nil {
			t.Fatal(err)
		}
		instructionSent = instructionSent || req.MailboxSeq == instruction
	}
	if !instructionSent {
		t.Fatal("the restarted session did not send the instruction's refusal again")
	}
	inheritedTailReports(t, r, again, inheritedP, instruction)
	inheritedReportedPast(t, again, r.ctx, inheritedP, control)
	if got := r.deadLetters(); !slices.Equal(got, letters) {
		t.Fatalf("the repeated refusal changed the real intake's records: %+v; before %+v", got, letters)
	}
	heldControl.Release()
	r.inheritedReadsEnded(s, "both acknowledged inherited refusals completed")
	inheritedTailReports(t, r, again, inheritedP, control)
	got := r.deadLetters()
	if len(got) != 2 || got[0] != letters[0] {
		t.Fatalf("real intake records %+v, want the instruction's %+v and the control's", got, letters[0])
	}
	inheritedLetter(t, r, got[1], mailbox, control)
	if calls := host.calls.all(); len(calls) != 1 || len(host.shown.all()) != 1 || calls[0].copy == nil || calls[0].copy.MailboxSeq != prior {
		t.Fatalf("an inherited family copy reached the host: %q", shown(calls))
	}
	key, err := native.NativePositionKeySubject(inheritedP, pctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := (&bus.Client{Conn: r.operator.Conn()}).LastBySubject(testwait.Context(t), positionsStream, key); !errors.Is(err, bus.ErrNoMessage) {
		t.Fatalf("the predecessor's own position changed: %v", err)
	}
	inheritedNoNativeReceipts(t, r, again)
}

// inheritedRefusal is the live rig of the dead-letter cases d5 and d6, against the real catch-up
// service and its real dead-letter intake: P's mailbox holds a direct copy, an instruction addressed
// to P, which the session refuses, and a further direct copy, and the proxy holds each dead letter
// the session sends until the test lets it go.
type inheritedRefusal struct {
	*liveRig
	mailbox        string
	prior, further uint64
	instruction    refusedMail
	proxy          *testnats.Proxy
	letters        *testnats.Withheld
	tap            *wireTap
}

func newInheritedRefusal(t *testing.T) *inheritedRefusal {
	t.Helper()
	r := &inheritedRefusal{liveRig: newLiveRig(t, false), tap: newWireTap()}
	r.position()
	chains := catchuptest.NewChains()
	inheritedChain(chains, inheritedP)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
	pctx := inheritedContext(t, inheritedP)
	var err error
	if r.mailbox, err = native.SessionMailboxSubject(inheritedP, pctx); err != nil {
		t.Fatal(err)
	}
	r.prior = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(1)})
	r.instruction, _ = r.storeRefused(func() uint64 {
		return r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, OriginSubject: familySubject(t, inheritedP, native.AgentInputInstruction), Data: r.envelope(2)})
	})
	r.further = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(3)})
	r.proxy = testnats.StartProxy(t, r.cluster.Servers[0].URL())
	r.letters = r.proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	return r
}

// sent is each dead letter the session sent, decoded; each must name the instruction's copy
// (refusedMail.namedBy).
func (r *inheritedRefusal) sent() []listenerwire.CatchupDeadLetterRequest {
	r.t.Helper()
	var letters []listenerwire.CatchupDeadLetterRequest
	for _, msg := range sentOn(r.tap.carried.all(), serviceSubject(r.t, listenerwire.CatchupVerbDeadLetter, r.ctx)) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](msg.body)
		if err != nil {
			r.t.Fatal(err)
		}
		r.instruction.namedBy(r.t, req)
		letters = append(letters, req)
	}
	return letters
}

// libs-v-protocol-go, the dead-letter case d5: P's first copy reaches the host, and while the
// instruction's dead letter is held on its way the instruction leaves the mailbox, as at its time
// limit, so the intake answers copy_not_found. The session ends the refusal: it counts the answer
// once, logs the copy once as an error and asks no more, and the further copy goes to the host.
// While the host holds that copy the next report of P's progress names the completed prefix through
// the excluded instruction, and once it is handled the next names the further copy, which catch-up
// stores; no native refused position is written and the intake holds no record. Catches: a library
// that retries a terminal refusal or never reports the excluded prefix and so cannot reach later
// predecessor mail with a one-frame buffer.
func TestLibsVProtocolAnInheritedDeadLetterRefusedForGoodLetsTheNextCopyThrough(t *testing.T) {
	t.Parallel()
	r := newInheritedRefusal(t)
	logs, handling := &logtest.Buffer{}, make(chan struct{})
	s := r.startWith([]string{r.proxy.URL()}, "inherited-refusal-refused", func(cfg *nativeclient.SessionConfig) {
		r.tap.on(cfg)
		cfg.BufferFrames = 1
		cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-3": handling}}
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})
	r.awaitHeld("the instruction's dead letter held on its way", r.letters, 1)
	r.expireThrough(r.instruction.seq)
	r.letters.Release()

	r.hostShown(0, copyLine(r.prior, 1), copyLine(r.further, 3))
	lostLetters(t, liveSession, r.counts, logs, nativeclient.DeadLetterRefused{
		Context: r.ctx, MailboxSubject: r.mailbox, MailboxSeq: r.instruction.seq, MailboxStreamID: r.instruction.identity, PublicationDigest: r.instruction.digest,
		Reason: native.AgentInputRefused, Detail: native.AgentInputRefusalOtherSession, Code: listenerwire.CatchupRefusalCopyNotFound,
	})
	asked := len(r.sent())
	inheritedTailReports(t, r.liveRig, r.tap, inheritedP, r.instruction.seq)
	close(handling)
	r.inheritedReadsEnded(s, "the reads' end")
	inheritedTailReports(t, r.liveRig, r.tap, inheritedP, r.further)
	if again := len(r.sent()); again != asked {
		t.Fatalf("the session sent %d dead letters by its next tail check, want none after the %d up to its refusal", again, asked)
	}
	if letters := r.deadLetters(); len(letters) != 0 {
		t.Fatalf("the intake that refused the instruction's dead letter holds records %+v", letters)
	}
	inheritedNoNativeReceipts(t, r.liveRig, r.tap)
}

// libs-v-protocol-go, the dead-letter case d6: every frame of the inherited read reaches the session
// while the proxy holds the read's answer, for half of R on the session's clock. Until that answer
// the session sends no dead letter and gives the host nothing of the read, since only the answer
// says which predecessors the read covered. After it the first copy goes to the host and the
// instruction's dead letter to the intake, and once that is stored the further copy goes to the
// host and the next report of P's progress names it. Catches: a library that hands on or refuses
// each frame of an inherited read as it comes.
func TestLibsVProtocolAnInheritedReadWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	r := newInheritedRefusal(t)
	answer := r.proxy.WithholdServerMessage("", `"covered":`)
	s := r.startWith([]string{r.proxy.URL()}, "inherited-read-unanswered", r.tap.on)
	r.heldBack("the inherited read's answer held on its way", answer)
	live, _, _ := r.subjects()
	for _, seq := range []uint64{r.prior, r.instruction.seq, r.further} {
		awaitRecorded(t, fmt.Sprintf("the inherited frame of copy %d", seq), r.tap.carried, func(all []carried) (struct{}, bool) {
			return struct{}{}, len(framesOfCopy(all, live, seq)) > 0
		})
	}
	r.clock.Advance(sessionPeriods.CatchupAnswer / 2)
	r.flushed(s)
	if calls := r.host.calls.all(); len(calls) != 0 || len(r.sent()) != 0 {
		t.Fatalf("before the read's answer the host was shown %q and the session sent %d dead letters, want neither", shown(calls), len(r.sent()))
	}
	answer.Release()

	r.awaitHeld("the instruction's dead letter held on its way", r.letters, 1)
	request := inheritedRequests(t, r.tap, r.ctx)[0].Request
	letter := serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx)
	order := wireOrder(r.tap.carried.all())
	answered := slices.IndexFunc(order, func(e wireEvent) bool {
		a, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](e.body)
		return !e.sent && err == nil && a.RequestID == request
	})
	if refused := slices.IndexFunc(order, func(e wireEvent) bool { return e.sent && e.subject == letter }); answered < 0 || refused < answered {
		t.Fatalf("on the session's wire the read's answer is message %d and the dead letter message %d, want the dead letter after the answer", answered, refused)
	}
	r.letters.Release()
	r.hostShown(0, copyLine(r.prior, 1), copyLine(r.further, 3))
	records := r.deadLetters()
	if len(records) != 1 {
		t.Fatalf("the intake holds the records %+v, want the instruction's alone", records)
	}
	inheritedLetter(t, r.liveRig, records[0], r.mailbox, r.instruction.seq)
	if len(r.sent()) == 0 {
		t.Fatal("the tap carried no dead letter of the session, and the intake holds one")
	}
	r.inheritedReadsEnded(s, "the reads' end")
	inheritedTailReports(t, r.liveRig, r.tap, inheritedP, r.further)
	inheritedNoNativeReceipts(t, r.liveRig, r.tap)
}

// A predecessor page of four copies larger than a one-frame buffer: each attempt keeps the prefix it
// holds, the host handles it, and the next attempt asks for the same page from the progress it
// reports, until every copy is handled. An attempt that ends with no new prefix, as a break in its
// chain does, asks again from the same progress, so each change of progress is one prefix.
// Catches: a page whose whole buffered size must fit before any copy makes durable progress.
func TestLibsVProtocolInheritedPageLargerThanBufferResumesEachHandledPrefix(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	chains := catchuptest.NewChains()
	inheritedChain(chains, inheritedP)
	catchuptest.StartWith(t, r.cluster, func(cfg *catchup.Config) { cfg.Chain = chains })
	var seqs []uint64
	for i := 1; i <= 4; i++ {
		seqs = append(seqs, r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: inheritedContext(t, inheritedP), Data: r.envelope(i)}))
	}
	tap := newWireTap()
	s := r.startWith(r.cluster.URLs(), "inherited-bounded-prefix", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.BufferFrames = 1 })
	r.hostShown(0, copyLine(seqs[0], 1), copyLine(seqs[1], 2), copyLine(seqs[2], 3), copyLine(seqs[3], 4))
	r.inheritedReadsEnded(s, "bounded inherited page and own read complete")
	requests := inheritedRequests(t, tap, r.ctx)
	var progress []native.ProgressReport
	for i, req := range requests {
		if i > 0 && req.From != "" {
			t.Fatalf("attempt %d named a predecessor to go on from: %+v", i, req)
		}
		if len(progress) == 0 || !slices.Equal(progress[len(progress)-1], req.Progress) {
			progress = append(progress, req.Progress)
		}
	}
	if len(progress) < 4 {
		t.Fatalf("large page made no bounded prefix progress: %+v", requests)
	}
	for i := 1; i < 4; i++ {
		if !slices.Equal(progress[i], native.ProgressReport{{Session: inheritedP, LastSeq: seqs[i-1]}}) {
			t.Fatalf("prefix %d resumed from wrong progress %+v; every request: %+v", i, progress[i], requests)
		}
	}
	inheritedTailReports(t, r, tap, inheritedP, seqs[3])
	inheritedNoNativeReceipts(t, r, tap)
}

// inheritedMailboxCatchup serves a stored predecessor page through the contracts, keeping only
// progress the session reports. The real intake cannot return bad_request for these valid requests.
type inheritedMailboxCatchup struct {
	*mailboxCatchup
	seqs       []uint64
	intake     *deadLetterIntake
	pending    atomic.Bool
	repeatCode listenerwire.CatchupRefusalCode
	lost       *recorded[inheritedProgressLoss]
	mu         sync.Mutex
	passed     uint64
}

type inheritedProgressLoss struct {
	verb    listenerwire.CatchupVerb
	request string
	report  native.ProgressReport
	stored  uint64
}

func (s *inheritedMailboxCatchup) loseReport(verb listenerwire.CatchupVerb, request string, report native.ProgressReport) bool {
	if s.lost == nil || len(report) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.lost.all()) != 0 {
		return false
	}
	s.lost.add(inheritedProgressLoss{verb: verb, request: request, report: slices.Clone(report), stored: s.passed})
	return true
}

func (s *inheritedMailboxCatchup) progress(report native.ProgressReport) uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range report {
		if p.Session == inheritedP {
			s.passed = max(s.passed, p.LastSeq)
		}
	}
	return s.passed
}

func (s *inheritedMailboxCatchup) serve(t *testing.T) {
	t.Helper()
	ctx := testwait.Context(t)
	conn := s.r.cluster.ConnectCatchup(t, 0, natscred.CatchupAnswerUser)
	live, _, _ := s.r.subjects()
	subscribe := func(verb listenerwire.CatchupVerb, handle func(*nats.Msg) ([]byte, error)) {
		t.Helper()
		subject := serviceSubject(t, verb, s.r.ctx)
		if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			body, err := handle(msg)
			if err == nil && body != nil {
				err = msg.Respond(body)
			}
			if err != nil {
				s.failures.add(fmt.Errorf("%s: %w", verb, err))
			}
		}); err != nil {
			t.Fatal(err)
		}
		s.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}
	send := func(frames []*nats.Msg) error {
		for _, f := range frames {
			f.Subject = live
			if err := s.frames.PublishMsg(f); err != nil {
				return err
			}
		}
		return s.frames.FlushWithContext(ctx)
	}
	subscribe(listenerwire.CatchupVerbTail, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		report := inheritedTailProgress(req)
		if s.loseReport(listenerwire.CatchupVerbTail, req.RequestID, report) {
			return nil, nil
		}
		answer, err := s.tailAnswer(ctx, s.r.ctx, req.RequestID, pairOfRig(s.r))
		if err != nil {
			return nil, err
		}
		answer.Result.PredecessorMail = listenerwire.CatchupPredecessorMail(s.progress(report) < s.seqs[len(s.seqs)-1])
		return listenerwire.EncodeCatchup(answer)
	})
	subscribe(listenerwire.CatchupVerbCatchup, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		frames, answer, err := s.read(ctx, s.r.ctx, req)
		if err != nil {
			return nil, err
		}
		if err := send(frames); err != nil {
			return nil, err
		}
		return listenerwire.EncodeCatchup(answer)
	})
	subscribe(listenerwire.CatchupVerbInherited, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		if s.loseReport(listenerwire.CatchupVerbInherited, req.Request, req.Progress) {
			return nil, nil
		}
		frames, result, err := s.page(ctx, req)
		if err != nil {
			return nil, err
		}
		if err := send(frames); err != nil {
			return nil, err
		}
		return listenerwire.EncodeCatchup(listenerwire.CatchupInheritedAnswer{RequestID: req.Request, Result: &result})
	})
	subscribe(listenerwire.CatchupVerbDeadLetter, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		s.intake.letters.add(deadLetterCall{req: req, msg: msg})
		code := s.repeatCode
		if len(s.intake.letters.all()) == 1 {
			code = ""
		}
		if s.pending.Load() {
			code = listenerwire.CatchupRefusalBadRequest
		}
		if code != "" {
			return listenerwire.EncodeCatchup(listenerwire.CatchupDeadLetterAnswer{
				RequestID: req.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: code},
			})
		}
		return nil, nil
	})
}

func (s *inheritedMailboxCatchup) page(ctx context.Context, req listenerwire.CatchupInheritedRequest) ([]*nats.Msg, listenerwire.CatchupInheritedResult, error) {
	progress := s.progress(req.Progress)
	result := listenerwire.CatchupInheritedResult{Request: req.Request}
	var frames []*nats.Msg
	var last uint64
	for _, seq := range s.seqs {
		if seq <= progress {
			continue
		}
		item, err := s.leader.MessageAt(ctx, native.MailboxStream, seq)
		if err != nil {
			return nil, result, err
		}
		header, err := native.BuildServiceFrame(native.ServiceFrame{
			Kind: native.FrameKindCatchup, ReadStreamID: s.identity, RequestID: req.Request, LastSequence: last,
			Stored: native.StoredCopy{Subject: item.Subject, Sequence: item.Sequence, StoredAt: item.Time, Headers: item.Header},
		})
		if err != nil {
			return nil, result, err
		}
		frames = append(frames, &nats.Msg{Header: nats.Header(header.Map()), Data: item.Data})
		last = seq
	}
	if len(frames) > 0 {
		result.Covered = []native.PredecessorSeq{{Session: inheritedP, LastSeq: last}}
	}
	return frames, result, nil
}

func inheritedRefusalsVisible(t *testing.T, tap *wireTap, intake *deadLetterIntake, counts *recorded[nativeclient.Count], logs *logtest.Buffer, want nativeclient.DeadLetterRefused) {
	t.Helper()
	requests := make(map[string]bool)
	for _, call := range intake.letters.all() {
		requests[call.req.RequestID] = true
	}
	answers := 0
	for _, msg := range messagesOf(tap.carried.all(), false) {
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterAnswer](msg.body)
		if err != nil || !requests[answer.RequestID] {
			continue
		}
		if answer.Refusal == nil || answer.Refusal.Code != want.Code {
			t.Fatalf("A's dead letter received %+v, want the terminal code %s", answer, want.Code)
		}
		answers++
	}
	if answers == 0 {
		t.Fatal("A received no terminal dead-letter answer")
	}
	counted := slices.DeleteFunc(counts.all(), func(c nativeclient.Count) bool { return c.Reason != nativeclient.CountDeadLetterRefused })
	if len(counted) != answers {
		t.Fatalf("the session counted %+v for %d received terminal answers", counted, answers)
	}
	for _, count := range counted {
		if count != (nativeclient.Count{Context: want.Context, Reason: nativeclient.CountDeadLetterRefused, Detail: string(want.Code)}) {
			t.Fatalf("the terminal refusal count is %+v, want context %s and code %s", count, want.Context, want.Code)
		}
	}
	lines := logtest.JSONLines(t, logs.String())
	if len(lines) != answers {
		t.Fatalf("the session logged %d lines for %d received terminal answers: %s", len(lines), answers, logs)
	}
	expected := map[string]any{
		slog.LevelKey: slog.LevelError.String(), "session": liveSession, "context": want.Context,
		"mailbox_subject": want.MailboxSubject, "mailbox_seq": float64(want.MailboxSeq), "mailbox_stream_id": want.MailboxStreamID,
		"publication_digest": want.PublicationDigest, "reason": want.Reason, "detail": want.Detail, "refusal": string(want.Code),
	}
	for _, line := range lines {
		delete(line, slog.TimeKey)
		delete(line, slog.MessageKey)
		if !maps.Equal(line, expected) {
			t.Fatalf("the session logged %v, want %v", line, expected)
		}
	}
}

// libs-v-protocol-go, d8: a one-frame inherited prefix excludes A only after an explicit terminal
// answer, then a further inherited read reaches B without expiry. Unavailable and unanswered
// attempts remain barriers at heartbeat tail checks. A separate three-frame run holds A0 at the
// host, including through a terminal answer if A is refused ahead. Catches: no excluded progress,
// progress through an unprocessed covered tail, and exclusion through pending earlier work.
func TestLibsVProtocolInheritedTerminalExclusionPassesOnlyTheCompletedPrefix(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		"bad_request", "copy_not_found", "unavailable-lost-bad_request", "earlier-host-call",
		"lost-progress-bad_request", "lost-progress-copy_not_found",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			r.position()
			base := newMailboxCatchup(t, r)
			standin := &inheritedMailboxCatchup{mailboxCatchup: base}
			standin.intake = &deadLetterIntake{r: r, failures: base.failures, letters: &recorded[deadLetterCall]{}}
			pctx := inheritedContext(t, inheritedP)
			mailbox, err := native.SessionMailboxSubject(inheritedP, pctx)
			if err != nil {
				t.Fatal(err)
			}
			barrier := name == "earlier-host-call"
			lost := strings.HasPrefix(name, "lost-progress-")
			code := listenerwire.CatchupRefusalBadRequest
			if strings.HasSuffix(name, "copy_not_found") {
				code = listenerwire.CatchupRefusalCopyNotFound
			}
			var prior uint64
			if barrier {
				prior = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(1)})
				standin.seqs = append(standin.seqs, prior)
				standin.pending.Store(true)
			}
			refused, _ := r.storeRefused(func() uint64 {
				return r.writer.SessionCopy(catchuptest.SessionCopy{
					SessionID: inheritedP, ContextID: pctx, Data: r.envelope(2),
					OriginSubject: familySubject(t, inheritedP, native.AgentInputInstruction),
				})
			})
			further := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(3)})
			standin.seqs = append(standin.seqs, refused.seq, further)
			if lost {
				standin.lost = &recorded[inheritedProgressLoss]{}
				standin.repeatCode = code
			}
			standin.serve(t)
			tap, logs := newWireTap(), &logtest.Buffer{}
			handling, before := make(chan struct{}), make(chan struct{})
			live, _, _ := r.subjects()
			var tailPending atomic.Bool
			s := r.startWith(r.cluster.URLs(), "inherited-terminal-"+name, func(cfg *nativeclient.SessionConfig) {
				tap.on(cfg)
				cfg.BufferFrames = 1
				if barrier {
					cfg.BufferFrames = 3
				}
				cfg.Periods.Heartbeat = time.Minute
				cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-1": before, "live-event-3": handling}}
				cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
				nativeclient.StepWith(cfg, func(m *nativeclient.Machine, in nativeclient.Input) []nativeclient.Effect {
					effects := m.Step(in)
					tailPending.Store(nativeclient.TailPending(m, r.ctx))
					return effects
				})
			})
			check := func() {
				t.Helper()
				if failures := base.failures.all(); len(failures) != 0 {
					t.Fatalf("the stand-in failed: %v", failures)
				}
				r.flushed(s)
				inheritedNoNativeReceipts(t, r, tap)
				v := r.view(s, "the native position", func(nativeclient.ContextView) bool { return true })
				if v.MailboxSeq != r.marker {
					t.Fatalf("predecessor mail moved the native position: %+v", v)
				}
				if lost && (v.Held != base.identity || v.MailboxStreamID != base.identity || v.ReadSeq != r.marker) {
					t.Fatalf("predecessor progress changed the held identity or own read position: %+v", v)
				}
			}
			tailSettled := func() {
				t.Helper()
				r.until("no tail check outstanding", func() bool {
					check()
					return !tailPending.Load()
				})
			}
			tail := func(blocked uint64) native.ProgressReport {
				t.Helper()
				tailSettled()
				subject := serviceSubject(t, listenerwire.CatchupVerbTail, r.ctx)
				n := len(sentOn(tap.carried.all(), subject))
				r.clock.Advance(time.Minute)
				var sent wireMessage
				r.until("the heartbeat tail while predecessor work is pending", func() bool {
					check()
					reqs := sentOn(tap.carried.all(), subject)
					if len(reqs) <= n {
						return false
					}
					sent = reqs[len(reqs)-1]
					return true
				})
				req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](sent.body)
				if err != nil {
					t.Fatal(err)
				}
				r.until("the heartbeat tail answer received", func() bool {
					check()
					for _, msg := range messagesOf(tap.carried.all(), false) {
						ans, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](msg.body)
						if err == nil && ans.RequestID == req.RequestID {
							return true
						}
					}
					return false
				})
				tailSettled()
				r.flushed(s)
				inheritedReportedPast(t, tap, r.ctx, inheritedP, blocked)
				return inheritedTailProgress(req)
			}
			early := false
			if barrier {
				r.hostShown(0, copyLine(prior, 1))
				tail(prior)
				early = len(sentOn(tap.carried.all(), serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx))) > 0
				if early {
					awaitCount(t, r.counts, nativeclient.CountDeadLetterRefused, 1)
					tail(prior)
				}
				standin.pending.Store(false)
				close(before)
			}
			letter := standin.intake.letter(tap, refused, 1)
			if !barrier {
				r.until("both frames of the truncated page on the session's wire", func() bool {
					check()
					return len(framesOfCopy(tap.carried.all(), live, refused.seq)) > 0 && len(framesOfCopy(tap.carried.all(), live, further)) > 0
				})
				awaitCount(t, r.counts, nativeclient.CountBufferOverflow, 1)
			}
			wantLetters := 1
			if name == "unavailable-lost-bad_request" {
				retry := uint64((90 * time.Second).Milliseconds())
				standin.intake.refuse(letter, listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &retry})
				r.until("the unavailable dead-letter retry armed", func() bool {
					check()
					now := r.clock.Now()
					for _, at := range r.clock.Armed() {
						if at.After(now.Add(time.Minute)) && at.Before(now.Add(2*time.Minute)) {
							return true
						}
					}
					return false
				})
				tail(refused.seq)
				if calls := r.host.calls.all(); len(calls) != 0 {
					t.Fatalf("unavailable A let the host see %q", shown(calls))
				}
				r.clock.Advance(31 * time.Second)
				second := standin.intake.letter(tap, refused, 2)
				tail(refused.seq)
				if calls := r.host.calls.all(); len(calls) != 0 {
					t.Fatalf("unanswered A let the host see %q", shown(calls))
				}
				r.clock.Advance(sessionPeriods.CatchupAnswer - time.Minute)
				letter = standin.intake.letter(tap, refused, 3)
				if letter.req.RequestID == second.req.RequestID || second.req.RequestID == standin.intake.of(refused.seq)[0].req.RequestID {
					t.Fatal("an unavailable or lost dead-letter attempt reused its request id")
				}
				tail(refused.seq)
				wantLetters = 3
			}
			if lost {
				inheritedReportedPast(t, tap, r.ctx, inheritedP, refused.seq)
			}
			requestsBefore := len(inheritedRequests(t, tap, r.ctx))
			if !early {
				standin.intake.refuse(letter, listenerwire.CatchupRefusal{Code: code})
			}
			awaitCount(t, r.counts, nativeclient.CountDeadLetterRefused, 1)
			var loss inheritedProgressLoss
			if lost {
				r.until("the first predecessor-progress request lost before storage", func() bool {
					check()
					losses := standin.lost.all()
					if len(losses) == 0 {
						return false
					}
					loss = losses[0]
					if loss.stored != 0 || !slices.Equal(loss.report, native.ProgressReport{{Session: inheritedP, LastSeq: refused.seq}}) {
						t.Fatalf("lost %+v, want the first unstored progress through A=%d alone, not B=%d", loss, refused.seq, further)
					}
					return true
				})
				if len(r.host.calls.all()) == 0 {
					r.clock.Advance(sessionPeriods.CatchupAnswer)
				}
			}
			if !barrier && !lost {
				r.until("the inherited read after terminally excluding A", func() bool {
					check()
					requests := inheritedRequests(t, tap, r.ctx)
					if len(requests) <= requestsBefore {
						return false
					}
					next := requests[requestsBefore]
					if next.From != "" || !slices.Equal(next.Progress, native.ProgressReport{{Session: inheritedP, LastSeq: refused.seq}}) {
						t.Fatalf("after excluding A the next inherited read is %+v, want progress through A=%d alone, not B=%d", next, refused.seq, further)
					}
					return true
				})
			}
			want := []string{copyLine(further, 3)}
			if barrier {
				want = append([]string{copyLine(prior, 1)}, want...)
			}
			r.hostShown(0, want...)
			check()
			if barrier {
				if progress := tail(further); !slices.Equal(progress, native.ProgressReport{{Session: inheritedP, LastSeq: refused.seq}}) {
					t.Fatalf("while B is pending the tail reported %+v, want the completed prefix through A=%d", progress, refused.seq)
				}
			}
			if lost {
				tail(further)
				if progress := standin.progress(nil); progress != refused.seq {
					t.Fatalf("while B is pending the service stored progress %d, want A=%d", progress, refused.seq)
				}
				for _, msg := range messagesOf(tap.carried.all(), false) {
					var answered string
					switch loss.verb {
					case listenerwire.CatchupVerbTail:
						answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailAnswer](msg.body)
						if err == nil {
							answered = answer.RequestID
						}
					case listenerwire.CatchupVerbInherited:
						answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedAnswer](msg.body)
						if err == nil {
							answered = answer.RequestID
						}
					}
					if answered == loss.request {
						t.Fatalf("the lost %s progress request %s received an answer", loss.verb, loss.request)
					}
				}
			}
			retention, err := time.ParseDuration(native.FanoutCopyTTL)
			if err != nil {
				t.Fatal(err)
			}
			if r.clock.Now().Sub(refused.storedAt) >= retention {
				t.Fatal("B arrived only after the refused copy's expiry")
			}
			close(handling)
			r.inheritedReadsEnded(s, "inherited and own reads complete")
			check()
			for _, c := range standin.intake.of(refused.seq) {
				refused.namedBy(t, c.req)
			}
			wantRefusal := nativeclient.DeadLetterRefused{
				Context: r.ctx, MailboxSubject: mailbox, MailboxSeq: refused.seq, MailboxStreamID: refused.identity, PublicationDigest: refused.digest,
				Reason: native.AgentInputRefused, Detail: native.AgentInputRefusalOtherSession, Code: code,
			}
			if lost {
				if calls := shown(r.host.calls.all()); !slices.Equal(calls, []string{copyLine(further, 3)}) {
					t.Fatalf("after the lost progress report the host saw %q, want only B=%d", calls, further)
				}
				inheritedRefusalsVisible(t, tap, standin.intake, r.counts, logs, wantRefusal)
				if letters := standin.intake.letters.all(); len(letters) != len(standin.intake.of(refused.seq)) || standin.intake.stored.Load() != 0 {
					t.Fatalf("the intake received a dead letter other than A or stored a record: %+v", letters)
				}
				if records := r.deadLetters(); len(records) != 0 {
					t.Fatalf("the permanently refused A has durable dead-letter records: %+v", records)
				}
			} else {
				lostLetters(t, liveSession, r.counts, logs, wantRefusal)
				if letters := standin.intake.of(refused.seq); len(letters) != wantLetters || len(standin.intake.letters.all()) != wantLetters || standin.intake.stored.Load() != 0 {
					t.Fatalf("dead letters %+v, want %d requests for A and no stored record", letters, wantLetters)
				}
			}
			key, err := native.NativePositionKeySubject(inheritedP, pctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := base.leader.LastBySubject(testwait.Context(t), positionsStream, key); !errors.Is(err, bus.ErrNoMessage) {
				t.Fatalf("the predecessor's own position changed: %v", err)
			}
			for _, msg := range messagesOf(tap.carried.all(), true) {
				if strings.HasPrefix(msg.subject, native.RoleServicePrefix+"receipt.") {
					t.Fatalf("predecessor exclusion sent a role receipt on %s", msg.subject)
				}
			}
		})
	}
}
