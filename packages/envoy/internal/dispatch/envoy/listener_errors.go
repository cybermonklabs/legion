package envoy

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/listenerclient"
	"github.com/sjawhar/envoy/listenerwire"
)

// ErrUnavailable reports that the Envoy listener could not serve a request.
var ErrUnavailable = errors.New("envoy listener unavailable")

// ErrUnreachable marks the ErrUnavailable failures no listener answered: the request found no
// connection, lost it, or ran out of time before an answer, or a listener outage status came back
// (listenerwire.Outage: a 408, a 429, a 5xx but 500) - a gateway in front of a listener that is
// gone, a listener behind its starting gate (cmd/listener/starting_gate.go startingGate), a proxy
// that did not take the request in time or that limits how often it is asked. Those are what a
// listener being replaced or overloaded gives for a few seconds, so asking again a little later
// may be answered. Every other ErrUnavailable - a status the listener chose, such as the 401 it
// gives a token it refuses or the 500 of a record it cannot decode, or an answer that does not
// decode - is the listener's own answer, which asking again only repeats. An ErrUnreachable
// failure is ErrUnavailable too, with the same text, so a caller that asks only
// errors.Is(err, ErrUnavailable) reads it exactly as before.
var ErrUnreachable = errors.New("envoy listener unreachable")

type unreachableError struct{ error }

func (unreachableError) Is(target error) bool { return target == ErrUnreachable }

func (e unreachableError) Unwrap() error { return e.error }

func unreachable(err error) error { return unreachableError{err} }

type canceledError struct{ error }

func (canceledError) Is(target error) bool { return target == context.Canceled }

func (e canceledError) Unwrap() error { return e.error }

func keepCanceled(failure, cause error) error {
	if errors.Is(cause, context.Canceled) {
		return canceledError{failure}
	}
	return failure
}

func unavailableStatus(code int, err error) error {
	if listenerwire.Outage(code) {
		return unreachable(err)
	}
	return err
}

// ErrReceiptTimeout reports a send the listener never answered within the client's window.
// The message may have landed: the listener publishes the envelope, or keeps a role's copy,
// before it answers (cmd/listener/api.go), so the agent may already hold it. ErrStoreUnconfirmed
// reports the same uncertainty when the listener did answer 503 maybe_stored: a publish was not
// acknowledged, or a keyed lookup found an earlier same-ID publish still in process and could not
// settle it. Only the two delivery paths return ErrReceiptTimeout (Send, PublishToRole).
// A session or role resolution lookup that times out sends no message.
var ErrReceiptTimeout = errors.New("envoy listener did not answer the send in time")

// ErrSendLimit reports a send whose limit passed before its next HTTP request started.
var ErrSendLimit = errors.New("envoy listener send limit passed before the request started")

// ErrNotFound reports that the listener has no record of the requested session.
var ErrNotFound = errors.New("envoy listener: session not found")

// ErrStillRegistered reports the listener's own answer to a stopped-move read (StoppedMoveOwner,
// StoppedMoveRegistration) of a session that still has a registry entry: its 409 with the code
// listenerwire.CodeStillRegistered. While that entry stays the session has no stopped record to
// read, and the same read can be answered once the listener removes it. It is neither ErrNotFound
// nor ErrUnavailable: the listener answered, and named the session.
var ErrStillRegistered = errors.New("envoy listener: the session still has a registration")

// ErrNoRoleHolder reports the listener's own answer to a role lookup that no live session holds the
// role: a 404 whose refusal names no claim (roleholder.Unclaimed) or a holder that has lapsed and
// that this client did not resolve to a record (roleholder.HolderLapsed). Every such error matches
// it under errors.Is and reads as the listener's own reason. It is the one decided "nobody" a role
// lookup answers: a status the listener chose otherwise - a 500 for a claim record it cannot read -
// and every ErrUnavailable say nothing about who holds the role.
var ErrNoRoleHolder = errors.New("envoy listener: no live session holds the role")

type roleRefusalError struct {
	kind      error
	reason    string
	answering bool
}

func (e roleRefusalError) Error() string        { return e.reason }
func (e roleRefusalError) Is(target error) bool { return target == e.kind }

