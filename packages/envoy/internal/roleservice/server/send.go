// Package server is the role service: it takes role sends from one NATS connection, checks each
// against the caller that its subject names, and has a Sender serve it. It stores nothing.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Caller is who asks for a send: the caller that the request's subject names, and the caller that
// its authority proves. The two differ where a listener sends for the caller that it delegates.
type Caller struct {
	Subject  native.RoleServiceCaller
	Verified native.VerifiedDelegatedCaller
}

// Sender serves a role send and answers with its outcome, in an answer that
// native.EncodeRoleSendAnswer takes. It counts and logs each send that it is given. A *RequestError
// is a refusal that the send answer has no reason for.
type Sender interface {
	Send(ctx context.Context, caller Caller, request native.RoleSendRequest) (native.RoleSendAnswer, error)
}

// RequestError is a send that is answered with a status and a text in place of a send answer.
type RequestError struct {
	Status  int
	Message string
}

func (e *RequestError) Error() string { return e.Message }

type statedEnvelope struct {
	Source        string `json:"source"`
	SourceSession string `json:"source_session"`
	SourceEventID string `json:"source_event_id"`
	Topic         string `json:"topic"`
	DedupeKey     string `json:"dedupe_key"`
}

func checkEnvelope(caller Caller, request native.RoleSendRequest) (stated statedEnvelope, refusal string, err error) {
	refuse := func(status int, format string, args ...any) (statedEnvelope, string, error) {
		return statedEnvelope{}, "", &RequestError{Status: status, Message: fmt.Sprintf(format, args...)}
	}
	if err := json.Unmarshal(request.Envelope, &stated); err != nil {
		return refuse(http.StatusBadRequest, "the envelope cannot be read: %v", err)
	}
	lane, _ := strings.CutPrefix(stated.Topic, contracts.RoleTopicPrefix)
	claim, err := contracts.RoleClaimOf(lane)
	if err != nil || lane == stated.Topic || claim.Project != request.Project || claim.Role != request.Role {
		return refuse(http.StatusBadRequest, "the envelope's topic %q does not name role %q of project %q", stated.Topic, request.Role, request.Project)
	}
	if !namesOneMessage(caller.Verified.Kind, request.PublicationID, stated.DedupeKey, claim.Key) {
		return refuse(http.StatusBadRequest, "publication_id must equal the envelope's dedupe_key, or, from dispatch alone, be the id of attempt 2 or later at keeping that message for role %s", claim.Key)
	}
	if status := native.RolePublisherSourceStatus(caller.Verified.Kind, stated.Source); status != 0 {
		return refuse(status, "the envelope's source %s is kept for its own publisher", stated.Source)
	}
	switch {
	case caller.Verified.Kind == native.RoleCallerListener || !caller.Verified.Scope.MaySend():
		refusal = native.RoleSendRefusalForbiddenCaller
	case caller.Verified.Kind == native.RoleCallerSession && stated.SourceSession != "" && stated.SourceSession != caller.Verified.Session:
		refusal = native.RoleSendRefusalSenderMismatch
	}
	return stated, refusal, nil
}

func namesOneMessage(kind, publicationID, dedupeKey, role string) bool {
	if publicationID == dedupeKey {
		return true
	}
	attempt := bus.KeptCopyAttempt(publicationID, dedupeKey, role)
	return kind == native.RoleCallerDispatch && attempt >= 2 && publicationID == bus.KeptAttemptMsgID(dedupeKey, role, attempt)
}
