package nativeclient_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/nativeclient"
)

// The Session's Follow and Unfollow on the rig's fake connection: each goes out as catch-up's
// canonical follow or unfollow request and returns only once its commit answer comes; a context's
// changes go one at a time; each change keeps its change id across a lost answer, an unavailable
// answer and a reconnect; and the session's end ends a pending one.

// topicCall runs call on a goroutine of its own, and returns where its error comes.
func topicCall(call func() error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- call() }()
	return done
}

// topicRequest is the follow or unfollow request p as it decodes, as a follow's fields.
func (r *sessionRig) topicRequest(p published, verb listenerwire.CatchupVerb) listenerwire.CatchupFollowRequest {
	r.t.Helper()
	if verb == listenerwire.CatchupVerbUnfollow {
		req, err := listenerwire.DecodeCatchup[listenerwire.CatchupUnfollowRequest](p.msg.Data)
		if err != nil {
			r.t.Fatalf("the unfollow request does not decode: %v", err)
		}
		return listenerwire.CatchupFollowRequest{RequestID: req.RequestID, Change: req.Change, Topics: req.Topics}
	}
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupFollowRequest](p.msg.Data)
	if err != nil {
		r.t.Fatalf("the follow request does not decode: %v", err)
	}
	return req
}

// answerTopic answers follow or unfollow request p with its commit, or with ref when it is not nil.
func (r *sessionRig) answerTopic(p published, verb listenerwire.CatchupVerb, ref *listenerwire.CatchupRefusal) {
	r.t.Helper()
	req := r.topicRequest(p, verb)
	var commit *native.ContextCommitAnswer
	if ref == nil {
		commit = &native.ContextCommitAnswer{
			Change: req.Change, Seq: registrationSeq + 1, RegistrationSeq: registrationSeq, RegistrationStream: registrationStream,
			Watermark: native.ContextWatermark{Seq: 3, At: r.clock.Now()},
		}
	}
	if verb == listenerwire.CatchupVerbUnfollow {
		answerOn(r, p, listenerwire.CatchupUnfollowAnswer{RequestID: req.RequestID, Result: commit, Refusal: ref}, listenerwire.EncodeCatchup[listenerwire.CatchupUnfollowAnswer])
		return
	}
	answerOn(r, p, listenerwire.CatchupFollowAnswer{RequestID: req.RequestID, Result: commit, Refusal: ref}, listenerwire.EncodeCatchup[listenerwire.CatchupFollowAnswer])
}

// pendingTopic fails t when the change of done has already returned.
func pendingTopic(t *testing.T, what string, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		t.Fatalf("%s returned %v before its commit answer", what, err)
	default:
	}
}

// committedTopic waits for the change of done to return, and fails t unless it returned nil.
func committedTopic(t *testing.T, what string, done <-chan error) {
	t.Helper()
	if err := testwait.Receive(t, what, done); err != nil {
		t.Fatalf("%s returned %v, want its commit", what, err)
	}
}