// RoleAnswers reports whether err is Role's ErrNoRoleHolder whose refusal said that the role
// token's project last stated its Legion daemon answers for its stopped agents
// (listenerwire.RoleRefusal.Answering): a publish for the role is then handed to that daemon or
// kept for the role's first holder (PublishToRole) rather than refused. It is false for every
// other error, and for the refusal of a listener that hands nothing off - an edge listener, one
// that predates the field - which leaves the field out.
func RoleAnswers(err error) bool {
	var refusal roleRefusalError
	return errors.As(err, &refusal) && refusal.kind == ErrNoRoleHolder && refusal.answering
}

type lookupNotFoundError struct{ handoff bool }

func (lookupNotFoundError) Error() string { return ErrNotFound.Error() }

func (lookupNotFoundError) Is(target error) bool { return target == ErrNotFound }

// HandsOff reports whether err is SessionIncludingStopped's ErrNotFound whose refusal said that a
// send to the session would now be handed to its Legion daemon rather than refused
// (listenerwire.NoLiveSessionRefusal.Handoff). It is false for every other error, a 400 or a 413
// and a 404 whose body does not decode among them, and for the refusal of a listener that hands
// nothing off - an edge listener, one that predates the field - which leaves the field out.
func HandsOff(err error) bool {
	var notFound lookupNotFoundError
	return errors.As(err, &notFound) && notFound.handoff
}

// ErrRoleNotKept reports the listener's 404 to a send marked with a role (SendInput.Role) that
// kept nothing (listenerwire.CodeRoleNotKept): the role's claim no longer named the send's target,
// no session holds the role live and no Legion daemon took the message, and the send names no
// source session, so a kept copy would have ended with no word to anyone. The listener raised the
// role's wake report, so a released pod may claim the role again, and a send made again then
// reaches it. Every such error matches it under errors.Is and reads as the listener's own reason,
// which the delivery attempt records.
var ErrRoleNotKept = errors.New("envoy listener: a send for a role no session holds live was not kept")

// ErrTooLarge reports the listener's 413 to a send or a role publish: the message leaves too little room
// under the message bus's max payload, or its request is past what the listener reads. Send and
// PublishToRole then send the frame's stand-in once under the same key, so a caller that gets it knows
// that the stand-in was refused too. It reads as the listener's own reason, which the delivery attempt
// records.
var ErrTooLarge = errors.New("envoy listener: the message is too large")

type tooLargeError struct{ text string }

func (e tooLargeError) Error() string { return e.text }

func (e tooLargeError) Is(target error) bool { return target == ErrTooLarge }

type noSessionError struct {
	text string
	gone bool
}

func (e noSessionError) Error() string { return e.text }

func (e noSessionError) Is(target error) bool {
	return target == ErrNotFound || e.gone && target == ErrSessionGone
}

// ErrSessionGone reports a send the listener refused 404 with its no-live-session answer for a
// session it holds neither a registration nor a known-session record of
// (listenerwire.NoLiveSessionRefusal with State listenerwire.SessionGone). It is ErrNotFound too.
var ErrSessionGone = errors.New("the listener knows no registration of the target session")

// ErrRefilling reports a list read (Sessions, SessionsByID, ListInterests) the listener refused
// because its copy of the bucket cannot be served yet: it has not completed a read of the bucket,
// or has not followed it for longer than its stale bound (cmd/listener writeListRefilling). It is
// not ErrUnavailable: the listener answered, and said exactly that a list from it now could be
// missing a live agent, so a caller says "refilling" rather than "unreachable", and never reads
// it as an empty list. Every *RefillingError matches it under errors.Is; errors.As reaches the
// RefillingError for the Retry-After the listener sent.
var ErrRefilling = errors.New("envoy listener: the agent list is refilling")

const listenerRefillingCode = listenerwire.CodeRefilling

// RefillingError is ErrRefilling as one list read met it.
type RefillingError struct {
	RetryAfter string
	answered   string
	reason     string
}

func (e *RefillingError) Error() string {
	return fmt.Sprintf("%v: %s: %s", ErrRefilling, e.answered, e.reason)
}

// Is makes every RefillingError match ErrRefilling.
func (e *RefillingError) Is(target error) bool { return target == ErrRefilling }

