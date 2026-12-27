package nativeclient_test

import (
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

type finalAnswerSession struct {
	*sessionRig
	logs       *logtest.Buffer
	inherited  bool
	seq, later uint64
	letters    int
	heartbeats int
}

func startFinalAnswerSession(t *testing.T, inherited bool) *finalAnswerSession {
	t.Helper()
	logs := &logtest.Buffer{}
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
		cfg.Periods.Heartbeat = finalAnswerHeartbeat
	})
	f := &finalAnswerSession{sessionRig: r, logs: logs, inherited: inherited, seq: 3, later: 4}
	if !inherited {
		r.connect(2)
		r.readDone()
		f.bad(3, 2)
		r.frame(r.liveCopyFor(4, 3))
		return f
	}
	f.seq, f.later = 20, 30
	p := r.requestOf(listenerwire.CatchupVerbTail, 1)
	reg := tailRegistration(streamA, t0)
	reg.Watermark.Seq = 2
	answerOn(r, p, listenerwire.CatchupTailAnswer{
		RequestID: r.tailRequest(p),
		Result: &listenerwire.CatchupTailResult{
			MailboxStreamID: streamA, TailSeq: 2, TailAt: r.clock.Now(), PredecessorMail: true,
			Registration: reg,
		},
	}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	f.inheritedPage()
	return f
}

func (f *finalAnswerSession) inheritedPage() {
	f.t.Helper()
	p := f.requestOf(listenerwire.CatchupVerbInherited, 1)
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedRequest](p.msg.Data)
	if err != nil {
		f.t.Fatal(err)
	}
	mailbox := inheritedMailbox(f.t, &rig{ctx: f.ctx}, "predecessor")
	f.frame(serviceFrame(f.t, copyHeader(f.t, mailbox, streamA, f.seq), mailbox, f.seq, streamA, req.Request, 0, []byte("not json")))
	f.frame(serviceFrame(f.t, copyHeader(f.t, mailbox, streamA, f.later), mailbox, f.later, streamA, req.Request, f.seq, envelopeBody(f.t, f.later)))
	answerOn(f.sessionRig, p, listenerwire.CatchupInheritedAnswer{
		RequestID: req.Request,
		Result:    &listenerwire.CatchupInheritedResult{Request: req.Request, Covered: []native.PredecessorSeq{{Session: "predecessor", LastSeq: f.later}}},
	}, listenerwire.EncodeCatchup[listenerwire.CatchupInheritedAnswer])
}

func (f *finalAnswerSession) bad(seq, last uint64) {
	f.t.Helper()
	f.frame(republished(f.t, copyHeader(f.t, f.mailbox, streamA, seq), f.mailbox, seq, last, []byte("not json")))
}

func (f *finalAnswerSession) letter() (published, listenerwire.CatchupDeadLetterRequest) {
	f.t.Helper()
	f.letters++
	p := f.requestOf(listenerwire.CatchupVerbDeadLetter, f.letters)
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](p.msg.Data)
	if err != nil {
		f.t.Fatal(err)
	}
	return p, req
}

func (f *finalAnswerSession) answer(p published, req listenerwire.CatchupDeadLetterRequest, code listenerwire.CatchupRefusalCode) {
	f.t.Helper()
	a := listenerwire.CatchupDeadLetterAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: 900}}
	if code != "" {
		ref := &listenerwire.CatchupRefusal{Code: code}
		if code == listenerwire.CatchupRefusalUnavailable || code == listenerwire.CatchupRefusalTransferPending {
			wait := uint64(2500)
			ref.RetryAfterMs = &wait
		}
		if code == listenerwire.CatchupRefusalRetired {
			seq := retiredAt.Seq
			ref.RetirementSeq = &seq
		}
		a = listenerwire.CatchupDeadLetterAnswer{RequestID: req.RequestID, Refusal: ref}
	}
	body, err := listenerwire.EncodeCatchup(a)
	if err != nil {
		f.t.Fatal(err)
	}
	if refused := f.answerTaken(p, string(body)); refused != "" {
		f.t.Fatalf("Session refused scripted %s answer: %s", code, refused)
	}
}

