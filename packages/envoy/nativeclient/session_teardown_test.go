package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// A follow staged in parts is in flight when the session is suspended, and the host still handles
// copy 4, so the suspension keeps the connection open until that Handle returns. The answer to the
// follow's first part arrives after the suspension: the session sends no later body of that
// change, neither its next part nor its manifest. Suspend on a cancelled ctx returns once the
// session's loop has its input, so the part answer reaches the loop after the suspension, and a
// refused control behind it on the same connection shows, once counted, that the loop took it.
// Catches: a suspension that leaves the staged change's request live, so a late part answer
// publishes the change's next body.
func TestSuspendSendsNoLaterBodyOfAStagedFollow(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
	r.host.hold = make(chan struct{})
	release := sync.OnceFunc(func() { close(r.host.hold) })
	t.Cleanup(release)
	r.connect(3)
	r.readDone()
	topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, stagedTopics()) })
	part := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	req, err := native.DecodeContextPartRequest(part.msg.Data)
	if err != nil {
		t.Fatalf("the follow went as no part request: %v", err)
	}
	r.frame(r.liveCopyFor(4, 3))
	if call := r.hostCall(1); call.copy == nil || call.copy.MailboxSeq != 4 {
		t.Fatalf("the host was given %+v, want copy 4, whose held Handle keeps the suspended session's connection open", call)
	}
	subject := verbSubject(t, listenerwire.CatchupVerbFollow, r.ctx)
	bodies := func() []string {
		var got []string
		for _, sent := range []struct {
			what string
			all  []published
		}{{"", r.published.all()}, {" (the closed link refused it)", r.afterClose.all()}} {
			for _, p := range sent.all {
				if p.msg.Subject != subject {
					continue
				}
				if later, err := native.DecodeContextPartRequest(p.msg.Data); err == nil && later.Change == req.Change {
					got = append(got, fmt.Sprintf("a part of %d items%s", len(later.Items), sent.what))
				} else if manifest, err := native.DecodeContextManifest(p.msg.Data); err == nil && manifest.Change == req.Change {
					got = append(got, "the manifest"+sent.what)
				}
			}
		}
		return got
	}
	before := len(bodies())
	cancelled, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if err := r.s.Suspend(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("Suspend on a cancelled context returned %v, want context.Canceled", err)
	}
	refused := r.countsOf(nativeclient.CountControlRefused)
	answerOn(r, part, native.ContextPartAnswer{Change: req.Change, Stored: uint64(len(req.Items))}, native.EncodeContextPartAnswer)
	r.inject(&nats.Msg{Subject: controlSubject(), Data: []byte(`{"v":1,"type":"replay"}`)})
	r.countOf(nativeclient.CountControlRefused, refused+1)
	if r.link().isClosed() {
		t.Fatal("the suspended session closed its connection while the host still handled copy 4")
	}
	if got := bodies(); len(got) != before {
		t.Fatalf("after Suspend, with copy 4's Handle still running, the late answer to part 1 of follow change %s published %d more bodies of that change: %s",
			req.Change, len(got)-before, strings.Join(got[before:], ", "))
	}
	release()
	testwait.Until(t, "the suspended session's connection closed once the host returned", func() (bool, bool) {
		closed := r.link().isClosed()
		return closed, closed
	})
}

// A follow staged in parts loses its first part's answer while a tail check's challenge leaves the
// context unregistered, so its next attempt cannot go: a live frame of another identity starts a
// tail check, a challenge answers it, and the host holds the challenge's report. After EndSession,
// a late answer to that part sends no further part or manifest; a refused control behind it on the
// same connection shows, once counted, that the session took it. Catches: an attempt whose answer
// is lost and which the machine forgets without a DropChange, so the session keeps its staged
// request and publishes the change's next body after the end.
func TestALateStagedPartOfAChangeAttemptLostWhileChallengedSendsNothingAfterTheEnd(t *testing.T) {
	t.Parallel()
	topics := make([]string, 180)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.agent.INFRA.%03d%s", i, strings.Repeat("x", 3500))
	}
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3),
		func(c *nativeclient.SessionConfig) { c.HostAnswer = 24 * time.Hour },
		func(r *sessionRig) { r.host.reportHold = make(chan struct{}) })
	r.connect(3)
	r.readDone()
	follows, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbFollow), session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, topics) })
	part := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	req, err := native.DecodeContextPartRequest(part.msg.Data)
	if err != nil {
		t.Fatalf("precondition: the follow's first body is no part request: %v", err)
	}

	r.frame(republished(t, copyHeader(t, r.mailbox, streamB, 5), r.mailbox, 5, 0, envelopeBody(t, 5)))
	tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
	id := r.tailRequest(tail)
	b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, r.clock.Now())
	answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: id, Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: id, Challenge: b}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	if call := r.hostCall(1); call.gap == nil || call.gap.Kind != nativeclient.GapContextUnknown {
		t.Fatalf("precondition: host call %+v, want the challenge's report, which the host holds", call)
	}

	r.clock.Advance(sessionPeriods.CatchupAnswer)
	if _, err := r.s.View(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	sent := 0
	for _, p := range r.published.all() {
		if p.msg.Subject == follows {
			sent++
		}
	}
	if sent != 1 {
		t.Fatalf("precondition: %d follow bodies went by the attempt's timeout, want only the first part", sent)
	}

	_ = endOf(t, r.s)
	r.requestOf(listenerwire.CatchupVerbRetire, 1)
	before := len(r.published.all())
	answerOn(r, part, native.ContextPartAnswer{Change: req.Change, Stored: uint64(len(req.Items))}, native.EncodeContextPartAnswer)
	r.inject(&nats.Msg{Subject: controlSubject(), Data: []byte(`{"v":1,"type":"replay"}`)})
	r.countOf(nativeclient.CountControlRefused, 1)
	for _, p := range r.published.all()[before:] {
		if p.msg.Subject == follows {
			t.Fatalf("after EndSession, a late part answer to the follow attempt that timed out while the context was challenged sent the change's next body (%d bytes on %s)", len(p.msg.Data), p.msg.Subject)
		}
	}
}

