package nativeclient_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestGoVUnopenedHostAnswerValidation(t *testing.T) {
	t.Parallel()
	var attempts atomic.Uint32
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil, func(r *sessionRig) {
		r.host.handle = func(_ context.Context, c nativeclient.Copy) (nativeclient.HostOutcome, error) {
			if !c.StoredAt.Equal(storedAt(c.MailboxSeq)) {
				t.Errorf("copy %d stored time %s, want %s", c.MailboxSeq, c.StoredAt, storedAt(c.MailboxSeq))
			}
			if c.MailboxSeq != 3 {
				return nativeclient.HostApplied, nil
			}
			switch attempts.Add(1) {
			case 1:
				return nativeclient.HostOutcome("expired"), nil
			case 2:
				return nativeclient.HostUnopened, errors.New("host has not saved its answer")
			default:
				return nativeclient.HostUnopened, nil
			}
		}
	})
	r.connect(2)
	r.readDone()
	r.frame(r.liveCopyFor(3, 2))
	r.frame(r.liveCopyFor(4, 3))
	for n := 1; n <= 2; n++ {
		r.hostCall(n)
		at := r.clock.Now().Add(sessionPeriods.Retry)
		testwait.Until(t, "the host's wait after an invalid answer", func() (nativeclient.ContextView, bool) {
			for _, p := range r.published.all() {
				if p.msg.Subject == serviceSubjectForSession(t, listenerwire.CatchupVerbDeadLetter, session, r.ctx) {
					t.Fatalf("invalid answer %d sent a dead letter: %s", n, p.msg.Data)
				}
			}
			v, err := r.s.View(testwait.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			return v, v.HostWaiting
		})
		r.clock.AwaitArmedAt(t, "invalid host answer retry", at)
		if p, _, _ := r.bucket.held(t); p.MailboxSeq != 2 || p.ReadSeq != 2 {
			t.Fatalf("invalid answer %d completed the message: %+v", n, p)
		}
		if calls := r.host.calls.all(); len(calls) != n {
			t.Fatalf("invalid answer %d released later mail: %+v", n, calls)
		}
		r.clock.Advance(sessionPeriods.Retry)
	}
	p := r.requestOf(listenerwire.CatchupVerbDeadLetter, 1)
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupDeadLetterRequest](p.msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	if req.Reason != native.UnopenedReason || req.MailboxSeq != 3 || !req.StoredAt.Equal(storedAt(3)) {
		t.Fatalf("valid unopened answer sent %+v, want copy 3 with its original stored time", req)
	}
	answerOn(r, p, listenerwire.CatchupDeadLetterAnswer{RequestID: req.RequestID, Result: &listenerwire.CatchupRecordResult{RecordSeq: 900}}, listenerwire.EncodeCatchup[listenerwire.CatchupDeadLetterAnswer])
	if next := r.hostCall(4); next.copy == nil || next.copy.MailboxSeq != 4 {
		t.Fatalf("after durable unopened completion host call %+v, want later copy 4", next)
	}
	r.positionAtLeast(4)
}

func TestGoVUnopenedIsNotAReportGapAnswer(t *testing.T) {
	t.Parallel()
	var reports atomic.Uint32
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil, func(r *sessionRig) {
		r.host.report = func(context.Context, nativeclient.Gap) (nativeclient.HostOutcome, error) {
			if reports.Add(1) == 1 {
				return nativeclient.HostUnopened, nil
			}
			return nativeclient.HostApplied, nil
		}
	})
	r.connect(2)
	r.readDone()
	r.frame(republished(t, gapHeader(streamA, native.GapKindRepositoryWithheld), r.mailbox, 3, 2, nil))
	r.frame(r.liveCopyFor(4, 3))
	if c := r.hostCall(1); c.gap == nil {
		t.Fatalf("first host call %+v, want a gap report", c)
	}
	r.clock.AwaitArmedAt(t, "unaccepted report answer retry", r.clock.Now().Add(sessionPeriods.Retry))
	if p, _, _ := r.bucket.held(t); p.MailboxSeq != 2 || p.ReadSeq != 2 {
		t.Fatalf("unopened report answer passed the gap: %+v", p)
	}
	if calls := r.host.calls.all(); len(calls) != 1 {
		t.Fatalf("unopened report answer released later mail: %+v", calls)
	}
	r.clock.Advance(sessionPeriods.Retry)
	if c := r.hostCall(2); c.gap == nil || c.gap.MailboxSeq != 3 {
		t.Fatalf("retry %+v, want the same gap", c)
	}
	if c := r.hostCall(3); c.copy == nil || c.copy.MailboxSeq != 4 {
		t.Fatalf("after saved report host call %+v, want later copy 4", c)
	}
	r.positionAtLeast(4)
	for _, p := range r.published.all() {
		if p.msg.Subject == serviceSubjectForSession(t, listenerwire.CatchupVerbDeadLetter, session, r.ctx) {
			t.Fatalf("reportGap sent a dead letter: %s", p.msg.Data)
		}
	}
}

func serviceSubjectForSession(t *testing.T, verb listenerwire.CatchupVerb, sid, cid string) string {
	t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), sid, cid)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}