func finalAnswerCodeCounts(counts []nativeclient.Count, code string) int {
	n := 0
	for _, c := range counts {
		if c.Reason == nativeclient.CountDeadLetterRefused && c.Detail == code {
			n++
		}
	}
	return n
}

func finalAnswerErrors(t *testing.T, logs *logtest.Buffer, seq uint64) int {
	t.Helper()
	n := 0
	for _, line := range logtest.JSONLines(t, logs.String()) {
		if line[slog.LevelKey] == slog.LevelError.String() && line["mailbox_seq"] == float64(seq) {
			n++
		}
	}
	return n
}

func (f *finalAnswerSession) held() {
	f.t.Helper()
	if _, err := f.s.View(testwait.Context(f.t)); err != nil {
		f.t.Fatal(err)
	}
	if calls := f.host.calls.all(); len(calls) != 0 {
		f.t.Fatalf("host calls %+v crossed unresolved copy %d", calls, f.seq)
	}
	p, _, _ := f.bucket.held(f.t)
	if p.MailboxSeq != 2 || p.ReadSeq != 2 || p.SourceSeq != 2 {
		f.t.Fatalf("persisted position %+v crossed unresolved copy %d", p, f.seq)
	}
	for _, sent := range f.published.all() {
		var report native.ProgressReport
		if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupInheritedRequest](sent.msg.Data); err == nil {
			report = req.Progress
		}
		if req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](sent.msg.Data); err == nil {
			report = append(report, inheritedTailProgress(req)...)
		}
		for _, p := range report {
			if p.LastSeq >= f.seq {
				f.t.Fatalf("outgoing progress %+v crossed unresolved copy %d", report, f.seq)
			}
		}
	}
}

func (f *finalAnswerSession) heartbeat() {
	f.t.Helper()
	f.heartbeats++
	f.answerTail(f.requestOf(listenerwire.CatchupVerbTail, f.heartbeats+1), 2)
}

func (f *finalAnswerSession) retry(code listenerwire.CatchupRefusalCode, answers int) (published, listenerwire.CatchupDeadLetterRequest) {
	f.t.Helper()
	p, req := f.letter()
	original := req
	for i := range answers {
		f.answer(p, req, code)
		f.held()
		if n := finalAnswerCodeCounts(f.counts.all(), string(code)); n != i+1 {
			f.t.Fatalf("%s counts %d after %d answers", code, n, i+1)
		}
		if n := finalAnswerErrors(f.t, f.logs, f.seq); n != 1 {
			f.t.Fatalf("copy %d has %d ERRORs after %d unexpected answers, want one", f.seq, n, i+1)
		}
		at := f.clock.Now().Add(finalAnswerHeartbeat)
		f.clock.AwaitArmedAt(f.t, "configured dead-letter heartbeat", at)
		f.clock.Advance(finalAnswerHeartbeat - time.Nanosecond)
		f.held()
		if n := len(f.deadLetterRequests()); n != f.letters {
			f.t.Fatalf("%d requests before heartbeat, want %d", n, f.letters)
		}
		f.clock.Advance(time.Nanosecond)
		p, req = f.letter()
		f.heartbeat()
		want := original
		want.RequestID = req.RequestID
		if req != want || req.RequestID == original.RequestID {
			f.t.Fatalf("retry %+v, want original copy %+v under a new request id", req, original)
		}
	}
	return p, req
}

func (f *finalAnswerSession) deadLetterRequests() []listenerwire.CatchupDeadLetterRequest {
	f.t.Helper()
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbDeadLetter), session, f.ctx)
	if err != nil {
		f.t.Fatal(err)
	}
	var requests []listenerwire.CatchupDeadLetterRequest
	for _, p := range f.published.all() {
		if p.msg.Subject == subject {
			req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](p.msg.Data)
			if err != nil {
				f.t.Fatal(err)
			}
			requests = append(requests, req)
		}
	}
	return requests
}

