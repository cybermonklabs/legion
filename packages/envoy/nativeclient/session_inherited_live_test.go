//go:build natslive

package nativeclient_test

import (
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type inheritedCall struct {
	msg     *nats.Msg
	request native.InheritedReadRequest
}

type inheritedStandIn struct {
	r        *liveRig
	storage  *nats.Conn
	offer    atomic.Bool
	calls    *recorded[inheritedCall]
	tails    *recorded[listenerwire.CatchupTailRequest]
	reads    *recorded[listenerwire.CatchupCatchupRequest]
	failures *recorded[error]
}

func startInheritedStandIn(t *testing.T, r *liveRig, offer bool) *inheritedStandIn {
	t.Helper()
	st := &inheritedStandIn{r: r, storage: r.cluster.Connect(t, 0, r.cluster.Storage), calls: &recorded[inheritedCall]{}, tails: &recorded[listenerwire.CatchupTailRequest]{}, reads: &recorded[listenerwire.CatchupCatchupRequest]{}, failures: &recorded[error]{}}
	st.offer.Store(offer)
	conn := r.cluster.Connect(t, 0, r.cluster.Answerer)
	serve := func(verb listenerwire.CatchupVerb, handle func(*nats.Msg) ([]byte, error)) {
		t.Helper()
		subject := serviceSubject(t, verb, r.ctx)
		if _, err := conn.Subscribe(subject, func(msg *nats.Msg) {
			body, err := handle(msg)
			if err == nil && body != nil {
				err = msg.Respond(body)
			}
			if err != nil {
				st.failures.add(fmt.Errorf("%s: %w", verb, err))
			}
		}); err != nil {
			t.Fatal(err)
		}
		r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, subject)
	}
	identity := r.writer.MailboxIdentity()
	serve(listenerwire.CatchupVerbTail, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		st.tails.add(req)
		return listenerwire.EncodeCatchup(listenerwire.CatchupTailAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupTailResult{MailboxStreamID: identity, TailAt: time.Now().UTC(), PredecessorMail: listenerwire.CatchupPredecessorMail(st.offer.Load())}})
	})
	serve(listenerwire.CatchupVerbCatchup, func(msg *nats.Msg) ([]byte, error) {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupRequest](msg.Data)
		if err != nil {
			return nil, err
		}
		st.reads.add(req)
		cursor := cursorOf(req)
		return listenerwire.EncodeCatchup(listenerwire.CatchupCatchupAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupFramesResult{MailboxStreamID: identity, TailSeq: cursor, LastFrameSeq: cursor, TailAt: time.Now().UTC()}})
	})
	serve(listenerwire.CatchupVerbInherited, func(msg *nats.Msg) ([]byte, error) {
		req, err := native.DecodeInheritedReadRequest(msg.Data)
		if err != nil {
			return nil, err
		}
		st.calls.add(inheritedCall{msg: msg, request: req})
		return nil, nil
	})
	return st
}

func (st *inheritedStandIn) call(t *testing.T, nth int) inheritedCall {
	t.Helper()
	return awaitRecorded(t, fmt.Sprintf("inherited request %d", nth), st.calls, func(calls []inheritedCall) (inheritedCall, bool) {
		if failures := st.failures.all(); len(failures) > 0 {
			t.Fatalf("inherited responder: %v", failures)
		}
		if len(calls) < nth {
			return inheritedCall{}, false
		}
		return calls[nth-1], true
	})
}

