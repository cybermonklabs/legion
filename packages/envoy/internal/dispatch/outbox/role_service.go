package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

type serviceSend struct {
	role          string
	projects      []string
	connectedOnly bool
	answered      atomic.Pointer[serviceAnswer]
}

type serviceAnswer struct {
	rolesend.Answer
	at time.Time
}

func (f *roleForward) send(ctx context.Context, deps Deps, item contracts.Envelope) <-chan error {
	send := f.service
	send.answered.Store(nil)
	item.MentionDedupeKeys = f.settledKeys
	publicationID := item.DedupeKey
	if f.keepAttempt > 1 {
		claim, err := contracts.RoleClaimOf(send.role)
		if err != nil {
			return failedAnswer(err)
		}
		publicationID = envoybus.KeptAttemptMsgID(item.DedupeKey, claim.Key, f.keepAttempt)
	}
	answer := make(chan error, 1)
	go func() {
		sentAt := deps.now()
		answered := deps.RoleSender.Send(ctx, rolesend.Request{
			Role: send.role, Envelope: item, PublicationID: publicationID,
			Projects: send.projects, ConnectedOnly: send.connectedOnly, Deadline: deps.holdDeadline,
		})
		at := deps.now()
		send.answered.Store(&serviceAnswer{Answer: answered, at: at})
		switch answered.Outcome {
		case rolesend.Delivered:
			deps.observeSend(sendRoleForward, eventCreatedAt(item), at)
			deps.RoundTrips.observe(sendRoleForward, at.Sub(sentAt))
		case rolesend.Stored:
			deps.observeSend(sendRoleKept, eventCreatedAt(item), at)
			deps.RoundTrips.observe(sendRoleKept, at.Sub(sentAt))
		}
		answer <- send.judge(ctx, answered)
	}()
	return answer
}

func (f *roleForward) storedByRoleService() bool {
	if f == nil || f.service == nil {
		return false
	}
	answered := f.service.answered.Load()
	return answered != nil && answered.Outcome == rolesend.Stored
}

func (f *roleForward) answeredAt() (at time.Time, answered bool) {
	if f == nil || f.service == nil {
		return time.Time{}, false
	}
	answer := f.service.answered.Load()
	if answer == nil {
		return time.Time{}, false
	}
	return answer.at, true
}

func (f *roleForward) handedOver() bool { return !f.storedByRoleService() }

func (f *roleForward) answerLost() bool {
	if f == nil || f.service == nil {
		return false
	}
	answered := f.service.answered.Load()
	return answered != nil && answered.MayBeStored()
}

var errNoRunningController = errors.New("no running session holds the controller role")

func (s *serviceSend) judge(ctx context.Context, answer rolesend.Answer) error {
	switch rolesend.DecideEvent(answer, s.connectedOnly) {
	case rolesend.Settled:
		return nil
	case rolesend.Ended:
		return roleSendEnded{answer: answer}
	}
	switch {
	case answer.Outcome == rolesend.NotSent:
		return fmt.Errorf("send to role %s: %w", s.role, errPastHoldDeadline)
	case ctx.Err() != nil:
		return ctx.Err()
	case answer.Reason == rolesend.SessionStopped:
		return errNoRunningController
	}
	return roleServiceWait{text: rolesend.Words(answer.Reason)}
}

const eventAwaitsRoleService = "dispatch outbox: event waits for the role service"

type roleServiceWait struct{ text string }

func (e roleServiceWait) Error() string { return e.text }

type roleSendEnded struct{ answer rolesend.Answer }

func (e roleSendEnded) Error() string { return rolesend.Words(e.answer.Reason) }

func (e roleSendEnded) Is(target error) bool { return target == errSendRefused }

func endedForGood(err error) (rolesend.Answer, bool) {
	var ended roleSendEnded
	if !errors.As(err, &ended) || ended.answer.RefusedForSize() {
		return rolesend.Answer{}, false
	}
	return ended.answer, true
}

func endUntakenSends(ctx context.Context, deps Deps, holder uuid.UUID, event *batchEvent) {
	for _, send := range event.sends {
		var ended roleSendEnded
		if send.state != refused || !errors.As(send.err, &ended) && !errors.Is(send.err, errPastRoleLimit) {
			continue
		}
		if err := deps.lanes.statement(func() error { return endUntakenSend(ctx, deps, holder, event, send.dest, send.err) }); err != nil {
			send.state, send.err = failed, fmt.Errorf("record the end of the role's copy (%w): %w", send.err, err)
		}
	}
}

func endUntakenSend(ctx context.Context, deps Deps, holder uuid.UUID, event *batchEvent, dest destination, end error) error {
	return inHolderTransaction(ctx, deps, holder, roleCopySubject(event.event.ID, dest.role), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		first, doubt, reason, err := readRoleTries(ctx, tx, event.event.ID, dest.role, event.earlierTrace, deps.triesOpenedAt)
		if err != nil {
			return holderWrite{}, fmt.Errorf("read the tries of the role's copy: %w", err)
		}
		known := rolesend.TellCopyPastLimit(doubt, reason)
		if ended, ok := errors.AsType[roleSendEnded](end); ok {
			known = rolesend.TellCopyAnswer(doubt, ended.answer)
		}
		commit, err := deps.Undelivered.Queue(ctx, tx, rolesend.End{Role: dest.role, Known: known, EventID: event.event.ID, FirstTried: first})
		if err != nil {
			return holderWrite{}, err
		}
		_, err = tx.Exec(ctx, `
			update event_delivery_state set refused_destinations = coalesce(refused_destinations, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
			where id = $1
		`, event.event.ID, dest.subject, end.Error())
		return holderWrite{commitComment: commit}, err
	})
}