func (f *finalAnswerSession) completed(outcome native.PositionOutcome) {
	f.t.Helper()
	if c := f.hostCall(1); c.copy == nil || c.copy.MailboxSeq != f.later {
		f.t.Fatalf("host call %+v, want later copy %d after completion", c, f.later)
	}
	if !f.inherited {
		f.positionAtLeast(f.later)
		f.bucket.mu.Lock()
		writes := slices.Clone(f.bucket.writes)
		f.bucket.mu.Unlock()
		if !slices.ContainsFunc(writes, func(p native.NativePosition) bool {
			return p.MailboxSeq == f.seq && p.ReadSeq == f.seq && p.Outcome == outcome && p.SourceSeq == 2 && p.SourceStreamID == sourceStream
		}) {
			f.t.Fatalf("persisted writes %+v lack copy %d with outcome %s and original source", writes, f.seq, outcome)
		}
		return
	}
	f.read(f.requestOf(listenerwire.CatchupVerbCatchup, 1), 2)
	f.readDone()
	f.clock.Advance(finalAnswerHeartbeat)
	p := f.requestOf(listenerwire.CatchupVerbTail, f.heartbeats+2)
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupTailRequest](p.msg.Data)
	if err != nil {
		f.t.Fatal(err)
	}
	if report := inheritedTailProgress(req); !slices.Equal(report, native.ProgressReport{{Session: "predecessor", LastSeq: f.later}}) {
		f.t.Fatalf("completed predecessor report %+v, want %d", report, f.later)
	}
	f.answerTail(p, 2)
	if p, _, _ := f.bucket.held(f.t); p.MailboxSeq != 2 || p.ReadSeq != 2 || p.SourceSeq != 2 {
		f.t.Fatalf("predecessor completion moved own persisted position: %+v", p)
	}
}