// A Follow and then an Unfollow each go out as catch-up's canonical request on the context's own
// verb subject, with a change id apart from the request id, and return only once the commit answer
// comes; the session's view shows a topic only once its follow is committed. A Follow of a context
// the session does not hold, and an Unfollow of no topic, return an error and send nothing.
// Catches: a change that returns before its commit, one sent on another verb, and a view that
// shows a pending follow.
func TestSessionFollowAndUnfollowReturnOnlyAfterTheirCommit(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
	r.connect(3)
	r.readDone()
	for _, row := range []struct {
		verb                  listenerwire.CatchupVerb
		call                  func() error
		topics, before, after []string
	}{
		{listenerwire.CatchupVerbFollow, func() error { return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}) }, []string{extraTopic}, []string{originTopic}, []string{originTopic, extraTopic}},
		{listenerwire.CatchupVerbUnfollow, func() error { return r.s.Unfollow(testwait.Context(t), r.ctx, []string{originTopic}) }, []string{originTopic}, []string{originTopic, extraTopic}, []string{extraTopic}},
	} {
		done := topicCall(row.call)
		p := r.requestOf(row.verb, 1)
		req := r.topicRequest(p, row.verb)
		if len(req.Change) != 32 || req.Change == req.RequestID || !slices.Equal(req.Topics, row.topics) {
			t.Fatalf("the %s went as %+v, want topics %q under a change id apart from its request id", row.verb, req, row.topics)
		}
		pendingTopic(t, string(row.verb), done)
		if v, err := r.s.View(testwait.Context(t)); err != nil || !slices.Equal(v.Topics, row.before) {
			t.Fatalf("the view during the pending %s shows follows %q (%v), want %q", row.verb, v.Topics, err, row.before)
		}
		r.answerTopic(p, row.verb, nil)
		committedTopic(t, string(row.verb), done)
		if v, err := r.s.View(testwait.Context(t)); err != nil || !slices.Equal(v.Topics, row.after) {
			t.Fatalf("after the %s's commit the view shows follows %q (%v), want %q", row.verb, v.Topics, err, row.after)
		}
	}
	if err := r.s.Follow(testwait.Context(t), contextID(t, "scope-x"), []string{extraTopic}); err == nil {
		t.Fatal("Follow of a context the session does not hold returned no error")
	}
	if err := r.s.Unfollow(testwait.Context(t), r.ctx, nil); err == nil {
		t.Fatal("Unfollow of no topic returned no error")
	}
}

// A Follow whose answer is lost, then answered unavailable, then lost with its connection, goes
// again each time with the same change id under a new request id, and an Unfollow called while it
// is pending goes only after its commit, under a change id of its own. Catches: a retry that draws
// a new change id, a retry under an earlier request id, and a later change that overtakes a
// pending one.
func TestSessionTopicChangesKeepTheirChangeIDAndGoOneAtATime(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
	r.connect(3)
	r.readDone()
	follow := topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}) })
	first := r.requestOf(listenerwire.CatchupVerbFollow, 1)
	unfollow := topicCall(func() error { return r.s.Unfollow(testwait.Context(t), r.ctx, []string{originTopic}) })

	r.clock.Advance(sessionPeriods.CatchupAnswer)
	second := r.requestOf(listenerwire.CatchupVerbFollow, 2)
	wait := uint64(sessionPeriods.Retry.Milliseconds())
	r.answerTopic(second, listenerwire.CatchupVerbFollow, &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnavailable, RetryAfterMs: &wait})
	r.clock.AwaitArmedAt(t, "the follow's retry", r.clock.Now().Add(sessionPeriods.Retry))
	r.clock.Advance(sessionPeriods.Retry)
	third := r.requestOf(listenerwire.CatchupVerbFollow, 3)
	third.link.drop()
	r.clock.AwaitArmedAt(t, "the reconnect", r.clock.Now().Add(rigReconnect))
	r.clock.Advance(rigReconnect)
	fourth := r.requestOf(listenerwire.CatchupVerbFollow, 4)

	original := r.topicRequest(first, listenerwire.CatchupVerbFollow)
	requests := map[string]bool{original.RequestID: true}
	for _, p := range []published{second, third, fourth} {
		req := r.topicRequest(p, listenerwire.CatchupVerbFollow)
		if req.Change != original.Change || requests[req.RequestID] {
			t.Fatalf("a retry went as %+v, want change %s under a request id no earlier attempt had", req, original.Change)
		}
		requests[req.RequestID] = true
	}
	unfollowSubject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbUnfollow), session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.published.all() {
		if p.msg.Subject == unfollowSubject {
			t.Fatal("the Unfollow went while the Follow before it was pending")
		}
	}
	pendingTopic(t, "the Unfollow", unfollow)
	r.answerTopic(fourth, listenerwire.CatchupVerbFollow, nil)
	committedTopic(t, "the Follow", follow)
	next := r.requestOf(listenerwire.CatchupVerbUnfollow, 1)
	if req := r.topicRequest(next, listenerwire.CatchupVerbUnfollow); req.Change == original.Change {
		t.Fatalf("the Unfollow took the Follow's change id %s", req.Change)
	}
	r.answerTopic(next, listenerwire.CatchupVerbUnfollow, nil)
	committedTopic(t, "the Unfollow", unfollow)
}

