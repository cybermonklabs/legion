package server

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const listenerRefusedMode = "capability"

// Pass has one listener serve what the role service does not, each over one NATS request. It is the Sender
// that hands a send over and answers what the listener answered, and it asks who holds a role.
//
// No listener judges a caller by whether it is Limited. So the Pass itself holds such a caller to the projects of its
// login, and tells it of no holder but itself.
type Pass struct {
	conn   *nats.Conn
	logger *slog.Logger
	sends  *Sends
	wait   time.Duration
}

// NewPass is the Pass that hands over on conn. It waits native.RolePassWait for a listener's answer.
func NewPass(conn *nats.Conn, logger *slog.Logger, sends *Sends) *Pass {
	return &Pass{conn: conn, logger: logger, sends: sends, wait: native.RolePassWait}
}

type ended struct {
	answer         native.RoleSendAnswer
	err            error
	reason         string
	listenerStatus int
}

func (e ended) outcome() string {
	if e.err != nil {
		return outcomeError
	}
	return e.answer.Outcome
}

func (e ended) handover() string {
	switch {
	case e.reason == noListener || e.reason == noAnswer || e.reason == unreadableAnswer:
		return e.reason
	case e.listenerStatus != 0:
		return "answered"
	}
	return "none"
}

// Send hands the send over, and counts and logs it.
func (p *Pass) Send(ctx context.Context, caller Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error) {
	begun, by := time.Now(), callerOf(caller)
	end := refused(request, native.RoleSendRefusalTopicNotInProject)
	if mayPass(by, request.Project) {
		end = p.handOver(ctx, caller, request)
	}
	p.sends.count(caller.kind(), end.outcome(), end.reason)
	level := slog.LevelInfo
	attrs := append(callerAttrs(caller),
		slog.String("publication_id", request.PublicationID),
		slog.String("outcome", end.outcome()),
		slog.String("reason", end.reason),
		slog.String("handover", end.handover()),
		slog.Int("listener_status", end.listenerStatus),
		slog.String("elapsed", time.Since(begun).String()))
	if end.err != nil {
		attrs = append(attrs, slog.String("error", end.err.Error()))
	}
	if end.err != nil || end.answer.Outcome == native.RoleSendOutcomeUnavailable {
		level = slog.LevelWarn
	}
	p.logger.LogAttrs(ctx, level, "role send", attrs...)
	if by.Limited {
		end = end.toldTo(by.Session)
	}
	return end.answer, end.err
}

func mayPass(by rolelease.Caller, project string) bool {
	return !by.Limited || by.Sees(project, nil) == rolelease.Yes
}

func (e ended) toldTo(session string) ended {
	if h := e.answer.Holder; h != nil && h.Session != session {
		e.answer.Holder = nil
		if e.answer.Reason == native.RoleSendRefusalHolderLapsed {
			e.answer.Reason = native.RoleSendRefusalUnclaimed
		}
	}
	if e.reason == listenerRefused {
		e.err = &RequestError{Status: e.listenerStatus, Message: http.StatusText(e.listenerStatus)}
	}
	return e
}

func callerAttrs(caller Caller) []slog.Attr {
	attrs := []slog.Attr{
		slog.String("caller_kind", caller.kind()),
		slog.String("caller", cmp.Or(caller.Verified.Identity, caller.Subject.Identity)),
	}
	if caller.Verified.Kind != "" && caller.Verified.Kind != caller.Subject.Kind {
		attrs = append(attrs, slog.String("through_listener", caller.Subject.Identity))
	}
	return attrs
}