func TestGoVFinalAnswerClasses(t *testing.T) {
	t.Parallel()
	for _, inherited := range []bool{false, true} {
		lane := map[bool]string{false: "own", true: "predecessor"}[inherited]
		for _, code := range finalAnswerTerminalCodes {
			t.Run(lane+"/"+string(code), func(t *testing.T) {
				f := startFinalAnswerSession(t, inherited)
				p, req := f.letter()
				f.answer(p, req, code)
				f.completed(native.OutcomeAccounted)
				if finalAnswerCodeCounts(f.counts.all(), string(code)) != 1 || finalAnswerErrors(t, f.logs, f.seq) != 1 || len(f.deadLetterRequests()) != 1 {
					t.Fatalf("terminal counts/logs/requests: %+v; %s; %+v", f.counts.all(), f.logs, f.deadLetterRequests())
				}
			})
		}
		for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalUnavailable, listenerwire.CatchupRefusalTransferPending} {
			t.Run(lane+"/"+string(code), func(t *testing.T) {
				f := startFinalAnswerSession(t, inherited)
				p, req := f.letter()
				f.answer(p, req, code)
				f.held()
				at := f.clock.Now().Add(2500 * time.Millisecond)
				f.clock.AwaitArmedAt(t, "service retry interval", at)
				f.clock.Advance(2500*time.Millisecond - time.Nanosecond)
				f.held()
				if len(f.deadLetterRequests()) != 1 {
					t.Fatal("retry preceded retry_after_ms")
				}
				f.clock.Advance(time.Nanosecond)
				p, again := f.letter()
				if again.RequestID == req.RequestID || again.MailboxSeq != req.MailboxSeq || !again.StoredAt.Equal(req.StoredAt) {
					t.Fatalf("retry %+v did not preserve copy %+v", again, req)
				}
				f.answer(p, again, "")
				f.completed(native.OutcomeRefused)
				if finalAnswerErrors(t, f.logs, f.seq) != 0 {
					t.Fatalf("ordinary retry produced ERRORs: %s", f.logs)
				}
			})
		}
		for _, code := range []listenerwire.CatchupRefusalCode{listenerwire.CatchupRefusalRetired, listenerwire.CatchupRefusalUnknown} {
			t.Run(lane+"/"+string(code), func(t *testing.T) {
				f := startFinalAnswerSession(t, inherited)
				p, req := f.letter()
				f.answer(p, req, code)
				f.held()
				tail := f.requestOf(listenerwire.CatchupVerbTail, 2)
				reason, kind := native.ContextChallengeUnknown, nativeclient.GapContextUnknown
				if code == listenerwire.CatchupRefusalRetired {
					reason, kind = native.ContextChallengeRetired, nativeclient.GapContextRetired
				}
				binding := bindingOf(t, f.ctx, reason, lostState, f.clock.Now())
				answerOn(f.sessionRig, tail, listenerwire.CatchupTailAnswer{RequestID: f.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{
					ContextChallenge: native.ContextChallenge{Change: f.tailRequest(tail), Challenge: binding},
				}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
				if c := f.hostCall(1); c.gap == nil || c.gap.Kind != kind || c.gap.RecordKey != recordKeyOf(t, binding) {
					t.Fatalf("recovery host call %+v, want the challenge's %s", c, kind)
				}
				reg := f.registerRequest(f.requestOf(listenerwire.CatchupVerbRegister, 1))
				if reg.Acknowledges == nil || recordKeyOf(t, *reg.Acknowledges) != recordKeyOf(t, binding) {
					t.Fatalf("recovery registration %+v, want the challenge's binding acknowledged", reg)
				}
				if finalAnswerErrors(t, f.logs, f.seq) != 0 || finalAnswerCodeCounts(f.counts.all(), string(code)) != 0 {
					t.Fatalf("context recovery became terminal or unexpected: %+v; %s", f.counts.all(), f.logs)
				}
			})
		}
	}
}

func TestGoVFinalAnswerRetryAndLogging(t *testing.T) {
	t.Parallel()
	for _, inherited := range []bool{false, true} {
		for _, code := range finalAnswerHeldCodes {
			t.Run(map[bool]string{false: "own", true: "predecessor"}[inherited]+"/"+string(code), func(t *testing.T) {
				f := startFinalAnswerSession(t, inherited)
				p, req := f.retry(code, 3)
				f.answer(p, req, "")
				f.completed(native.OutcomeRefused)
				if n := finalAnswerErrors(t, f.logs, f.seq); n != 1 {
					t.Fatalf("durable success added ERROR: %d; %s", n, f.logs)
				}
			})
		}
		t.Run(map[bool]string{false: "own", true: "predecessor"}[inherited]+"/later terminal", func(t *testing.T) {
			f := startFinalAnswerSession(t, inherited)
			p, req := f.retry(listenerwire.CatchupRefusalNotNative, 1)
			f.answer(p, req, listenerwire.CatchupRefusalBadRequest)
			f.completed(native.OutcomeAccounted)
			if finalAnswerErrors(t, f.logs, f.seq) != 2 || finalAnswerCodeCounts(f.counts.all(), "bad_request") != 1 {
				t.Fatalf("later final answer lacks separate ERROR/count: %+v; %s", f.counts.all(), f.logs)
			}
		})
		t.Run(map[bool]string{false: "own", true: "predecessor"}[inherited]+"/malformed answer", func(t *testing.T) {
			f := startFinalAnswerSession(t, inherited)
			p, req := f.letter()
			at := f.clock.Now()
			if refused := f.answerTaken(p, fmt.Sprintf(`{"request_id":%q,"refusal":{"code":"a_code_of_tomorrow"}}`, req.RequestID)); refused == "" {
				t.Fatal("Session decoded an unlisted dead-letter code")
			}
			f.held()
			f.clock.Advance(sessionPeriods.CatchupAnswer - time.Nanosecond)
			f.held()
			if len(f.deadLetterRequests()) != 1 {
				t.Fatal("malformed answer caused an early retry")
			}
			f.clock.Advance(time.Nanosecond)
			p, again := f.letter()
			if f.clock.Now().Sub(at) != sessionPeriods.CatchupAnswer || again.RequestID == req.RequestID || again.MailboxSeq != req.MailboxSeq {
				t.Fatalf("malformed-answer retry %+v after %s", again, f.clock.Now().Sub(at))
			}
			for _, c := range f.counts.all() {
				if c.Detail == "a_code_of_tomorrow" {
					t.Fatalf("unlisted code became count label: %+v", c)
				}
			}
			f.heartbeat()
			f.answer(p, again, "")
			f.completed(native.OutcomeRefused)
			if finalAnswerErrors(t, f.logs, f.seq) != 0 {
				t.Fatalf("malformed answer produced ERROR: %s", f.logs)
			}
		})
	}
}

func TestGoVFinalAnswerPerCopyAndPerContextRun(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	for run := range 2 {
		r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
			cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
			cfg.Periods.Heartbeat = finalAnswerHeartbeat
		})
		f := &finalAnswerSession{sessionRig: r, logs: logs, seq: 3}
		r.connect(2)
		r.readDone()
		for i, seq := range []uint64{3, 4} {
			f.bad(seq, seq-1)
			p, req := f.letter()
			f.answer(p, req, listenerwire.CatchupRefusalNotNative)
			if n := finalAnswerErrors(t, logs, seq); n != run+1 {
				t.Fatalf("copy %d has %d ERRORs in run %d, want %d", seq, n, run+1, run+1)
			}
			f.clock.AwaitArmedAt(t, "held copy retry", f.clock.Now().Add(finalAnswerHeartbeat))
			f.clock.Advance(finalAnswerHeartbeat)
			p, req = f.letter()
			f.answerTail(f.requestOf(listenerwire.CatchupVerbTail, i+2), seq-1)
			f.answer(p, req, "")
			f.positionAtLeast(seq)
			if n := finalAnswerErrors(t, logs, seq); n != run+1 {
				t.Fatalf("durable success added an ERROR for copy %d: %s", seq, logs)
			}
		}
		if err := r.s.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestGoVFinalAnswerImmediatePositionAndRestart(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), func(cfg *nativeclient.SessionConfig) {
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})
	r.connect(2)
	r.readDone()
	f := &finalAnswerSession{sessionRig: r, logs: logs}
	f.bad(3, 2)
	p, req := f.letter()
	f.answer(p, req, listenerwire.CatchupRefusalBadRequest)
	position, _, _ := r.positionAtLeast(3)
	if position.MailboxSeq != 3 || position.ReadSeq != 3 || position.Outcome != native.OutcomeAccounted || position.SourceSeq != 2 {
		t.Fatalf("terminal copy with no later mail persisted %+v", position)
	}
	if err := r.s.Close(); err != nil {
		t.Fatal(err)
	}
	restarted := startSessionRig(t, &position, nil)
	restarted.connect(3)
	restarted.readDone()
	restarted.frame(restarted.liveCopyFor(3, 2))
	restarted.countOf(nativeclient.CountDuplicate, 1)
	if len(restarted.host.calls.all()) != 0 || len((&finalAnswerSession{sessionRig: restarted}).deadLetterRequests()) != 0 {
		t.Fatal("restart repeated the terminal copy")
	}
	if finalAnswerErrors(t, logs, 3) != 1 || finalAnswerCodeCounts(r.counts.all(), "bad_request") != 1 {
		t.Fatalf("terminal logs/counts %+v; %s", r.counts.all(), logs)
	}
}