// A Follow whose ctx has ended returns ctx's error while the session's loop is busy, and the follow
// still goes, once the loop takes it, with the topics it was called with, though the caller reuses
// its slice in between. Catches: a session that reads the caller's slice after Follow returned.
func TestSessionFollowKeepsItsTopicsAfterItReturns(t *testing.T) {
	t.Parallel()
	const holdLoop = "test_hold_loop"
	entered, release := make(chan struct{}, 1), make(chan struct{})
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), func(cfg *nativeclient.SessionConfig) {
		counted := cfg.OnCount
		cfg.OnCount = func(c nativeclient.Count) {
			if c.Reason == holdLoop {
				entered <- struct{}{}
				<-release
				return
			}
			counted(c)
		}
	})
	releaseLoop := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseLoop)
	r.connect(3)
	r.readDone()
	go nativeclient.Apply(r.s, nativeclient.Count{Reason: holdLoop})
	testwait.Receive(t, "the session's loop held", entered)
	topics := []string{extraTopic}
	ended, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if err := r.s.Follow(ended, r.ctx, topics); !errors.Is(err, context.Canceled) {
		t.Fatalf("Follow with its ctx ended returned %v, want context.Canceled", err)
	}
	topics[0] = "notifications.topic.INFRA.reused"
	releaseLoop()
	if req := r.topicRequest(r.requestOf(listenerwire.CatchupVerbFollow, 1), listenerwire.CatchupVerbFollow); !slices.Equal(req.Topics, []string{extraTopic}) {
		t.Fatalf("the follow went with topics %q, want %q", req.Topics, extraTopic)
	}
}

// The session's end ends a Follow whose answer is pending with ErrEnding, retires the context, takes
// its unknown refusal as final and registers nothing. Catches: an end that leaves a pending change
// waiting for ever, or one that recovers the refused retirement by registering again.
func TestSessionEndEndsAPendingFollowAndRegistersNothing(t *testing.T) {
	t.Parallel()
	r := startSessionRig(t, positionAt(contextID(t, "scope-o"), 3, 3), nil)
	r.connect(3)
	r.readDone()
	follow := topicCall(func() error { return r.s.Follow(testwait.Context(t), r.ctx, []string{extraTopic}) })
	r.requestOf(listenerwire.CatchupVerbFollow, 1)
	ended := endOf(t, r.s)
	if err := testwait.Receive(t, "the pending Follow", follow); !errors.Is(err, nativeclient.ErrEnding) {
		t.Fatalf("the pending Follow returned %v, want ErrEnding", err)
	}
	retire := r.requestOf(listenerwire.CatchupVerbRetire, 1)
	req, err := listenerwire.DecodeCatchup[listenerwire.CatchupRetireRequest](retire.msg.Data)
	if err != nil {
		t.Fatal(err)
	}
	answerOn(r, retire, listenerwire.CatchupRetireAnswer{RequestID: req.RequestID, Refusal: &listenerwire.CatchupRefusal{Code: listenerwire.CatchupRefusalUnknown}}, listenerwire.EncodeCatchup[listenerwire.CatchupRetireAnswer])
	report := endedWell(t, testwait.Receive(t, "the session's end", ended))
	if len(report.Retirements) != 1 || report.Retirements[0].Answer.Refusal == nil || report.Retirements[0].Answer.Refusal.Code != listenerwire.CatchupRefusalUnknown {
		t.Fatalf("the end reported %+v, want the one unknown refusal", report.Retirements)
	}
	register, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRegister), session, r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range r.published.all() {
		if p.msg.Subject == register {
			t.Fatal("the ending session registered its context")
		}
	}
}
