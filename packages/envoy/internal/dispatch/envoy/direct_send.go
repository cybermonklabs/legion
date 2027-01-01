package envoy

import (
	"cmp"
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
)

// PublisherClient is what a Direct needs of envoybus.Publisher, whose comments say what each error means.
type PublisherClient interface {
	PublishStoredAck(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string) (envoybus.StoredAck, error)
	PublishDirectSend(ctx context.Context, subject string, item listenerwire.Envelope, publicationID string, send listenerwire.DirectSend, epoch string) (envoybus.StoredAck, error)
	RecordDirectSendOrigin(ctx context.Context, attempt envoybus.DirectSendAttempt, publication envoybus.DirectSendPublication, ack envoybus.StoredAck) error
}

// ErrOutsideProjects reports that a private item went to no session, since the target may not read the item's
// project. A repeat is refused too.
var ErrOutsideProjects = errors.New(listenerwire.DispatchOutcomeOutsideProjects + ": the session may not read the private project of this message")

var errSessionStopped = errors.New("the session is stopped")

// requestRefusedError reads as the endpoint's words alone, as the send route's refusal does.
type requestRefusedError struct{ cause *envoybus.ErrBadRequest }

func (e requestRefusedError) Error() string { return e.cause.Words }
func (e requestRefusedError) Unwrap() error { return e.cause }

// Send asks Envoy what the session is, and then stores the message itself. Its answers and its errors are the
// Client's. A send for a role is the Client's whole: only the listener's route can keep it for the role's next
// holder, or hand it on where the holder has changed.
//
// The endpoint refuses a message that is too large in words alone, so the small copy goes out after each refusal
// of the request. The refusal of the small copy is final.
func (d *Direct) Send(ctx context.Context, input SendInput) (SendResult, error) {
	if input.Role != "" {
		return d.roleRoutes.Send(ctx, input)
	}
	sent, err := d.send(ctx, input)
	if refused := (requestRefusedError{}); !errors.Is(err, ErrTooLarge) && !errors.As(err, &refused) {
		return sent, err
	}
	d.logger.Warn("dispatch: Envoy refused a message, so it goes out again with the payload left out",
		"send", input.described(), "idempotency_key", input.IdempotencyKey, "error", err.Error())
	input.Payload = standInPayload(input.Payload)
	return d.send(ctx, input)
}

func (d *Direct) send(ctx context.Context, input SendInput) (SendResult, error) {
	asked, project := "the send to session "+input.TargetSession, cmp.Or(input.Project, contracts.NoProject)
	// An id that fits no subject is no session that is away: the relay would try that one again.
	subject, topic, err := contracts.DispatchSessionCopyNames(project, input.TargetSession)
	if err != nil {
		return SendResult{}, fmt.Errorf("no message can go to session %q: %w", input.TargetSession, err)
	}
	item := contracts.AgentSendEnvelope(input.TargetSession, input.IdempotencyKey, input.EnvelopeMessage())
	item.Topic = topic
	request := listenerwire.SendsResolveRequest{
		SessionID: input.TargetSession, Subject: subject, Envelope: item,
		Handoff: !input.ConnectedOnly, ConnectedOnly: input.ConnectedOnly, DirectSend: input.DirectSend,
	}
	if input.Private {
		request.Project = &project
	}
	if input.limitPassed() {
		return SendResult{}, ErrSendLimit
	}
	answer, err := d.sessions.Resolve(ctx, request)
	if err != nil {
		return SendResult{}, d.resolveFailure(asked, err)
	}
	result := SendResult{EnvelopeID: item.EventID, Recipient: input.TargetSession}
	switch answer.Outcome {
	case listenerwire.DispatchOutcomeHandedOff:
		return result, nil
	case listenerwire.DispatchOutcomeUnknown:
		return SendResult{}, noSessionError{text: cmp.Or(answer.Error, contracts.NoLiveSession+" "+input.TargetSession)}
	case listenerwire.DispatchOutcomeRefused:
		return SendResult{}, errors.New(cmp.Or(answer.Error, "Envoy refused the message"))
	case listenerwire.DispatchOutcomeOutsideProjects:
		return SendResult{}, ErrOutsideProjects
	case listenerwire.DispatchOutcomeStopped:
		if input.ConnectedOnly {
			return SendResult{}, errSessionStopped
		}
	}
	if input.limitPassed() {
		return SendResult{}, ErrSendLimit
	}
	ack, err := d.store(ctx, subject, item, input, answer.DirectSend)
	if err != nil {
		return SendResult{}, storeFailure(asked, err)
	}
	result.State, result.Duplicate = answer.Outcome, ack.Duplicate
	return result, nil
}

func (input SendInput) limitPassed() bool { return input.LimitPassed != nil && input.LimitPassed() }

// store stores item. A person's direct Send that receiver proves goes out with its proof, and its first copy's
// place is recorded for the listener. The message is stored before that record, so a record that fails ends no send.
func (d *Direct) store(ctx context.Context, subject string, item contracts.Envelope, input SendInput, receiver *listenerwire.DirectSendReceiver) (envoybus.StoredAck, error) {
	id := envoybus.SessionSendMsgID(item, input.TargetSession)
	if receiver == nil || input.DirectSend == nil {
		return d.publisher.PublishStoredAck(ctx, subject, item, id)
	}
	ack, err := d.publisher.PublishDirectSend(ctx, subject, item, id, *input.DirectSend, receiver.Epoch)
	if err != nil {
		return ack, err
	}
	attempt := envoybus.DirectSendAttempt{Session: input.TargetSession, Message: input.DirectSend.MessageID, Attempt: input.DirectSend.Attempt}
	publication := envoybus.DirectSendPublication{StreamID: receiver.StreamID, EventID: item.EventID, Epoch: receiver.Epoch}
	if err := d.publisher.RecordDirectSendOrigin(ctx, attempt, publication, ack); err != nil {
		d.logger.Warn("dispatch: a direct message is stored, and the record that proves its first handling is not",
			"session", attempt.Session, "message", attempt.Message, "attempt", attempt.Attempt, "error", err)
	}
	return ack, nil
}

func (d *Direct) resolveFailure(asked string, err error) error {
	var acted *envoybus.ErrMayHaveActed
	var refused *envoybus.ErrBadRequest
	switch {
	case errors.As(err, &acted):
		return unreachable(keepCanceled(fmt.Errorf("%w: %w: %s: %v", ErrUnavailable, ErrReceiptTimeout, asked, err), err))
	case errors.As(err, &refused):
		return requestRefusedError{refused}
	case errors.Is(err, envoybus.ErrTooLarge):
		return tooLargeError{text: err.Error()}
	}
	return d.failure(asked, err)
}

// storeFailure asks for a message that the stream may hold before everything else: a later try of the same
// publish can have been refused for a reason that is final.
func storeFailure(asked string, err error) error {
	switch {
	case errors.Is(err, envoybus.ErrUnacknowledged), errors.Is(err, envoybus.ErrPublicationInProcess):
		return unreachable(keepCanceled(fmt.Errorf("%w: %w: %s: %v", ErrUnavailable, ErrStoreUnconfirmed, asked, err), err))
	case errors.Is(err, envoybus.ErrTooLarge):
		return tooLargeError{text: err.Error()}
	case errors.Is(err, envoybus.ErrPublicationID):
		return fmt.Errorf("%s: %w", asked, err)
	}
	return unreachable(keepCanceled(fmt.Errorf("%w: %s: %v", ErrUnavailable, asked, err), err))
}
