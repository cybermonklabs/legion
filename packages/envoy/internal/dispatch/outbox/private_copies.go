package outbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

// privateCopyRefused is why a session may not have a copy, in the word that refused_destinations keeps.
type privateCopyRefused string

func (r privateCopyRefused) Error() string { return string(r) }
func (r privateCopyRefused) Unwrap() error { return bus.ErrUnsent }

// askedSession is the session that Envoy is asked about before s goes out, or "".
func (s *chainSend) askedSession() string {
	if !s.event.asksSessions {
		return ""
	}
	session, _ := subjectnames.AgentSession(s.dest.subject)
	return session
}

// askThenPublish waits for Envoy's answer on a goroutine of its own, so that one that is slow holds back
// its own chain alone. An answer that does not come leaves the copy unsent, and the event is tried again.
func askThenPublish(
	ctx context.Context, deps Deps, sender bus.Sender, session, project, subject string, item contracts.Envelope,
) <-chan error {
	answer := make(chan error, 1)
	go func() {
		refusal, err := deps.PrivateCopyRefusal(ctx, session, project)
		switch {
		case err != nil:
			answer <- fmt.Errorf("%w: ask whether session %s may have the copy: %w", bus.ErrUnsent, session, err)
		case refusal != "":
			answer <- privateCopyRefused(refusal)
		default:
			answer <- <-publishCopy(sender, subject, item)
		}
	}()
	return answer
}
