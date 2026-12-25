package nativeclient_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

func TestCell7QueuedHandleUnfollowLetsEarlierChangeRecover(t *testing.T) {
	t.Parallel()
	handled := make(chan error, 1)
	r := startPreparedSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil, func(r *sessionRig) {
		r.host.handle = func(ctx context.Context, _ nativeclient.Copy) (nativeclient.HostOutcome, error) {
			err := r.host.withUnfollowRecovery(r.mailbox, func() error { return r.s.UnfollowInEachContext(ctx, originTopic) })
			handled <- err
			return nativeclient.HostApplied, err
		}
	})
	r.connect(3)
	r.readDone()
	followDone := topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}) })
	follow := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	r.frame(r.liveCopyFor(4, 3))
	r.hostCall(1)
	r.answerTopic(follow, listenerwire.CatchupVerbFollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown})
	tail := r.requestOf(listenerwire.CatchupVerbTail, 2)
	b := bindingOf(t, r.ctx, native.ContextChallengeUnknown, lostState, t0)
	answerOn(r, tail, listenerwire.CatchupTailAnswer{RequestID: r.tailRequest(tail), Challenge: &listenerwire.CatchupTailChallenge{ContextChallenge: native.ContextChallenge{Change: r.tailRequest(tail), Challenge: b}}}, listenerwire.EncodeCatchup[listenerwire.CatchupTailAnswer])
	testwait.WithinPolling(t, 3*time.Second, time.Millisecond, "the earlier change's recovery report while Handle waits on its queued unfollow", func() bool { return len(r.host.calls.all()) >= 2 })
	reg := r.requestOf(listenerwire.CatchupVerbRegister, 1)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0}, listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	r.answerTopic(r.requestOf(listenerwire.CatchupVerbFollow, 2), listenerwire.CatchupVerbFollow, nil)
	committedTopic(t, "the earlier follow", followDone)
	r.answerTopic(r.requestOf(listenerwire.CatchupVerbUnfollow, 1), listenerwire.CatchupVerbUnfollow, nil)
	if err := testwait.Receive(t, "Handle's queued unfollow", handled); err != nil {
		t.Fatal(err)
	}
	r.positionAtLeast(4)
}
