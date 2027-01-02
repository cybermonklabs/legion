package outbox

import (
	"context"
	"errors"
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
		if err := askPrivateCopy(ctx, deps, session, project); err != nil {
			answer <- err
			return
		}
		*busAnswer = publishCopy(sender, subject, item)
		answer <- <-*busAnswer
	}()
	return answer
}

// askPrivateCopy asks Envoy whether session may have a copy of an event of project: nil when it
// may, privateCopyRefused when it may not, and an error that wraps bus.ErrUnsent when Envoy did not
// answer. askThenPublish asks it before a plain copy, and publishAutomaticCopy before a routine
// one, once the copy's turn on its subject came (its ready).
func askPrivateCopy(ctx context.Context, deps Deps, session, project string) error {
	refusal, err := deps.PrivateCopyRefusal(ctx, session, project)
	switch {
	case err != nil:
		return fmt.Errorf("%w: ask whether session %s may have the copy: %v", errors.Join(bus.ErrUnsent, ctx.Err()), session, err)
	case refusal != "":
		return privateCopyRefused(refusal)
	}
	return nil
}
