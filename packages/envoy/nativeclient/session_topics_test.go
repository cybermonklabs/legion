package nativeclient_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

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
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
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

// UnfollowInEachContext in a scope change, with the old context O following T and the new context
// N following T and U, the session holding both. N gets one unfollow, of T alone. Where N commits
// it, N follows U alone and the call returns no error. Where N refuses it with a refusal no retry
// changes, N keeps T and U and the call returns N's refusal alone, naming N. In both runs O, which
// the scope change stops, takes no change, gives its host nothing of a copy of T that comes on its
// connection after the call, and retires with its follows. Catches: an unfollow sent to O in place
// of N, one that drops U with T, one that hides N's refusal, and one that returns O's leaving as an
// error.
func TestUnfollowInEachContextInAScopeChangeUnfollowsTheNewContextAlone(t *testing.T) {
	t.Parallel()
	t.Run("the new context commits", func(t *testing.T) {
		t.Parallel()
		r, moved, sent, done := unfollowInAScopeChange(t)
		r.answerTopic(sent, listenerwire.CatchupVerbUnfollow, nil)
		committedTopic(t, "the unfollow in each context", done)
		followsHeld(t, r, map[string][]string{r.ctx: {originTopic}, moved: {extraTopic}})
		oldContextTakesNothingAndRetires(t, r, moved)
	})
	t.Run("the new context refuses", func(t *testing.T) {
		t.Parallel()
		r, moved, sent, done := unfollowInAScopeChange(t)
		r.answerTopic(sent, listenerwire.CatchupVerbUnfollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalRestrictedLane})
		err := testwait.Receive(t, "the unfollow in each context", done)
		var refused *nativeclient.TopicsRefused
		if !errors.As(err, &refused) || refused.Refusal.Code != listenerwire.CatchupRefusalRestrictedLane || !strings.Contains(err.Error(), moved) || strings.Contains(err.Error(), r.ctx) {
			t.Fatalf("the unfollow in each context returned %v, want the new context %s's restricted_lane refusal alone, naming it", err, moved)
		}
		followsHeld(t, r, map[string][]string{r.ctx: {originTopic}, moved: {originTopic, extraTopic}})
		oldContextTakesNothingAndRetires(t, r, moved)
	})
}

// unfollowInAScopeChange starts a session of the rig's context O, which follows originTopic, moves
// it to context N with the follows originTopic and extraTopic, commits N's registration, and waits
// for O's retirement. It fails t unless the session then holds both contexts with those follows.
// It then calls UnfollowInEachContext of originTopic, and fails t unless the call, still pending,
// has sent one unfollow, on N's subject, naming originTopic alone, and none on O's. It returns the
// rig, N's id, N's unfollow and where the call's result comes.
func unfollowInAScopeChange(t *testing.T) (*sessionRig, string, published, <-chan error) {
	t.Helper()
	r := startSessionRig(t, activatedPosition(contextID(t, "scope-o"), 3), nil)
	r.connect(3)
	r.readDone()
	moved, err := r.s.ChangeScope(testwait.Context(t), native.TokenAnswer{Scope: "scope-n", Projects: []string{"INFRA"}}, []string{originTopic, extraTopic})
	if err != nil {
		t.Fatalf("ChangeScope: %v", err)
	}
	reg := r.publishedOn(verbSubject(t, listenerwire.CatchupVerbRegister, moved), 1)
	answerOn(r, reg, listenerwire.CatchupRegisterResult{Commit: commitOf(r.registerRequest(reg), registrationSeq, 3, t0), MailboxStreamID: streamA, AccountedSeq: 3, AccountedAt: t0},
		listenerwire.EncodeCatchup[listenerwire.CatchupRegisterResult])
	r.requestOf(listenerwire.CatchupVerbRetire, 1)
	followsHeld(t, r, map[string][]string{r.ctx: {originTopic}, moved: {originTopic, extraTopic}})

	done := topicCall(func() error { return r.s.UnfollowInEachContext(testwait.Context(t), originTopic) })
	old, next := verbSubject(t, listenerwire.CatchupVerbUnfollow, r.ctx), verbSubject(t, listenerwire.CatchupVerbUnfollow, moved)
	sent := testwait.UntilBeforeAnswer(t, "an unfollow sent", "the unfollow in each context", done, func() ([]published, bool) {
		var sent []published
		for _, p := range r.published.all() {
			if p.msg.Subject == old || p.msg.Subject == next {
				sent = append(sent, p)
			}
		}
		return sent, len(sent) > 0
	})
	if len(sent) != 1 || sent[0].msg.Subject != next {
		var subjects []string
		for _, p := range sent {
			subjects = append(subjects, p.msg.Subject)
		}
		t.Fatalf("the unfollow in each context sent unfollows on %q, want one, on the new context's subject %s", subjects, next)
	}
	if req := r.topicRequest(sent[0], listenerwire.CatchupVerbUnfollow); !slices.Equal(req.Topics, []string{originTopic}) {
		t.Fatalf("the new context's unfollow went as %+v, want the topic %s alone", req, originTopic)
	}
	pendingTopic(t, "the unfollow in each context", done)
	return r, moved, sent[0], done
}

