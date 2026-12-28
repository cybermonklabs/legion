package markstore

import (
	"errors"

	"github.com/sjawhar/envoy/internal/kvpublish"
)

// ErrChanged is wrapped by the error of a write whose key is no longer as its Reading found it. The
// caller reads again and judges again.
var ErrChanged = errors.New("the key has changed since it was read")

// ErrReconnected is wrapped by the error of an act whose connection was not the same from the reading
// on which it rests to its answer. Where a write was sent, it can have landed: the caller reads again.
var ErrReconnected = errors.New("the connection to NATS changed since the read")

// ErrNoMark is wrapped by the error of an End whose Reading found no mark that stands.
var ErrNoMark = errors.New("no mark stands to be ended")

// Outage is a failure of NATS or of the store, a full one included. The act can be tried again after
// a new reading.
type Outage struct {
	Op  string
	Err error
}

func (e *Outage) Error() string { return "markstore: " + e.Op + ": " + e.Err.Error() }

func (e *Outage) Unwrap() error { return e.Err }

// Refused is a call that fails again as it stands: a changed key, a missing right, or a value or a key
// that the contract does not allow.
type Refused struct {
	Op  string
	Err error
}

func (e *Refused) Error() string { return "markstore: " + e.Op + ": refused: " + e.Err.Error() }

func (e *Refused) Unwrap() error { return e.Err }

func writeFailure(op string, err error) error {
	if kvpublish.IsOutage(err) {
		return &Outage{Op: op, Err: err}
	}
	return &Refused{Op: op, Err: err}
}
