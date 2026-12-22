package positions

import "github.com/sjawhar/envoy/internal/kvpublish"

// Outage is a failure of a write that asking again can clear: NATS down or the connection closed,
// a publish no stream answered, one no answer reached within its context with no permissions
// violation of its subject, and a stream that cannot answer now (kvpublish.Unavailable).
type Outage struct {
	// Op is the write that failed.
	Op  string
	Err error
}

func (e *Outage) Error() string { return "positions: " + e.Op + ": " + e.Err.Error() }

func (e *Outage) Unwrap() error { return e.Err }

// Refused is a failure of a write that asking again cannot clear: a publish the connection's grant
// does not cover, which the server drops and reports to the connection as a permissions violation;
// a publish the stream answers with a refusal, among them the conflict of a write or a delete at a
// revision the key has moved past, for which errors.Is(err, jetstream.ErrKeyRevisionMismatch)
// holds; and a write this package refuses before sending it, such as a position the codec refuses.
type Refused struct {
	// Op is the write that failed.
	Op  string
	Err error
}

func (e *Refused) Error() string { return "positions: " + e.Op + ": refused: " + e.Err.Error() }

func (e *Refused) Unwrap() error { return e.Err }

// writeFailure is err, the failure of op's publish through kvpublish, as the *Outage or *Refused
// its class is (kvpublish.IsOutage).
func writeFailure(op string, err error) error {
	if kvpublish.IsOutage(err) {
		return &Outage{Op: op, Err: err}
	}
	return &Refused{Op: op, Err: err}
}