// oldContextTakesNothingAndRetires puts a copy of originTopic on the connection of the rig's
// context O, which a scope change to context moved stops, and fails t unless O buffers it and the
// host gets nothing. It then commits O's retirement, and fails t unless the session holds moved
// alone, and the session sent one unfollow in all, on moved's subject.
func oldContextTakesNothingAndRetires(t *testing.T, r *sessionRig, moved string) {
	t.Helper()
	link := r.links.all()[0]
	if link.cid != r.ctx {
		t.Fatalf("the session's first connection is context %s's, want %s's", link.cid, r.ctx)
	}
	frame := r.liveCopyFor(4, 3)
	link.in <- &nats.Msg{Subject: r.live, Header: nats.Header(frame.header), Data: frame.data}
	testwait.Until(t, "the old context's copy buffered or shown to the host", func() ([]uint64, bool) {
		views, err := r.s.Views(testwait.Context(t))
		if err != nil {
			t.Fatalf("the session's views: %v", err)
		}
		return views[r.ctx].Live, slices.Contains(views[r.ctx].Live, 4) || len(r.host.calls.all()) > 0
	})
	if calls := r.host.calls.all(); len(calls) != 0 {
		t.Fatalf("the host was shown %d items after the unfollow, the first %+v, want nothing of the old context %s", len(calls), calls[0], r.ctx)
	}
	retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	answerOn(r, retire, *retiredBy(r.retireRequest(retire)), native.EncodeContextCommitAnswer)
	views := testwait.Until(t, "the old context retired", func() (map[string]nativeclient.ContextView, bool) {
		views, err := r.s.Views(testwait.Context(t))
		if err != nil {
			t.Fatalf("the session's views: %v", err)
		}
		_, held := views[r.ctx]
		return views, !held
	})
	if _, held := views[moved]; len(views) != 1 || !held {
		t.Fatalf("after the old context's retirement the session holds %+v, want the new context %s alone", views, moved)
	}
	old, next := verbSubject(t, listenerwire.CatchupVerbUnfollow, r.ctx), verbSubject(t, listenerwire.CatchupVerbUnfollow, moved)
	var subjects []string
	for _, p := range r.published.all() {
		if p.msg.Subject == old || p.msg.Subject == next {
			subjects = append(subjects, p.msg.Subject)
		}
	}
	if !slices.Equal(subjects, []string{next}) {
		t.Fatalf("the session sent unfollows on %q, want one, on the new context's subject %s, and none on the old context's", subjects, next)
	}
}

// followsHeld fails t unless the session holds exactly the contexts of want, each with its follows.
func followsHeld(t *testing.T, r *sessionRig, want map[string][]string) {
	t.Helper()
	views, err := r.s.Views(testwait.Context(t))
	if err != nil {
		t.Fatalf("the session's views: %v", err)
	}
	got := make(map[string][]string, len(views))
	for cid, v := range views {
		got[cid] = v.Topics
	}
	if !maps.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the session holds the follows %q, want %q", got, want)
	}
}

// verbSubject is the subject of verb for the session's context cid.
func verbSubject(t *testing.T, verb listenerwire.CatchupVerb, cid string) string {
	t.Helper()
	subject, err := native.SessionServiceSubject(string(verb), session, cid)
	if err != nil {
		t.Fatal(err)
	}
	return subject
}
