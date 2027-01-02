package outbox

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/roleresolution"
)

// forwardAnswerBound is how long a stand-in of the role service waits for the stream's answer to what it stores.
const forwardAnswerBound = 5 * time.Second

// heldRoleSends is Envoy's role service for a test whose every role roleHolder holds (heldRoles). What the service
// stores for that session goes through the test's own publisher, whose answer decides the send's.
type heldRoleSends struct{ publisher Publisher }

func (s heldRoleSends) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	return forwardAsService(ctx, s.publisher, roleHolder, request)
}

// rigRoleSends is Envoy's role service on a roleRig. It stores a message for the role's live holder, and for the
// role's next one where no live session holds it.
type rigRoleSends struct {
	publisher Publisher
	holders   *roleresolution.Buckets

	mu    sync.Mutex
	asked []rolesend.Request
}

func (s *rigRoleSends) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	s.mu.Lock()
	s.asked = append(s.asked, request)
	s.mu.Unlock()
	held, err := roleresolution.ResolveHolder(ctx, s.holders, s.holders, request.Role)
	switch {
	case err != nil:
		return rolesend.Answer{Outcome: rolesend.Unavailable}
	case held.State == roleresolution.Live:
		return forwardAsService(ctx, s.publisher, held.Holder, request)
	case request.ConnectedOnly:
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.SessionStopped}
	}
	id := request.PublicationID
	if id == request.Envelope.DedupeKey {
		id = envoybustest.KeptMsgID(id, request.Role)
	}
	window := s.publisher.WindowUntil(request.Deadline)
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

// nobodyTold is the writer of the comments about ended sends in a test that runs no API server. It writes none.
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
