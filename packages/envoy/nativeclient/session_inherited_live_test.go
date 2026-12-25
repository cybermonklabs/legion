//go:build natslive

package nativeclient_test

import (
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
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

// libs-v-protocol-go, predecessor mail cases, against the real catch-up service: P's two copies and
// P0's copy too large to share P's page arrive through an initial tail before activation, or only
// through a heartbeat tail after activation. The first answer covers P and names P0, the second
// inherited read reports P's last copy, a later tail reports P0's, and the copies reach the host's
// durable record in stream order while read_seq and mailbox_seq stay put. The same copy as a live
// frame and as a frame of an ended request is dropped and counted. Catches: live predecessor
// frames, missing progress, a library-written progress key, stopping at activation, a lost
// continuation, and predecessor progress in read_seq.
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
			if late {
				r.clock.Advance(sessionPeriods.Heartbeat)
			} else {
				s = r.startWith([]string{proxy.URL()}, "inherited-"+t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
			}
			r.heldBack("own read after every inherited page", own)
			if got := r.copies(3); !slices.Equal(got, seqs) {
				t.Fatalf("inherited stored host order %v, want %v", got, seqs)
			}
			requests := inheritedRequests(t, tap, r.ctx)
			if len(requests) < 2 || requests[1].From != inheritedP0 || !slices.Equal(requests[1].Progress, native.ProgressReport{{Session: inheritedP, LastSeq: seqs[1]}}) {
				t.Fatalf("page continuation/progress: %+v", requests)
			}
			v, err := s.View(testwait.Context(t))
			if err != nil || v.ReadSeq != r.marker || v.MailboxSeq != r.marker || v.SourceSeq != 1 || v.Activated != late {
				t.Fatalf("predecessor changed native cursors or activation: %+v (%v)", v, err)
			}
			inheritedNoNativeReceipts(t, r, tap)
			own.Release()
			r.awaitView(s, "own read complete", func(v nativeclient.ContextView) bool { return !v.Reading })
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
			inheritedNoNativeReceipts(t, r, tap)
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
	testwait.Receive(t, "host durable record before reporting inherited progress", crash.reached)
	if got := inheritedProgress(t, r, inheritedP).Progress; got != 0 {
		t.Fatalf("progress %d reported before host returned", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s = r.startWith(r.cluster.URLs(), "inherited-after-crash", func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
	awaitRecorded(t, "already-applied inherited replay", host.answers, func(answers []hostAnswer) (bool, bool) {
		return true, slices.ContainsFunc(answers, func(a hostAnswer) bool {
			return a.call.copy != nil && a.call.copy.MailboxSeq == seq && a.outcome == nativeclient.HostAlreadyApplied
		})
	})
	r.awaitView(s, "restart own read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	if shown := host.shown.all(); len(shown) != 1 {
		t.Fatalf("inherited restart repeated a durable effect: %+v", shown)
	}
	requests := inheritedRequests(t, tap, r.ctx)
	if len(requests) < 2 || requests[1].Request == requests[0].Request || requests[1].From != "" || len(requests[1].Progress) != 0 {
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
	r.awaitView(s, "both acknowledged inherited refusals completed", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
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
	mailbox                     string
	prior, instruction, further uint64
	proxy                       *testnats.Proxy
	letters                     *testnats.Withheld
	tap                         *wireTap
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
	r.instruction = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, OriginSubject: familySubject(t, inheritedP, native.AgentInputInstruction), Data: r.envelope(2)})
	r.further = r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: inheritedP, ContextID: pctx, Data: r.envelope(3)})
	r.proxy = testnats.StartProxy(t, r.cluster.Servers[0].URL())
	r.letters = r.proxy.Withhold(serviceSubject(t, listenerwire.CatchupVerbDeadLetter, r.ctx), "")
	return r
}

// sent is each dead letter the session sent, decoded; each must name the instruction's copy by its
// sequence and its frame's identity.
func (r *inheritedRefusal) sent() []listenerwire.CatchupDeadLetterRequest {
	r.t.Helper()
	var letters []listenerwire.CatchupDeadLetterRequest
	for _, msg := range sentOn(r.tap.carried.all(), serviceSubject(r.t, listenerwire.CatchupVerbDeadLetter, r.ctx)) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](msg.body)
		if err != nil {
			r.t.Fatal(err)
		}
		if req.MailboxSeq != r.instruction || req.MailboxStreamID != r.writer.MailboxIdentity() {
			r.t.Fatalf("the session sent the dead letter %+v, want the instruction's copy %d of %s", req, r.instruction, r.writer.MailboxIdentity())
		}
		letters = append(letters, req)
	}
	return letters
}

// libs-v-protocol-go, the dead-letter case d5: P's first copy reaches the host, and while the
// instruction's dead letter is held on its way the instruction leaves the mailbox, as at its time
// limit, so the intake answers copy_not_found. The session ends the refusal: it counts the answer
// once, logs the copy once as an error and asks no more, and the further copy goes to the host.
// While the host holds that copy the next report of P's progress names the first copy alone, and
// once it is handled the next names the further copy, which catch-up stores; no refused position is
// written and the intake holds no record. Catches: a library that asks again for a predecessor's
// copy, whose context handles nothing else, and one that reports a copy with no record as passed.
func TestLibsVProtocolAnInheritedDeadLetterRefusedForGoodLetsTheNextCopyThrough(t *testing.T) {
	t.Parallel()
	r := newInheritedRefusal(t)
	digest := r.publicationDigest(r.instruction)
	logs, handling := &logtest.Buffer{}, make(chan struct{})
	s := r.startWith([]string{r.proxy.URL()}, "inherited-refusal-refused", func(cfg *nativeclient.SessionConfig) {
		r.tap.on(cfg)
		cfg.Host = heldHost{fakeHost: r.host, gates: map[string]chan struct{}{"live-event-3": handling}}
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})
	r.awaitHeld("the instruction's dead letter held on its way", r.letters, 1)
	r.expireThrough(r.instruction)
	r.letters.Release()

	r.hostShown(0, copyLine(r.prior, 1), copyLine(r.further, 3))
	lostLetters(t, liveSession, r.counts, logs, nativeclient.DeadLetterRefused{
		Context: r.ctx, MailboxSubject: r.mailbox, MailboxSeq: r.instruction, MailboxStreamID: r.writer.MailboxIdentity(), PublicationDigest: digest,
		Reason: native.AgentInputRefused, Detail: native.AgentInputRefusalOtherSession, Code: listenerwire.CatchupRefusalCopyNotFound,
	})
	asked := len(r.sent())
	inheritedTailReports(t, r.liveRig, r.tap, inheritedP, r.prior)
	close(handling)
	r.awaitView(s, "the reads' end", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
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
	for _, seq := range []uint64{r.prior, r.instruction, r.further} {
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
	inheritedLetter(t, r.liveRig, records[0], r.mailbox, r.instruction)
	r.awaitView(s, "the reads' end", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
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
	r.awaitView(s, "bounded inherited page and own read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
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
