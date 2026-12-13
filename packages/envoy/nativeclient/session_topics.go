package nativeclient

import (
	"context"
	"fmt"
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
// caller.
func (s *Session) Follow(ctx context.Context, contextID string, topics []string) error {
	return s.changeTopics(ctx, contextID, listenerwire.CatchupVerbFollow, topics)
}

// Unfollow drops topics from the follows of context contextID as Follow adds them, with Follow's
// order, retries, recovery and errors.
func (s *Session) Unfollow(ctx context.Context, contextID string, topics []string) error {
	return s.changeTopics(ctx, contextID, listenerwire.CatchupVerbUnfollow, topics)
}

func (s *Session) changeTopics(ctx context.Context, cid string, verb listenerwire.CatchupVerb, topics []string) error {
	if _, err := listenerwire.EncodeCatchup(listenerwire.CatchupFollowRequest{RequestID: topicCheckID, Change: topicCheckID, Topics: topics}); err != nil {
		return fmt.Errorf("nativeclient: the topics of a %s: %w", verb, err)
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
