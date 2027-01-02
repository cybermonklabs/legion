package envoy

import (
	"context"
	"errors"
	"fmt"
)

// ErrUnavailable reports that Envoy gave a request no answer that Dispatch can use.
var ErrUnavailable = errors.New("envoy unavailable")

// ErrUnreachable marks each ErrUnavailable that a later try can end: nothing answered, or what answered cannot
// say yet. Every other ErrUnavailable is an answer, such as a refused request, which a repeat only gets again. An
// ErrUnreachable failure is ErrUnavailable too, with the same text.
var ErrUnreachable = errors.New("envoy unreachable")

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

// ErrReceiptTimeout reports a send that Envoy may have acted on, and whose answer did not come. The agent can have
// the message. Only Send returns it.
var ErrReceiptTimeout = errors.New("envoy did not answer the send in time")

// ErrStoreUnconfirmed reports a send whose message may be stored: the stream did not confirm it. As after
// ErrReceiptTimeout, the agent can have it. Only Send returns it.
var ErrStoreUnconfirmed = errors.New("envoy could not confirm the send was stored")

// ErrSendLimit reports a send whose limit passed before the message went out.
var ErrSendLimit = errors.New("the send's limit passed before the message went out")

// ErrNotFound reports that Envoy has no record of the session.
var ErrNotFound = errors.New("envoy: session not found")

// ErrStillRegistered reports the answer to a stopped-move read (StoppedMoveOwner, StoppedMoveRegistration) of a
// session that still has a registration. While that stands the session has no stopped record to read, and the same
// read can be answered once it is gone.
var ErrStillRegistered = errors.New("envoy: the session still has a registration")

// ErrNoRoleHolder reports the role service's own answer that no session holds the role. It is the one
// decided "nobody" that a read of a role answers: every ErrUnavailable says nothing about who holds it.
var ErrNoRoleHolder = errors.New("envoy: no session holds the role")

type noRoleHolderError struct{ role string }

func (e noRoleHolderError) Error() string        { return "no holder for role " + e.role }
func (e noRoleHolderError) Is(target error) bool { return target == ErrNoRoleHolder }

type lookupNotFoundError struct{ handoff bool }

func (lookupNotFoundError) Error() string { return ErrNotFound.Error() }

func (lookupNotFoundError) Is(target error) bool { return target == ErrNotFound }

// HandsOff reports whether err is SessionIncludingStopped's ErrNotFound of a session whose next message Envoy
// would hand to its Legion daemon instead of refusing it.
func HandsOff(err error) bool {
	var notFound lookupNotFoundError
	return errors.As(err, &notFound) && notFound.handoff
}

// ErrTooLarge reports that the message does not fit into what Envoy stores. Send then sends the frame's stand-in
// once under the same key, so a caller that gets it knows that the stand-in was refused too.
var ErrTooLarge = errors.New("envoy: the message is too large")

type tooLargeError struct{ text string }

func (e tooLargeError) Error() string { return e.text }

func (e tooLargeError) Is(target error) bool { return target == ErrTooLarge }

type noSessionError struct{ text string }

func (e noSessionError) Error() string { return e.text }

func (e noSessionError) Is(target error) bool { return target == ErrNotFound }

// ErrRefilling reports a list (Sessions, SessionsByID, ListInterests) that Envoy refused because its own copy is
// not whole yet, so the list could miss a live agent. It is no ErrUnavailable: a caller says that the list is
// refilling, and never reads it as an empty one. Every *RefillingError matches it, and holds when to ask again.
var ErrRefilling = errors.New("envoy: the agent list is refilling")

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