func (p *Pass) handOver(ctx context.Context, caller Caller, request native.RoleSendRequest) ended {
	body, err := native.EncodeRolePassRequest(native.RolePassRequest{
		PublicationID: request.PublicationID, Envelope: request.Envelope, DeliveryMode: request.DeliveryMode, Caller: caller.Verified,
	})
	if err != nil {
		return ended{err: &RequestError{Status: http.StatusBadRequest, Message: err.Error()}, reason: invalidRequest}
	}
	if !p.conn.IsConnected() {
		return unavailable(request, "", noConnection)
	}
	if int64(len(body)) > p.conn.MaxPayload() {
		return refused(request, native.RoleSendRefusalTooLarge)
	}
	reply, fault := p.request(ctx, native.RolePassSubject, body)
	switch fault {
	case noListener:
		return unavailable(request, "", noListener)
	case noAnswer:
		return unavailable(request, native.RoleUnavailableMaybeStored, noAnswer)
	}
	passed, err := native.DecodeRolePassAnswer(reply)
	if err != nil {
		return unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
	}
	end := listenerEnded(request, passed)
	if end.err == nil {
		if _, err := native.EncodeRoleSendAnswer(end.answer); err != nil {
			end = unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
		}
	}
	end.listenerStatus = passed.Status
	return end
}

func (p *Pass) request(ctx context.Context, subject string, body []byte) (reply []byte, fault string) {
	ctx, cancel := context.WithTimeout(ctx, p.wait)
	defer cancel()
	message, err := p.conn.RequestWithContext(ctx, subject, body)
	switch {
	case errors.Is(err, nats.ErrNoResponders):
		return nil, noListener
	case err != nil:
		return nil, noAnswer
	}
	return message.Data, ""
}

// Read asks one listener who holds a role that a listener serves, and answers what it says. It is unavailable
// without an answer that can be read, since then nobody knows whether the role has a holder.
func (p *Pass) Read(ctx context.Context, caller Caller, ask native.RoleLeaseReadRequest) native.RoleLeaseRead {
	by := callerOf(caller)
	if !mayPass(by, ask.Project) {
		return native.RoleLeaseRead{Result: native.LeaseResultNotAllowed}
	}
	answer, fault, err := p.holder(ctx, native.RolePassRead{Role: ask.Role, Project: ask.Project, Caller: caller.Verified})
	if fault == "" {
		if h := answer.Holder; by.Limited && h != nil && h.Session != by.Session {
			return native.RoleLeaseRead{Result: native.LeaseResultNoLease}
		}
		return answer
	}
	attrs := append(callerAttrs(caller), slog.String("role", ask.Role), slog.String("project", ask.Project), slog.String("reason", fault))
	if err != nil {
		attrs = append(attrs, slog.String("error", err.Error()))
	}
	p.logger.LogAttrs(ctx, slog.LevelWarn, "no listener said who holds a role", attrs...)
	return unreadHolder(laterMs)
}

func (p *Pass) holder(ctx context.Context, question native.RolePassRead) (answer native.RoleLeaseRead, fault string, err error) {
	body, err := native.EncodeRolePassRead(question)
	if err != nil {
		return answer, invalidRequest, err
	}
	if !p.conn.IsConnected() {
		return answer, noConnection, nil
	}
	reply, fault := p.request(ctx, native.RolePassReadSubject, body)
	if fault != "" {
		return answer, fault, nil
	}
	if answer, err = native.DecodeRoleLeaseRead(reply); err != nil {
		return answer, unreadableAnswer, err
	}
	return answer, "", nil
}

func refused(request native.RoleSendRequest, reason string) ended {
	return ended{
		answer: native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeRefused, Reason: reason},
		reason: reason,
	}
}

func unavailable(request native.RoleSendRequest, wireReason, reason string) ended {
	return ended{
		answer: native.RoleSendAnswer{
			PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeUnavailable, Reason: wireReason, RetryAfterMS: native.RoleUnavailableRetryMS,
		},
		reason: reason,
	}
}