func (st *inheritedStandIn) frame(t *testing.T, request string, seq, last uint64) {
	t.Helper()
	stored, err := (&bus.Client{Conn: st.r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, seq)
	if err != nil {
		t.Fatal(err)
	}
	header, err := native.BuildServiceFrame(native.ServiceFrame{Kind: native.FrameKindCatchup, Stored: native.StoredCopy{Subject: stored.Subject, Sequence: stored.Sequence, StoredAt: stored.Time, Headers: stored.Header}, ReadStreamID: st.r.writer.MailboxIdentity(), RequestID: request, LastSequence: last})
	if err != nil {
		t.Fatal(err)
	}
	live, _, _ := st.r.subjects()
	if err := st.storage.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(header.Map()), Data: stored.Data}); err != nil {
		t.Fatal(err)
	}
	if err := st.storage.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (st *inheritedStandIn) answer(t *testing.T, call inheritedCall, covered []native.PredecessorSeq, next string) {
	t.Helper()
	result := listenerwire.CatchupInheritedResult(native.InheritedReadAnswer{Request: call.request.Request, Covered: covered, Next: next})
	body, err := listenerwire.EncodeCatchup(listenerwire.CatchupInheritedAnswer{RequestID: call.request.Request, Result: &result})
	if err != nil {
		t.Fatal(err)
	}
	if err := call.msg.Respond(body); err != nil {
		t.Fatal(err)
	}
}

func inheritedPositionUnchanged(t *testing.T, r *liveRig, s *nativeclient.Session, tap *wireTap) {
	t.Helper()
	v, err := s.View(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	if v.ReadSeq != 0 || v.MailboxSeq != 0 {
		t.Fatalf("predecessor sequences entered native positions: %+v", v)
	}
	for _, p := range positionsWritten(t, tap.carried.all(), r.ctx) {
		if p.ReadSeq != 0 || p.MailboxSeq != 0 {
			t.Fatalf("inherited read wrote native position: %+v", p)
		}
	}
	for _, msg := range messagesOf(tap.carried.all(), true) {
		if strings.HasPrefix(msg.subject, "$KV."+native.PositionsBucket+".p.") {
			t.Fatalf("library wrote predecessor progress key %s", msg.subject)
		}
	}
}

func TestLibsVProtocolInheritedPagesBeforeAndAfterActivation(t *testing.T) {
	t.Parallel()
	for _, late := range []bool{false, true} {
		t.Run(map[bool]string{false: "initial-tail-before-activation", true: "heartbeat-after-activation"}[late], func(t *testing.T) {
			t.Parallel()
			r := newLiveRig(t, false)
			r.position()
			p, p0 := "predecessor", "predecessor0"
			seqs := []uint64{
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p, ContextID: r.ctx, SourceSeq: 1, Data: r.envelope(1)}),
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p, ContextID: r.ctx, SourceSeq: 2, Data: r.envelope(2)}),
				r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: p0, ContextID: r.ctx, SourceSeq: 3, Data: r.envelope(3)}),
			}
			st := startInheritedStandIn(t, r, !late)
			host, tap := r.durableHost(), newWireTap()
			s := r.startWith([]string{r.cluster.Servers[0].URL()}, "inherited-"+t.Name(), func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil); cfg.Activated = late })
			if late {
				v := r.view(s, "active context before predecessor offer", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
				if !v.Activated || len(st.calls.all()) != 0 {
					t.Fatalf("inherited read before post-activation offer: %+v", v)
				}
				st.offer.Store(true)
				r.clock.Advance(sessionPeriods.Heartbeat)
			}
			first := st.call(t, 1)
			st.frame(t, first.request.Request, seqs[0], 0)
			st.frame(t, first.request.Request, seqs[1], seqs[0])
			st.answer(t, first, []native.PredecessorSeq{{Session: p, LastSeq: seqs[1]}}, p0)
			second := st.call(t, 2)
			if second.request.From != p0 || !slices.Equal(second.request.Progress, native.ProgressReport{{Session: p, LastSeq: seqs[1]}}) {
				t.Fatalf("page continuation/progress: %+v", second.request)
			}
			st.frame(t, second.request.Request, seqs[2], 0)
			st.answer(t, second, []native.PredecessorSeq{{Session: p0, LastSeq: seqs[2]}}, "predecessor-empty")
			third := st.call(t, 3)
			if third.request.From != "predecessor-empty" || !slices.Equal(third.request.Progress, native.ProgressReport{{Session: p0, LastSeq: seqs[2]}}) {
				t.Fatalf("P0 durable progress: %+v", third.request)
			}
			st.offer.Store(false)
			st.answer(t, third, []native.PredecessorSeq{{Session: "predecessor-empty", LastSeq: 0}}, "")
			if got := r.copies(3); !slices.Equal(got, seqs) {
				t.Fatalf("inherited stored host order %v, want %v", got, seqs)
			}
			if shown := host.shown.all(); len(shown) != 3 {
				t.Fatalf("host durable effects: %+v", shown)
			}
			st.frame(t, first.request.Request, seqs[0], 0)
			r.countOf(nativeclient.CountWrongMailbox, 1)
			stored, err := (&bus.Client{Conn: r.operator.Conn()}).MessageAt(testwait.Context(t), native.MailboxStream, seqs[0])
			if err != nil {
				t.Fatal(err)
			}
			msg := republished(t, stored.Header, stored.Subject, stored.Sequence, 0, stored.Data)
			live, _, _ := r.subjects()
			if err := st.storage.PublishMsg(&nats.Msg{Subject: live, Header: nats.Header(msg.header), Data: msg.data}); err != nil {
				t.Fatal(err)
			}
			if err := st.storage.FlushWithContext(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			r.countOf(nativeclient.CountWrongMailbox, 2)
			inheritedPositionUnchanged(t, r, s, tap)
			if len(host.shown.all()) != 3 {
				t.Fatalf("a live or outside-pending predecessor reached the host: %+v", host.shown.all())
			}
		})
	}
}

