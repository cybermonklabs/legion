package outbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const forwardAnswerBound = 5 * time.Second

type heldRoleSends struct{ publisher Publisher }

func (s heldRoleSends) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	return forwardAsService(ctx, s.publisher, roleHolder, request)
}

type rigRoleSends struct {
	publisher Publisher
	roster    *roleRoster

	mu    sync.Mutex
	asked []rolesend.Request
}

func (s *rigRoleSends) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	s.mu.Lock()
	s.asked = append(s.asked, request)
	s.mu.Unlock()
	return answerAsService(ctx, Deps{Publisher: s.publisher, RoleHolders: s.roster, Sessions: s.roster}, request)
}

func answerAsService(ctx context.Context, deps Deps, request rolesend.Request) rolesend.Answer {
	held, err := readClaim(ctx, deps, request.Role)
	if err == nil {
		held, err = readHolder(ctx, deps, held)
	}
	switch {
	case err != nil:
		return rolesend.Answer{Outcome: rolesend.Unavailable}
	case held.session.State == envoy.StateLive:
		return forwardAsService(ctx, deps.Publisher, held.SessionID, request)
	case request.ConnectedOnly:
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.SessionStopped}
	}
	id := request.PublicationID
	if id == request.Envelope.DedupeKey {
		id = envoybustest.KeptMsgID(id, request.Role)
	}
	window := deps.Publisher.WindowUntil(request.Deadline)
	return serviceAnswerOf(ctx, window.PublishStoredAsync(envoybustest.KeptRoleSubject(request.Role), request.Envelope, id, nil),
		rolesend.Answer{Outcome: rolesend.Stored, EventID: request.Envelope.EventID})
}

func (s *rigRoleSends) requests() []rolesend.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.asked)
}

func forwardAsService(ctx context.Context, publisher Publisher, holder string, request rolesend.Request) rolesend.Answer {
	item, subject := request.Envelope, contracts.LegacyAgentSubject(holder)
	item.DedupeKey = contracts.RoleForwardDedupeKey(item, holder)
	return serviceAnswerOf(ctx, publisher.WindowUntil(request.Deadline).Request(subject, item, envoybustest.RequestOptions{
		MsgID: envoybustest.ForwardMsgID(item.DedupeKey, subject), Timeout: forwardAnswerBound,
	}), rolesend.Answer{Outcome: rolesend.Delivered, EventID: item.EventID, Holder: holder, HolderEpoch: 1})
}

type claimedRoleSends struct{ deps Deps }

func withRoleService(deps Deps) Deps {
	deps.RoleSender, deps.Undelivered = claimedRoleSends{deps}, nobodyTold{}
	return deps
}

func (s claimedRoleSends) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	return answerAsService(ctx, s.deps, request)
}

func serviceAnswerOf(ctx context.Context, stored <-chan error, taken rolesend.Answer) rolesend.Answer {
	var err error
	select {
	case err = <-stored:
	case <-ctx.Done():
		err = ctx.Err()
	}
	switch {
	case err == nil:
		return taken
	case errors.Is(err, envoybustest.ErrWindowDeadline):
		return rolesend.Answer{Outcome: rolesend.NotSent}
	case errors.Is(err, envoybustest.ErrTooLarge):
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.TooLarge}
	case errors.Is(err, envoybustest.ErrNotAcknowledged), ctx.Err() != nil:
		return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
	}
	return rolesend.Answer{Outcome: rolesend.Unavailable}
}

type nobodyTold struct{}

func (nobodyTold) Queue(context.Context, pgx.Tx, rolesend.End) (model.CommitComment, error) {
	return nil, nil
}

func (nobodyTold) UnderSchema(ctx context.Context, write func(context.Context) error) error {
	return write(ctx)
}

func (nobodyTold) Fence(_ context.Context, tx pgx.Tx) pgx.Tx { return tx }

func servedForward(role string) *roleForward {
	return &roleForward{holder: roleHolder, resolvedAt: time.Now(), service: &serviceSend{role: role}}
}

func roleMentionKey(key string) string {
	return contracts.RoleForwardDedupeKey(contracts.Envelope{DedupeKey: envoybus.PublishDedupePrefix + key}, "")
}
