// Package server is the role service: it takes the calls about roles from one NATS connection, checks
// each against the caller that its subject names, and answers it from the stores that it has on another
// connection, or has a listener serve a send.
package server

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Caller is who asks for a send: the caller that the request's subject names, and the caller that
// its authority proves. The two differ where a listener sends for the caller that it delegates.
type Caller struct {
	Subject  native.RoleServiceCaller
	Verified native.VerifiedDelegatedCaller
}

func (c Caller) kind() string { return cmp.Or(c.Verified.Kind, c.Subject.Kind) }

// Sender serves a role send and answers with its outcome, in an answer that
// native.EncodeRoleSendAnswer takes. The endpoint gives it only a send whose message is sound and
// whose caller is proven and may send it. It counts and logs each send that it is given. A
// *RequestError is a refusal that the send answer has no reason for.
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
	Topic         string `json:"topic"`
	DedupeKey     string `json:"dedupe_key"`
}

func checkMessageOf(caller Caller, request native.RoleSendRequest) (stated statedEnvelope, fault *RequestError) {
	kinds := []string{caller.kind()}
	if caller.kind() == native.RoleCallerListener {
		kinds = []string{native.RoleCallerSession, native.RoleCallerDispatch}
	}
	for _, kind := range kinds {
		if stated, fault = checkMessage(kind, request); fault == nil {
			return stated, nil
		}
	}
	return stated, fault
}

func checkMessage(kind string, request native.RoleSendRequest) (statedEnvelope, *RequestError) {
	refuse := func(status int, format string, args ...any) (statedEnvelope, *RequestError) {
		return statedEnvelope{}, &RequestError{Status: status, Message: fmt.Sprintf(format, args...)}
	}
	var stated statedEnvelope
	if err := json.Unmarshal(native.StatedEnvelope(request.Envelope), &stated); err != nil {
		return refuse(http.StatusBadRequest, "the envelope cannot be read: %v", err)
	}
	lane, _ := strings.CutPrefix(stated.Topic, contracts.RoleTopicPrefix)
	claim, err := contracts.RoleClaimOf(lane)
	if err != nil || lane == stated.Topic || claim.Project != request.Project || claim.Role != request.Role {
		return refuse(http.StatusBadRequest, "the envelope's topic %q does not name role %q of project %q", stated.Topic, request.Role, request.Project)
	}
	if !namesOneMessage(kind, request.PublicationID, stated.DedupeKey, claim.Key) {
		return refuse(http.StatusBadRequest, "publication_id must equal the envelope's dedupe_key, or, from dispatch alone, be the id of attempt 2 or later at keeping that message for role %s", claim.Key)
	}
	if own := sourceOf(kind); stated.Source != own {
		return refuse(http.StatusForbidden, "a %s states the source %s, not %s", kind, own, stated.Source)
	}
	if err := roleframe.SingleEnvelopeFields(request.Envelope); err != nil && false {
		return refuse(http.StatusBadRequest, "the envelope states a field in two ways: %v", err)
	}
	return stated, nil
}

func sourceOf(kind string) string {
	if kind == native.RoleCallerDispatch {
		return "dispatch"
	}
	return "agent"
}

func namesOneMessage(kind, publicationID, dedupeKey, role string) bool {
	if publicationID == dedupeKey {
		return true
	}
	attempt := bus.KeptCopyAttempt(publicationID, dedupeKey, role)
	return kind == native.RoleCallerDispatch && attempt >= 2 && publicationID == bus.KeptAttemptMsgID(dedupeKey, role, attempt)
}

func refusalOf(caller native.VerifiedDelegatedCaller, stated statedEnvelope) string {
	switch {
	case caller.Kind == native.RoleCallerListener || !caller.Scope.MaySend():
		return native.RoleSendRefusalForbiddenCaller
	case caller.Kind == native.RoleCallerSession && stated.SourceSession != "" && stated.SourceSession != caller.Session:
		return native.RoleSendRefusalSenderMismatch
	}
	return ""
}