func TestLibsVProtocolInheritedRestartReplaysAnUnreportedHandledCopyOnce(t *testing.T) {
	t.Parallel()
	r := newLiveRig(t, false)
	r.position()
	seq := r.writer.SessionCopy(catchuptest.SessionCopy{SessionID: "predecessor", ContextID: r.ctx, Data: r.envelope(1)})
	st := startInheritedStandIn(t, r, true)
	host, tap := r.durableHost(), newWireTap()
	start := func(name string) *nativeclient.Session {
		return r.startWith([]string{r.cluster.Servers[0].URL()}, name, func(cfg *nativeclient.SessionConfig) { tap.on(cfg); cfg.Host = host.run(nil) })
	}
	s := start("inherited-before-crash")
	first := st.call(t, 1)
	st.frame(t, first.request.Request, seq, 0)
	st.answer(t, first, []native.PredecessorSeq{{Session: "predecessor", LastSeq: seq}}, "")
	r.view(s, "handled page and completed own read", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	if err := s.Suspend(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if len(st.tails.all()) != 1 || len(st.calls.all()) != 1 {
		t.Fatalf("progress was reported before the crash: tails %+v, reads %+v", st.tails.all(), st.calls.all())
	}
	s = start("inherited-after-crash")
	second := st.call(t, 2)
	if second.request.Request == first.request.Request || len(second.request.Progress) != 0 || second.request.From != "" {
		t.Fatalf("restart did not begin from service durable progress: %+v", second.request)
	}
	st.frame(t, second.request.Request, seq, 0)
	st.answer(t, second, []native.PredecessorSeq{{Session: "predecessor", LastSeq: seq}}, "")
	awaitRecorded(t, "already-applied inherited replay", host.answers, func(answers []hostAnswer) (bool, bool) {
		return true, len(answers) == 2 && answers[1].outcome == nativeclient.HostAlreadyApplied
	})
	r.view(s, "restart own read complete", func(v nativeclient.ContextView) bool { return v.Held != "" && !v.Reading })
	if shown := host.shown.all(); len(shown) != 1 {
		t.Fatalf("inherited restart repeated a durable effect: %+v", shown)
	}
	r.clock.Advance(sessionPeriods.Heartbeat)
	awaitRecorded(t, "tail reports replayed predecessor progress", st.tails, func(requests []listenerwire.CatchupTailRequest) (bool, bool) {
		for _, req := range requests {
			if slices.Equal(inheritedTailProgress(req), native.ProgressReport{{Session: "predecessor", LastSeq: seq}}) {
				return true, true
			}
		}
		return false, false
	})
	inheritedPositionUnchanged(t, r, s, tap)
}
