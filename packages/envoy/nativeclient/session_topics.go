package nativeclient

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sjawhar/envoy/listenerwire"
)

// topicCheckID is a well-formed id that lets the follow request's codec check a topic list before
// any change id is drawn; no request carries it.
const topicCheckID = "00000000000000000000000000000000"

// Follow adds topics to the follows of context contextID, one the session holds, and returns once
// catch-up commits it; the follows the session holds, which its view shows and every later
// registration sends, change only then. A context's follows and unfollows go one at a time in call
// order, each context apart from the others, and each change keeps one change id for every attempt.
// A retired or unknown refusal is no final error: the context checks its tail and, where the
// context is gone, registers again with the follows it held before this change, reports that gap,
// and sends the change again. It returns a *TopicsRefused for a refusal no retry changes, ErrEnding
// when the session's end ends the change, ErrContextLeaving when a scope change stops the context,
// an error for a context the session does not hold or a topic list the follow request refuses,
// ErrClosed once the session has closed, or ctx's error first, when the change goes on without the
// caller. Handle must not call it: a change can wait for that Handle to return, and so until its ctx
// ends.
func (s *Session) Follow(ctx context.Context, contextID string, topics []string) error {
	return s.changeTopics(ctx, contextID, listenerwire.CatchupVerbFollow, topics)
}

// Unfollow drops topics from the follows of context contextID as Follow adds them, with Follow's
// order, retries, recovery and errors. Handle calls UnfollowInEachContext instead, since Unfollow can
// wait for that Handle as Follow can.
func (s *Session) Unfollow(ctx context.Context, contextID string, topics []string) error {
	return s.changeTopics(ctx, contextID, listenerwire.CatchupVerbUnfollow, topics)
}

// UnfollowInEachContext drops topic from the follows of every context the session holds, each as
// Unfollow drops it from one, all at once, and returns once each has ended: the call a host makes
// when it handles subscription.removed, so a follow of the topic the session made again after
// catch-up committed the removal does not outlive it. A context a scope change stops takes no
// change and retires, its follows with it, so its ErrContextLeaving is no error here. Called from
// Handle on Handle's ctx or a context derived from it, a refused unfollow's recovery may give its
// ReportGap while that Handle runs (Host); called on any other context, that recovery waits for the
// Handle, which waits for this call. It returns every other context's error joined, each naming its
// context, an error for a topic the unfollow request refuses, ErrClosed once the session has
// closed, or ctx's error first, when the unfollows go on without the caller.
func (s *Session) UnfollowInEachContext(ctx context.Context, topic string) error {
	topics := []string{topic}
	if err := checkTopics(listenerwire.CatchupVerbUnfollow, topics); err != nil {
		return err
	}
	call, _ := ctx.Value(handleCallKey{}).(handleCall)
	started := make(chan map[string]chan error, 1)
	if !s.post(func() {
		ended := make(map[string]chan error, len(s.contexts))
		for cid := range s.contexts {
			ended[cid] = make(chan error, 1)
			s.topicTicket++
			s.topicWaits[s.topicTicket] = ended[cid]
			in := ChangeTopics{Now: s.now(), Context: cid, Ticket: s.topicTicket, Verb: listenerwire.CatchupVerbUnfollow, Topics: topics}
			if call.context == cid {
				in.HandleTicket = call.ticket
			}
			s.step(in)
		}
		started <- ended
	}) {
		return ErrClosed
	}
	var ended map[string]chan error
	select {
	case ended = <-started:
	case <-s.done:
		return ErrClosed
	case <-ctx.Done():
		return ctx.Err()
	}
	var errs []error
	for _, cid := range slices.Sorted(maps.Keys(ended)) {
		switch err := s.topicEnd(ctx, ended[cid]); {
		case err == nil, errors.Is(err, ErrContextLeaving):
		case errors.Is(err, ErrClosed), ctx.Err() != nil && errors.Is(err, ctx.Err()):
			return err
		default:
			errs = append(errs, fmt.Errorf("context %s: %w", cid, err))
		}
	}
	return errors.Join(errs...)
}

func (s *Session) changeTopics(ctx context.Context, cid string, verb listenerwire.CatchupVerb, topics []string) error {
	if err := checkTopics(verb, topics); err != nil {
		return err
	}
	// The loop reads the topics after a caller whose ctx ends has returned and may reuse its slice.
	topics = slices.Clone(topics)
	ended := make(chan error, 1)
	if !s.post(func() {
		s.topicTicket++
		s.topicWaits[s.topicTicket] = ended
		s.step(ChangeTopics{Now: s.now(), Context: cid, Ticket: s.topicTicket, Verb: verb, Topics: topics})
	}) {
		return ErrClosed
	}
	return s.topicEnd(ctx, ended)
}

// checkTopics refuses a topic list of a verb change that the follow request's codec refuses.
func checkTopics(verb listenerwire.CatchupVerb, topics []string) error {
	if _, err := listenerwire.EncodeCatchup(listenerwire.CatchupFollowRequest{RequestID: topicCheckID, Change: topicCheckID, Topics: topics}); err != nil {
		return fmt.Errorf("nativeclient: the topics of a %s: %w", verb, err)
	}
	return nil
}

// topicEnd is the end of a topic change that comes on ended, ErrClosed once the session has closed
// without it, or ctx's error first.
func (s *Session) topicEnd(ctx context.Context, ended <-chan error) error {
	select {
	case err := <-ended:
		return err
	case <-s.done:
		select {
		case err := <-ended:
			return err
		default:
			return ErrClosed
		}
	case <-ctx.Done():
		return ctx.Err()
	}
}
