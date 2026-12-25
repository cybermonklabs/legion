package nativeclient_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// A first write after a start that read no record meets the record the leader holds at
// mailbox_seq 20. The session takes that record as the leader confirms it, whatever a replica's
// read gives, here the bytes the write attempted: after the write's refusal, and after a refusal
// whose answer was lost. Catches: a session that takes a replica's copy of its own attempt for the
// leader's record, lowers mailbox_seq to it and shows the copies up to 20 again.
func TestAFirstWriteConflictTakesTheLeadersRecordWhateverAReadEchoes(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "refused", true: "refusal lost"}[lost], func(t *testing.T) {
			t.Parallel()
			ctx := contextID(t, "scope-o")
			r := startPreparedSessionRig(t, nil, nil, func(r *sessionRig) {
				r.bucket.put(t, *activatedPosition(ctx, 20))
				r.bucket.staleReads = []nativeclient.PositionRead{{}}
				r.bucket.echo = 1
				r.bucket.loseRefusal = lost
			})
			r.answerTail(r.requestOf(listenerwire.CatchupVerbTail, 1), 21)
			reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
			answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 20, t0), MailboxStreamID: streamA, AccountedSeq: 20, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
			read := r.requestOf(listenerwire.CatchupVerbCatchup, 1)
			if cursor := cursorOf(r.catchupRequest(read)); cursor < 20 {
				t.Fatalf("the first read starts at %d, want the leader's mailbox_seq 20", cursor)
			}
			r.frame(r.liveCopyFor(20, 19))
			r.read(read, 21, 21)
			if call := r.hostCall(1); call.copy == nil || call.copy.MailboxSeq != 21 {
				t.Fatalf("the host was given %+v, want copy 21 alone", call)
			}
		})
	}
}

// stagedTopics are enough follows that a change of them goes as part requests.
func stagedTopics() []string {
	topics := make([]string, 180)
	for i := range topics {
		topics[i] = fmt.Sprintf("notifications.agent.INFRA.%03d%s", i, strings.Repeat("x", 3500))
	}
	return topics
}

// lateAnswerSendsNothing answers part request part of change verb on context cid, whose change the
// machine ended, and requires the session to take the answer for no request and to send no later
// body of that change.
func (r *sessionRig) lateAnswerSendsNothing(part published, verb listenerwire.CatchupVerb, cid string) {
	r.t.Helper()
	req, err := native.DecodeContextPartRequest(part.msg.Data)
	if err != nil {
		r.t.Fatalf("the change went as no part request: %v", err)
	}
	subject := verbSubject(r.t, verb, cid)
	sentOfChange := func() int {
		n := 0
		for _, p := range r.published.all() {
			if p.msg.Subject != subject {
				continue
			}
			if later, err := native.DecodeContextPartRequest(p.msg.Data); err == nil && later.Change == req.Change {
				n++
			} else if manifest, err := native.DecodeContextManifest(p.msg.Data); err == nil && manifest.Change == req.Change {
				n++
			}
		}
		return n
	}
	before := sentOfChange()
	answerOn(r, part, native.ContextPartAnswer{Change: req.Change, Stored: uint64(len(req.Items))}, native.EncodeContextPartAnswer)
	unmatched := testwait.Until(r.t, "the late part answer taken or its next body sent", func() (bool, bool) {
		dropped := r.countsOf(nativeclient.CountReplyUnmatched) > 0
		return dropped, dropped || sentOfChange() > before
	})
	if !unmatched || sentOfChange() != before {
		r.t.Fatalf("the session sent %d more bodies of %s change %s, which the machine ended", sentOfChange()-before, verb, req.Change)
	}
}

// A follow staged in parts whose context a scope change stops ends with ErrContextLeaving, and a
// late answer to its part sends none of its later bodies. Catches: an adapter that keeps the
// ended change's request and commits the change on the leaving context.
func TestAScopeChangeStopsTheOldContextsStagedChange(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
	r.connect(3)
	r.readDone()
	done := topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, stagedTopics()) })
	part := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	if _, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the follow", done); !errors.Is(err, nativeclient.ErrContextLeaving) {
		t.Fatalf("the follow returned %v, want ErrContextLeaving", err)
	}
	r.lateAnswerSendsNothing(part, listenerwire.CatchupVerbFollow, r.ctx)
}

// A registration staged in parts that a challenge ends sends none of its later bodies when its
// part's answer comes while the host holds the challenge's report, and the registration that
// acknowledges the challenge goes under a new change id once the host answers. Catches: an adapter
// that goes on staging a registration the machine ended.
func TestAChallengeStopsAStagedRegistration(t *testing.T) {
	t.Parallel()
	topics := stagedTopics()
	r := startPreparedSessionRig(t, nil, func(c *nativeclient.SessionConfig) { c.Topics = topics }, func(r *sessionRig) {
		r.host.reportHold = make(chan struct{})
	})
	part := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	tail := r.requestOf(listenerwire.CatchupVerbTail, 1)
	b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
	answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	if call := r.hostCall(1); call.gap == nil || call.gap.RecordKey != recordKeyOf(t, b) {
		t.Fatalf("the host was given %+v, want the challenge's report", call)
	}
	r.lateAnswerSendsNothing(part, listenerwire.CatchupVerbRegister, r.ctx)
	close(r.host.reportHold)
	first, err := native.DecodeContextPartRequest(part.msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	next := r.requestOf(listenerwire.CatchupVerbRegister, 2)
	if again, err := native.DecodeContextPartRequest(next.msg.Data); err != nil || again.Change == first.Change {
		t.Fatalf("the registration after the report went as %+v (%v), want one under a new change id", again, err)
	}
}

// The fake host takes, during a Handle's unfollow recovery, only a report of that context keyed by
// a challenge the context took, and records any other report there as an overlap. Catches: a host
// stand-in that takes any report during the recovery.
func TestTheFakeHostTakesOnlyTheRecoverysChallengeReportDuringAHandle(t *testing.T) {
	t.Parallel()
	ctx := contextID(t, "scope-o")
	mailbox := mailboxOf(t, ctx)
	for _, tc := range []struct {
		name      string
		key       string
		violation bool
	}{
		{name: "the challenge's report", key: "challenge-key"},
		{name: "another report", key: "other-key", violation: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newFakeHost()
			h.challengeKeys = func(string) []string { return []string{"challenge-key"} }
			h.handle = func(c context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
				return nativeclient.HostApplied, h.withUnfollowRecovery(mailbox, func() error {
					_, err := h.ReportGap(c, nativeclient.Gap{Kind: nativeclient.GapContextUnknown, Context: ctx, RecordKey: tc.key})
					return err
				})
			}
			if _, err := h.Handle(t.Context(), nativeclient.Copy{MailboxSubject: mailbox}); err != nil {
				t.Fatal(err)
			}
			if got := len(h.violations) > 0; got != tc.violation {
				t.Fatalf("violations %q, want a violation %t", h.violations, tc.violation)
			}
		})
	}
}