func listenerEnded(request native.RoleSendRequest, passed native.RolePassAnswer) ended {
	if passed.Status == http.StatusOK || passed.Status == http.StatusAccepted {
		return listenerTook(request, passed)
	}
	var body listenerwire.RoleRefusal
	if json.Unmarshal(passed.Body, &body) != nil {
		return unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
	}
	switch {
	case passed.Status == http.StatusRequestEntityTooLarge:
		return refused(request, native.RoleSendRefusalTooLarge)
	case passed.Status == http.StatusTooManyRequests:
		end := unavailable(request, native.RoleUnavailableSenderRateLimited, native.RoleUnavailableSenderRateLimited)
		end.answer.RetryAfterMS = cmp.Or(passed.RetryAfterMS, end.answer.RetryAfterMS)
		return end
	case passed.Status == http.StatusNotFound && body.Code == listenerwire.CodeRoleNotKept:
		return refused(request, native.RoleSendRefusalNoSourceSession)
	case passed.Status == http.StatusNotFound && body.Reason == native.RoleSendRefusalUnclaimed:
		return refused(request, native.RoleSendRefusalUnclaimed)
	case passed.Status == http.StatusNotFound && body.Reason == native.RoleSendRefusalHolderLapsed && body.Holder != "":
		end := refused(request, native.RoleSendRefusalHolderLapsed)
		end.answer.Holder = &native.RoleSendHolder{
			Session: body.Holder, Process: body.ClientInstanceID, HolderEpoch: body.HolderEpoch, HolderState: string(body.HolderState),
		}
		if _, err := native.EncodeRoleSendAnswer(end.answer); err != nil {
			end.answer.Holder.Process = ""
		}
		return end
	case passed.Status == http.StatusConflict && request.DeliveryMode == native.RoleDeliveryConnectedOnly:
		return refused(request, native.RoleSendRefusalSessionStopped)
	case passed.Status == http.StatusForbidden && body.Reason == listenerRefusedMode:
		return refused(request, native.RoleSendRefusalForbiddenMode)
	case passed.Status == http.StatusForbidden && body.Reason == native.RoleSendRefusalTopicNotInProject:
		return refused(request, native.RoleSendRefusalTopicNotInProject)
	case body.Code == listenerwire.CodeMaybeStored:
		return unavailable(request, native.RoleUnavailableMaybeStored, listenerMaybeStored)
	case strings.HasPrefix(body.Error, listenerwire.PublishDeniedPrefix):
		return unavailable(request, "", listenerPublishDenied)
	case passed.Status == http.StatusServiceUnavailable:
		return unavailable(request, "", listenerUnavailable)
	case passed.Status >= http.StatusInternalServerError:
		return unavailable(request, "", listenerFailed)
	}
	return ended{
		err:    &RequestError{Status: passed.Status, Message: cmp.Or(body.Error, http.StatusText(passed.Status), "refused by the listener")},
		reason: listenerRefused,
	}
}

func listenerTook(request native.RoleSendRequest, passed native.RolePassAnswer) ended {
	var taken listenerwire.PublishResponse
	if json.Unmarshal(passed.Body, &taken) != nil || taken.EventID == "" {
		return unavailable(request, native.RoleUnavailableMaybeStored, unreadableAnswer)
	}
	if taken.Duplicate && taken.Source == "" {
		return refused(request, native.RoleSendRefusalKeyTaken)
	}
	answer := native.RoleSendAnswer{PublicationID: request.PublicationID, Outcome: native.RoleSendOutcomeStored, EventID: taken.EventID}
	if passed.Status == http.StatusAccepted {
		return ended{answer: answer}
	}
	answer.Outcome = native.RoleSendOutcomeDelivered
	if session := cmp.Or(taken.Holder, taken.Recipient); session != "" {
		answer.Holder = &native.RoleSendHolder{Session: session, HolderState: string(taken.HolderState)}
		if taken.Holder != "" && taken.HolderEpoch != nil {
			answer.Holder.HolderEpoch = uint64(*taken.HolderEpoch)
		}
	}
	return ended{answer: answer}
}
