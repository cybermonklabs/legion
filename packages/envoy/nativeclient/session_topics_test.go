package nativeclient_test

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// UnfollowInEachContext, the call a host makes when it handles subscription.removed, drops one
// topic from the follows of each context the session holds. With one context, the unfollow goes on
// that context's verb subject and the call returns at its commit, the view's follows without the
// topic. After a scope change, it goes on the new context's subject and on none of the old one's,
// which leaves and takes no change, and a refusal no retry changes is returned naming the new
// context, with nothing of the old one's leaving. Catches: an unfollow of the context the session
// started with alone, the old context's leaving taken as the call's failure, and a call that
// returns before each context's change has ended.
func TestUnfollowInEachContextDropsTheTopicFromEveryContextTheSessionHolds(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
	r.connect(3)
	r.readDone()

	done := topicCall(func() error { return r.s.UnfollowInEachContext(testwait.Context(t), originTopic) })
	first := r.requestOf(listenerwire.CatchupVerbUnfollow, 1)
	if req := r.topicRequest(first, listenerwire.CatchupVerbUnfollow); !slices.Equal(req.Topics, []string{originTopic}) {
		t.Fatalf("the unfollow went as %+v, want the topic %s alone", req, originTopic)
	}
	pendingTopic(t, "the unfollow in each context", done)
	r.answerTopic(first, listenerwire.CatchupVerbUnfollow, nil)
	committedTopic(t, "the unfollow in each context", done)
	if v, err := r.s.View(testwait.Context(t)); err != nil || slices.Contains(v.Topics, originTopic) {
		t.Fatalf("after the unfollow's commit the view shows follows %q (%v), want none of %s", v.Topics, err, originTopic)
	}

	moved, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{extraTopic})
	if err != nil {
		t.Fatalf("ChangeScope: %v", err)
	}
	register, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), session, moved)
	if err != nil {
		t.Fatal(err)
	}
	reg := r.publishedOn(register, 1)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0},
		listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])

	done = topicCall(func() error { return r.s.UnfollowInEachContext(testwait.Context(t), extraTopic) })
	unfollow, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbUnfollow), session, moved)
	if err != nil {
		t.Fatal(err)
	}
	second := r.publishedOn(unfollow, 1)
	if req := r.topicRequest(second, listenerwire.CatchupVerbUnfollow); !slices.Equal(req.Topics, []string{extraTopic}) {
		t.Fatalf("the new context's unfollow went as %+v, want the topic %s alone", req, extraTopic)
	}
	pendingTopic(t, "the unfollow in each context after the scope change", done)
	r.answerTopic(second, listenerwire.CatchupVerbUnfollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRestrictedLane})
	err = testwait.Receive(t, "the unfollow in each context after the scope change", done)
	var refused *nativeclient.TopicsRefused
	if !errors.As(err, &refused) || refused.Refusal.Code != listenerwire.CatchupRefusalRestrictedLane || !strings.Contains(err.Error(), moved) || errors.Is(err, nativeclient.ErrContextLeaving) {
		t.Fatalf("the unfollow in each context returned %v, want the new context %s's restricted_lane refusal alone", err, moved)
	}
	old := r.requestOf(listenerwire.CatchupVerbUnfollow, 1)
	for _, p := range r.published.all() {
		if p.msg.Subject == old.msg.Subject && p.msg.Reply != old.msg.Reply {
			t.Fatalf("the old context %s, which leaves, took a second unfollow", r.ctx)
		}
	}
}
