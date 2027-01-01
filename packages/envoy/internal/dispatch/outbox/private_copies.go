package outbox

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
)

type privateCopyRefused string

func (r privateCopyRefused) Error() string { return string(r) }
func (r privateCopyRefused) Unwrap() error { return bus.ErrUnsent }

func (s *chainSend) askedSession() string {
	if !s.event.asksSessions {
		return ""
	}
	session, _ := subjectnames.AgentSession(s.dest.subject)
	return session
}

func askThenPublish(
	ctx context.Context, deps Deps, sender bus.Sender, session, project, subject string, item contracts.Envelope,
	busAnswer *<-chan error,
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