// A follow staged in parts loses its first part's answer, and its retry sends that part again
// under the same change id on a reply token of its own. The late answer to the lost attempt's part
// then sends no later body of the change, neither a part nor the manifest, while the retry's
// answer sends its next part. Once EndSession has ended the change, late answers on every token the
// change used, the lost attempt's and each of the retry's, send no body either: every live request
// of the session belongs to the change's one current attempt, and the end drops that one. A refused
// control behind each answer on the same connection shows, once counted, that the session took it.
// Catches: a retry that leaves the lost attempt's request live beside its own, so either answer
// moves the shared staging on, and an end that drops a request other than the one in flight.
func TestALateAnswerToALostStagedAttemptOrItsEndedRetrySendsNoBody(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
	r.connect(3)
	r.readDone()
	topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, stagedTopics()) })
	lost := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	first, err := native.DecodeContextPartRequest(lost.msg.Data)
	if err != nil {
		t.Fatalf("precondition: the follow went as no part request: %v", err)
	}
	subject := verbSubject(t, listenerwire.CatchupVerbFollow, r.ctx)
	bodies := func() int {
		n := 0
		for _, p := range r.published.all() {
			if p.msg.Subject != subject {
				continue
			}
			if part, err := native.DecodeContextPartRequest(p.msg.Data); err == nil && part.Change == first.Change {
				n++
			} else if manifest, err := native.DecodeContextManifest(p.msg.Data); err == nil && manifest.Change == first.Change {
				n++
			}
		}
		return n
	}
	partAnswer := func(p published) {
		t.Helper()
		part, err := native.DecodeContextPartRequest(p.msg.Data)
		if err != nil {
			t.Fatalf("precondition: %s carries no part request: %v", p.msg.Reply, err)
		}
		answerOn(r, p, native.ContextPartAnswer{Change: part.Change, Stored: uint64(len(part.Items))}, native.EncodeContextPartAnswer)
	}
	barrier := func() {
		t.Helper()
		refused := r.countsOf(nativeclient.CountControlRefused)
		r.inject(&nats.Msg{Subject: controlSubject(), Data: []byte(`{"v":1,"type":"replay"}`)})
		r.countOf(nativeclient.CountControlRefused, refused+1)
	}

	r.clock.Advance(sessionPeriods.CatchupAnswer)
	retry := r.requestOf(listenerwire.CatchupVerbFollow, 2)
	if string(retry.msg.Data) != string(lost.msg.Data) || retry.msg.Reply == lost.msg.Reply {
		t.Fatalf("precondition: the retry after the lost answer went on %s, want the same first part on a reply token other than %s", retry.msg.Reply, lost.msg.Reply)
	}
	before := bodies()
	partAnswer(lost)
	barrier()
	if got := bodies(); got != before {
		t.Fatalf("the late answer to the lost attempt's first part, on %s, sent %d more bodies of change %s beside its retry", lost.msg.Reply, got-before, first.Change)
	}
	partAnswer(retry)
	next := r.requestOf(listenerwire.CatchupVerbFollow, 3)
	if got := bodies(); got != before+1 {
		t.Fatalf("precondition: the retry's answer sent %d more bodies, want its one next part", got-before)
	}

	_ = endOf(t, r.s)
	r.requestOf(listenerwire.CatchupVerbRetire, 1)
	before = bodies()
	for _, p := range []published{lost, retry, next} {
		partAnswer(p)
		barrier()
		if got := bodies(); got != before {
			t.Fatalf("after EndSession, a late answer on %s sent %d more bodies of change %s: a request of the change was still live", p.msg.Reply, got-before, first.Change)
		}
	}
}