func TestGoVFinalAnswerReadyRoleContinues(t *testing.T) {
	t.Parallel()
	logs := &logtest.Buffer{}
	r := startReasonsRigWith(t, func(cfg *nativeclient.SessionConfig) {
		cfg.Periods.Heartbeat = finalAnswerHeartbeat
		cfg.Logger = slog.New(slog.NewJSONHandler(logs, nil))
	})
	r.readDone()
	f := &finalAnswerSession{sessionRig: r.sessionRig, logs: logs, seq: 3}
	f.bad(3, 2)
	p, req := f.letter()
	f.answer(p, req, listenerwire.CatchupRefusalNotNative)
	r.drainB()
	if v := r.roleView(r.ctx, projectB); v.Committed != 12 || v.Pending != 0 {
		t.Fatalf("independent role receipts did not complete: %+v", v)
	}
	if p, _, _ := r.bucket.held(t); p.MailboxSeq != 2 {
		t.Fatalf("ready role mail passed held session copy: %+v", p)
	}
	f.clock.AwaitArmedAt(t, "held session copy retry", f.clock.Now().Add(finalAnswerHeartbeat))
	f.clock.Advance(finalAnswerHeartbeat)
	p, req = f.letter()
	f.heartbeat()
	f.answer(p, req, "")
	if p, _, _ := r.positionAtLeast(3); p.Outcome != native.OutcomeRefused {
		t.Fatalf("durable completion wrote %+v, want copy 3 refused", p)
	}
	if n := finalAnswerErrors(t, logs, 3); n != 1 {
		t.Fatalf("copy 3 has %d ERRORs, want 1:\n%s", n, logs)
	}
}
