package envoytest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/listenerwire"
)

// RoleSends takes what goes to a role as the role service does: a holder at work gets it at once, and else the
// stand-in keeps it for the role's next holder. Each message that it takes is one of Sends, whose Session is
// empty where it is kept. A send ends after window. A nil clk is the real one.
func (e *Envoy) RoleSends(clk clock.Clock, window time.Duration) rolesend.Sender {
	return roleSends{e, orReal(clk), window}
}

type roleSends struct {
	envoy  *Envoy
	clock  clock.Clock
	window time.Duration
}

func (s roleSends) holder(role string) (session Session, epoch uint64, live bool) {
	s.envoy.mu.Lock()
	id, epoch := s.envoy.holders[role], s.envoy.epochs[role]
	s.envoy.mu.Unlock()
	if id == "" {
		return Session{}, 0, false
	}
	session, known := s.envoy.session(id)
	return session, epoch, known && session.resolved(s.clock.Now()) == listenerwire.ResolvedLive
}

func (s roleSends) Send(ctx context.Context, request rolesend.Request) rolesend.Answer {
	e := s.envoy
	defer e.serving()()
	ctx, cancel := s.clock.WithTimeout(ctx, s.window)
	defer cancel()
	if request.Deadline != nil && !s.clock.Now().Before(request.Deadline()) {
		return rolesend.Answer{Outcome: rolesend.NotSent}
	}
	item := request.Envelope
	send := Send{
		Role: request.Role, Source: item.Source, Key: strings.TrimPrefix(item.DedupeKey, envoybus.PublishDedupePrefix),
		Text: item.PayloadSummary, Payload: item.Payload, Urgency: item.Urgency, ExpectsReply: item.ExpectsReply,
		ConnectedOnly: request.ConnectedOnly, EventID: item.EventID, Post: item.SourceEventID,
	}
	call := Call{Ask: AskRoleSend, Role: request.Role, Send: &send}
	if held, _, live := s.holder(request.Role); live {
		send.Session, call.Sessions = held.ID, []string{held.ID}
	}
	if err := e.begin(ctx, call); err != nil {
		return roleAnswerOf(err)
	}
	held, epoch, live := s.holder(request.Role)
	if send.Session = ""; live {
		send.Session = held.ID
	}
	switch {
	case live && !held.takes(send.Payload):
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.ForbiddenMode}
	case !live && request.ConnectedOnly:
		return rolesend.Answer{Outcome: rolesend.Refused, Reason: rolesend.SessionStopped}
	}
	e.mu.Lock()
	send = e.keepLocked(send, request.PublicationID)
	landed := e.landed
	e.mu.Unlock()
	if landed != nil {
		if err := landed(ctx, send); err != nil {
			return roleAnswerOf(err)
		}
	}
	if !live {
		return rolesend.Answer{Outcome: rolesend.Stored, EventID: send.EventID}
	}
	return rolesend.Answer{Outcome: rolesend.Delivered, EventID: send.EventID, Holder: held.ID, HolderEpoch: epoch}
}

func (s Session) takes(payload string) bool {
	var frame model.DeliveryFrame
	if len(s.Capabilities) == 0 || json.Unmarshal([]byte(payload), &frame) != nil || frame.Delivery.Mode == "" {
		return true
	}
	return slices.Contains(s.Capabilities, frame.Delivery.Mode)
}

type roleAnswer struct{ answer rolesend.Answer }

func (a roleAnswer) Error() string { return string(a.answer.Outcome) + ": " + a.answer.Reason }

// RoleAnswer is, as the error of a hook at AskRoleSend, the role service's answer to the send.
func RoleAnswer(answer rolesend.Answer) error { return roleAnswer{answer} }

func roleAnswerOf(err error) rolesend.Answer {
	var told roleAnswer
	var away *envoybus.ErrUnavailable
	var bad *envoybus.ErrBadRequest
	switch {
	case errors.As(err, &told):
		return told.answer
	case errors.As(err, &away):
		return rolesend.Answer{Outcome: rolesend.Unavailable}
	case errors.As(err, &bad):
		return rolesend.StatusAnswer(http.StatusBadRequest)
	}
	return rolesend.Answer{Outcome: rolesend.Unavailable, Reason: rolesend.MaybeStored}
}