func decodeRefusal(refusal *listenerclient.Refusal, body any) error {
	return json.NewDecoder(bytes.NewReader(refusal.Body)).Decode(body)
}

func unavailableGetStatus(refusal *listenerclient.Refusal) error {
	err := fmt.Errorf("%w: %s returned %d", ErrUnavailable, refusal.Route, refusal.Status)
	var failure listenerwire.APIError
	if decodeRefusal(refusal, &failure) == nil && failure.Error != "" {
		err = fmt.Errorf("%w: %s", err, failure.Error)
	}
	return unavailableStatus(refusal.Status, err)
}

func listenerResponseError(refusal *listenerclient.Refusal) error {
	var body listenerwire.APIError
	if err := decodeRefusal(refusal, &body); err != nil {
		return listenerRefusal(refusal, "")
	}
	if refusal.Status == http.StatusServiceUnavailable && body.Code == listenerwire.CodeMaybeStored {
		return unreachable(fmt.Errorf("%w: %w: listener returned %d: %s", ErrUnavailable, ErrStoreUnconfirmed, refusal.Status, body.Error))
	}
	if refusal.Status == http.StatusNotFound && body.Code == listenerwire.CodeRoleNotKept && body.Error != "" {
		return roleRefusalError{kind: ErrRoleNotKept, reason: body.Error}
	}
	if refusal.Status == http.StatusConflict && body.Code == listenerwire.CodeSearchIntakeController {
		return ErrSearchIntakeController
	}
	if refusal.Status == http.StatusServiceUnavailable && body.Code == listenerwire.CodeControllerDeliveryUnavailable {
		return controllerDeliveryUnavailableError{listenerRefusal(refusal, body.Error)}
	}
	return listenerRefusal(refusal, body.Error)
}

// ErrStoreUnconfirmed reports a send, or a role publish (PublishToRole), the listener answered 503
// with the code that says the message may be stored (listenerwire.CodeMaybeStored).
// A publish was not acknowledged, or a keyed lookup found an earlier same-ID publish still in
// process and could not settle it. The message may already be stored, as after ErrReceiptTimeout.
// Unlike ErrReceiptTimeout, the listener did answer. It is ErrUnavailable and ErrUnreachable too,
// as every 503 is.
var ErrStoreUnconfirmed = errors.New("envoy listener could not confirm the send was stored")

// ErrSearchIntakeController means the broker guard refused a Search intake send before storage.
var ErrSearchIntakeController = errors.New("the recipient holds or is taking a controller role")

// ErrControllerDeliveryUnavailable reports that the listener refused an automatic send before publication,
// or that no listener serving the routine route answered a routine send or publish (Send, PublishToRole).
var ErrControllerDeliveryUnavailable = errors.New("controller delivery authority is unavailable")

type controllerDeliveryUnavailableError struct{ error }

func (controllerDeliveryUnavailableError) Is(target error) bool {
	return target == ErrControllerDeliveryUnavailable
}

func (e controllerDeliveryUnavailableError) Unwrap() error { return e.error }

func listenerRefusal(refusal *listenerclient.Refusal, reason string) error {
	code := refusal.Status
	if code == http.StatusRequestEntityTooLarge {
		return tooLargeError{text: cmp.Or(reason, fmt.Sprintf("listener returned %d", code))}
	}
	if reason != "" {
		if listenerwire.Outage(code) {
			return unreachable(fmt.Errorf("%w: listener returned %d: %s", ErrUnavailable, code, reason))
		}
		return errors.New(reason)
	}
	return unavailableStatus(code, fmt.Errorf("%w: listener returned %d", ErrUnavailable, code))
}

func listFailure(refusal *listenerclient.Refusal) error {
	var body listenerwire.APIError
	if refusal.Status == http.StatusServiceUnavailable && decodeRefusal(refusal, &body) == nil && body.Code == listenerRefillingCode {
		return &RefillingError{
			RetryAfter: refusal.Header.Get("Retry-After"),
			answered:   fmt.Sprintf("%s returned %d", refusal.Route, refusal.Status), reason: body.Error,
		}
	}
	return unavailableGetStatus(refusal)
}
