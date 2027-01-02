package server

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// Own is the Sender of a service that holds roles itself. It hands the request to Next unchanged where a
// listener serves the role, but never one that a listener passed on, which is unavailable. Only the stores say
// who serves a role, so without them the send is unavailable: a message that a listener stores for a role of
// the service reaches nobody.
type Own struct {
	Engine func() *roleservice.Engine
	Next   Sender
	Sends  *Sends
	Logger *slog.Logger
}

// Send stores the message for its role. Next counts and logs what it gets, so this one does not.
func (o Own) Send(ctx context.Context, caller Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	engine := o.Engine()
	if engine == nil {
		end := unavailable(request, "", storesUnavailable)
		o.record(ctx, caller, request, end.outcome(), end.reason, nil)
		return end.answer, nil
	}
	origin, err := native.RoleSendSubject(caller.Subject.Kind, caller.Subject.Identity, caller.Subject.ContextID)
	if err != nil {
		return native.RoleSendAnswer{}, err
	}
	answer, err := engine.Send(ctx, callerOf(caller), roleservice.SendRequest{
		Role: request.Role, Project: request.Project, ID: request.PublicationID, Origin: origin, Mode: request.DeliveryMode,
		Envelope: request.Envelope, FromListener: caller.Subject.Kind == native.RoleCallerListener,
	})
	switch {
	case errors.Is(err, roleservice.ErrListenerServes) && caller.Subject.Kind == native.RoleCallerListener:
		end := unavailable(request, "", listenerServes)
		o.record(ctx, caller, request, end.outcome(), end.reason, nil)
		return end.answer, nil
	case errors.Is(err, roleservice.ErrListenerServes):
		return o.Next.Send(ctx, caller, request)
	case errors.Is(err, roleservice.ErrInvalidSend):
		err = &RequestError{Status: http.StatusBadRequest, Message: err.Error()}
		o.record(ctx, caller, request, outcomeError, invalidRequest, err)
		return native.RoleSendAnswer{}, err
	case err != nil:
		return native.RoleSendAnswer{}, err
	}
	if !engine.Stands() && answer.Result != rolelease.SendUnavailable {
		answer = rolelease.SendAnswer{
			Result: rolelease.SendUnavailable, Reason: native.RoleUnavailableMaybeStored, RetryAfterMs: native.RoleUnavailableRetryMS,
		}
	}
	reason := answer.Reason
	switch {
	case reason == native.RoleUnavailableMaybeStored:
		reason = storesMaybeStored
	case answer.Result == rolelease.SendUnavailable:
		reason = cmp.Or(reason, storesUnavailable)
	}
	o.record(ctx, caller, request, answer.Result, reason, nil)
	return sendAnswer(request.PublicationID, answer), nil
}

func chargeOf(limit ratelimit.Limit) func(session string) time.Duration {
	if limit.Every == 0 {
		return nil
	}
	sessions := ratelimit.NewKeyed(limit)
	return func(session string) time.Duration {
		now := time.Now()
		if sessions.AllowAt(session, now) {
			return 0
		}
		return max(sessions.WaitAt(session, now), 1)
	}
}

func sendAnswer(publicationID string, answer rolelease.SendAnswer) native.RoleSendAnswer {
	sent := native.RoleSendAnswer{
		PublicationID: publicationID, Outcome: answer.Result, EventID: answer.EventID, Reason: answer.Reason, RetryAfterMS: answer.RetryAfterMs,
	}
	if h := answer.Holder; h != nil {
		sent.Holder = &native.RoleSendHolder{Session: h.Session, Process: h.Process, HolderEpoch: h.Epoch, HolderState: string(h.State)}
	}
	return sent
}

func (o Own) record(ctx context.Context, caller Caller, request native.RoleSendRequest, outcome, reason string, err error) {
	o.Sends.count(caller.kind(), outcome, reason)
	level := slog.LevelInfo
	attrs := append(callerAttrs(caller), slog.String("publication_id", request.PublicationID), slog.String("outcome", outcome), slog.String("reason", reason))
	if err != nil || outcome == rolelease.SendUnavailable {
		level = slog.LevelWarn
	}
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	o.Logger.LogAttrs(ctx, level, "role send", attrs...)
}
