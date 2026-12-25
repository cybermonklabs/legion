package nativeclient_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// A scope change's old context O closes once it retired, which ends the overlap of the two
// contexts' connections and has the new context N's connection, the one that survives, flush the
// controls it took (DrainBarrier). That flush fails: the session ends N's connection as a lost one,
// dials it again after ReconnectPeriod, and sends on the new connection a tail check before
// anything else, and the host is handed nothing that the failed connection took after its flush
// failed. Catches: a session that ignores a failed barrier and goes on taking what that connection
// delivers, whose subscriptions may have missed what the server sent while it was away.
func TestAFailedControlBarrierEndsTheSurvivingConnectionAsLost(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 2), nil)
	r.requestOf(listenerwire.CatchupVerbTail, 1)
	n, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic})
	if err != nil || n != contextID(t, "scope-n") {
		t.Fatalf("ChangeScope = %s, %v; want %s", n, err, contextID(t, "scope-n"))
	}
	survivor := r.link()
	if survivor.cid != n {
		t.Fatalf("the newest connection is context %s's, want the new context %s's", survivor.cid, n)
	}
	survivor.refuseDrains(errors.New("flush: the connection was lost"))

	r.answerTail(r.publishedOn(verbSubject(t, listenerwire.CatchupVerbTail, n), 1), 2)
	reg := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, n), 1)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), 8, 2, t0), MailboxStreamID: streamA, AccountedSeq: 2, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	answerOn(r, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)

	testwait.Until(t, "the session to end the connection whose control barrier failed", func() (string, bool) {
		calls, closed := survivor.drainCalls(), survivor.isClosed()
		return fmt.Sprintf("its DrainBarrier was called %d times, and the connection is closed: %t", calls, closed), calls > 0 && closed
	})
	live, err := native.SessionLiveSubject(session, n)
	if err != nil {
		t.Fatal(err)
	}
	mailbox := mailboxOf(t, n)
	late := republished(t, copyHeader(t, mailbox, streamA, 3), mailbox, 3, 2, envelopeBody(t, 3))
	survivor.in <- &nats.Msg{Subject: live, Header: nats.Header(late.header), Data: late.data}

	sent := len(r.published.all())
	r.clock.Advance(rigReconnect)
	redialled := testwait.Until(t, "the new context's connection dialled again", func() (*fakeLink, bool) {
		l := r.link()
		return l, l != survivor && l.cid == n
	})
	first := awaitRecorded(t, "the first request on the redialled connection", r.published, func(all []published) (published, bool) {
		for _, p := range all[sent:] {
			if p.link == redialled {
				return p, true
			}
		}
		return published{}, false
	})
	if first.msg.Subject != verbSubject(t, listenerwire.CatchupVerbTail, n) {
		t.Fatalf("the redialled connection's first request went on %s, want a tail check on %s", first.msg.Subject, verbSubject(t, listenerwire.CatchupVerbTail, n))
	}
	if _, err := r.s.View(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, c := range r.host.calls.all() {
		if c.copy != nil {
			t.Fatalf("the host was handed copy %d of %s, which the connection whose barrier failed took after the failure", c.copy.MailboxSeq, c.copy.MailboxSubject)
		}
	}
}
