// Package server is the role service: it takes the calls about roles from one NATS connection, checks
// each against the caller that its subject names, and answers it from the stores that it has on another
// connection, or has a listener serve a send or say who holds a role.
package server

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roleframe"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// Caller is who makes a call: the caller that the request's subject names, and the caller that its
// authority proves. The two differ where a listener calls for the caller that it delegates. Ceiling is
// that listener's own scope, which limits the call, and nil for every other caller.
type Caller struct {
	Subject  native.RoleServiceCaller
	Verified native.VerifiedDelegatedCaller
	Ceiling  *native.CanonicalScope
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

func checkMessageOf(kind string, request native.RoleSendRequest) (stated contracts.Envelope, fault *RequestError) {
	stated, err := listenerwire.DecodeEnvelope(request.Envelope)
	if err != nil {
		return stated, &RequestError{Status: http.StatusBadRequest, Message: fmt.Sprintf("the envelope cannot be read: %v", err)}
	}
	return stated, checkMessage(kind, request, stated)
}

func checkMessage(kind string, request native.RoleSendRequest, stated contracts.Envelope) *RequestError {
	refuse := func(status int, format string, args ...any) *RequestError {
		return &RequestError{Status: status, Message: fmt.Sprintf(format, args...)}
	}
	lane, _ := strings.CutPrefix(stated.Topic, contracts.RoleTopicPrefix)
	claim, err := contracts.RoleClaimOf(lane)
	if err != nil || lane == stated.Topic || claim.Project != request.Project || claim.Role != request.Role {
		return refuse(http.StatusBadRequest, "the envelope's topic %q does not name role %q of project %q", stated.Topic, request.Role, request.Project)
	}
	if marked, err := contracts.RoleClaimOf(stated.Role); stated.Role != "" && (err != nil || marked.Key != claim.Key) {
		return refuse(http.StatusBadRequest, "the envelope's role is not role %q of project %q", request.Role, request.Project)
	}
	if !namesOneMessage(kind, request.PublicationID, stated.DedupeKey, claim.Key) {
		return refuse(http.StatusBadRequest, "publication_id must equal the envelope's dedupe_key, or, from dispatch alone, be the id of attempt 2 or later at keeping that message for role %s", claim.Key)
	}
	if own := sourceOf(kind); stated.Source != own {
		return refuse(http.StatusForbidden, "a %s states the source %s, not %s", kind, own, stated.Source)
	}
	if err := roleframe.SingleEnvelopeFields(request.Envelope); err != nil {
		return refuse(http.StatusBadRequest, "the envelope states a field in two ways: %v", err)
	}
	return nil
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

var listenersSenders = []string{native.RoleCallerSession, native.RoleCallerDaemon, native.RoleCallerUnnamed}

func refusalOf(caller native.VerifiedDelegatedCaller, stated contracts.Envelope) string {
	switch {
	case !caller.Scope.MaySend():
		return native.RoleSendRefusalForbiddenCaller
	case caller.Kind == native.RoleCallerSession && stated.SourceSession != "" && stated.SourceSession != caller.Session:
		return native.RoleSendRefusalSenderMismatch
	}
	return ""
}
