package outbox

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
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

func throughRoleService(event model.Event, role string, forward *roleForward) *roleForward {
	feed := event.Type == model.ControllerFeedEventType
	if forward.skip != "" || forward.heldState == heldStateUnresolved || feed && forward.err != nil {
		return forward
	}
	second, _ := model.SecondIssue(event)
	return &roleForward{holder: forward.holder, resolvedAt: forward.resolvedAt, service: &serviceSend{
		role: role, connectedOnly: feed, projects: rolesend.Projects(event.Project, second),
	}}
}

func (f *roleForward) sendThroughRoleService(ctx context.Context, deps Deps, item contracts.Envelope) <-chan error {
	send := f.service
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
	if f.service == nil {
		return false
	}
	answered := f.service.answered.Load()
	return answered != nil && answered.Outcome == rolesend.Stored
}

func (f *roleForward) answerLost() bool {
	if f == nil || f.service == nil {
		return false
	}
	answered := f.service.answered.Load()
	return answered != nil && answered.Reason == rolesend.MaybeStored
}

func awaitForward(ctx context.Context, forward *roleForward, answer <-chan error) error {
	if forward != nil && forward.service != nil {
		return <-answer
	}
	return awaitAnswer(ctx, answer)
}

// atService is whether copies for roles go through Envoy's role service: this outbox's own, or those of the
// publisher that it counts for (Deps.RolesAtService).
func (d Deps) atService() bool { return d.RoleSender != nil || d.RolesAtService }

func (d Deps) earlierTryCause(failed bool) string {
	if d.atService() && failed {
		return rolesend.UnconfirmedCause
	}
	return ""
}

var errKeepHeldBack = errors.New("an earlier copy for the role was not taken")

func (f *roleForward) keepAgainInTurn(ctx context.Context, deps Deps, item contracts.Envelope, after <-chan bool, attrs []any) (answer <-chan error, passed <-chan bool) {
	answered, pass := make(chan error, 1), make(chan bool, 1)
	go func() {
		if after != nil && !<-after {
			pass <- false
			answered <- errKeepHeldBack
			return
		}
		err := <-f.sendThroughRoleService(ctx, deps, item)
		if _, final := endedForGood(err); errors.Is(err, errSendRefused) && !final {
			judgeSend(ctx, deps, err, "expired copy", attrs...)
			err = <-f.sendThroughRoleService(ctx, deps, standInEnvelope(item))
			if ended, ok := errors.AsType[roleSendEnded](err); ok {
				ended.forStandIn = true
				err = ended
			}
		}
		pass <- err == nil || errors.Is(err, errSendRefused)
		answered <- err
	}()
	return answered, pass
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

type roleSendEnded struct {
	answer     rolesend.Answer
	forStandIn bool
}

func (e roleSendEnded) Error() string { return rolesend.Words(e.answer.Reason) }

func (e roleSendEnded) Is(target error) bool { return target == errSendRefused }

func endedForGood(err error) (rolesend.Answer, bool) {
	var ended roleSendEnded
	if !errors.As(err, &ended) || ended.answer.Outcome == rolesend.Refused && ended.answer.Reason == rolesend.TooLarge && !ended.forStandIn {
		return rolesend.Answer{}, false
	}
	return ended.answer, true
}

func endRefusedSends(ctx context.Context, deps Deps, holder uuid.UUID, event *batchEvent) {
	for _, send := range event.sends {
		var ended roleSendEnded
		if send.state != refused || !errors.As(send.err, &ended) {
			continue
		}
		if err := deps.lanes.statement(func() error { return endRefusedSend(ctx, deps, holder, event.pendingEvent, send.dest, ended) }); err != nil {
			send.state, send.err = failed, fmt.Errorf("record that the role service refused the copy (%w): %w", ended, err)
		}
	}
}

func endRefusedSend(ctx context.Context, deps Deps, holder uuid.UUID, item pendingEvent, dest destination, ended roleSendEnded) error {
	return inHolderTransaction(ctx, deps, holder, roleCopySubject(item.event.ID, dest.role), func(ctx context.Context, tx pgx.Tx) (holderWrite, error) {
		commit, err := deps.Undelivered.Queue(ctx, tx, rolesend.End{
			Role: dest.role, Known: rolesend.TellAnswer(deps.earlierTryCause(item.attempts > 0), ended.answer), EventID: item.event.ID,
		})
		if err != nil {
			return holderWrite{}, err
		}
		_, err = tx.Exec(ctx, `
			with legacy as (
				update events set refused_destinations = coalesce(refused_destinations, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
				where id = $1 and (select legacy_writes from event_delivery_rollout where one)
			)
			update event_delivery_state set refused_destinations = coalesce(refused_destinations, '{}'::jsonb) || jsonb_build_object($2::text, $3::text)
			where id = $1 and not (select legacy_writes from event_delivery_rollout where one)
		`, item.event.ID, dest.subject, ended.Error())
		return holderWrite{commitComment: commit}, err
	})
}
