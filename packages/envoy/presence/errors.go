package presence

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
)

// Outage is a failure of an operation that asking again can clear: NATS down or the connection
// closed, a request no answer reached within its context, a stream or consumer with no leader or
// offline, a publish of Write no stream answered, and a delete of StopIf no stream answered while
// a read of the bucket's stream does not show the bucket gone.
type Outage struct {
	// Op is the operation and the step of it that failed.
	Op  string
	Err error
}

func (e *Outage) Error() string { return "presence: " + e.Op + ": " + e.Err.Error() }

func (e *Outage) Unwrap() error { return e.Err }

// Refused is a failure of an operation that asking again cannot clear: a request the connection's
// grant does not cover, which the server drops and reports to the connection as a permissions
// violation; a request the server answers with a refusal, the bucket missing among them where a
// read or a stream info shows it; and a request this package refuses before sending it, such as a
// record the codec refuses.
type Refused struct {
	// Op is the operation and the step of it that failed.
	Op  string
	Err error
}

func (e *Refused) Error() string { return "presence: " + e.Op + ": refused: " + e.Err.Error() }

func (e *Refused) Unwrap() error { return e.Err }

// serverRefused reports whether err is a JetStream API error, of nats.go's jetstream package or of
// its legacy JetStream context, whose code is not kvpublish.Unavailable.
func serverRefused(err error) bool {
	var apiErr *jetstream.APIError
	if errors.As(err, &apiErr) {
		return !kvpublish.Unavailable(uint16(apiErr.ErrorCode))
	}
	var legacy *nats.APIError
	if errors.As(err, &legacy) {
		return !kvpublish.Unavailable(uint16(legacy.ErrorCode))
	}
	return false
}

// failure is err, the failure of op, as the *Outage or *Refused it is. conn is the connection op's
// requests went out on, nil where the caller handed op none, before the asynchronous error it held
// when op began, and subjects the subjects of the requests that failed. A permissions violation
// conn received since, naming a publish to one of subjects, is the server's refusal of that
// request, which it drops unanswered (kvpublish.GrantRefusal); a request that confirms its publish
// answers that refusal itself (bus.ErrPublishDenied).
func failure(op string, err error, conn *nats.Conn, before error, subjects ...string) error {
	if violation := kvpublish.GrantRefusal(conn, before, subjects...); violation != nil {
		return &Refused{Op: op, Err: fmt.Errorf("%w (%w)", violation, err)}
	}
	if serverRefused(err) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, jetstream.ErrBucketNotFound) || errors.Is(err, jetstream.ErrInvalidKey) {
		return &Refused{Op: op, Err: err}
	}
	return &Outage{Op: op, Err: err}
}

// writeFailure is err, the failure of op's publish through kvpublish, as the *Outage or *Refused
// its class is (kvpublish.IsOutage).
func writeFailure(op string, err error) error {
	if kvpublish.IsOutage(err) {
		return &Outage{Op: op, Err: err}
	}
	return &Refused{Op: op, Err: err}
}

// deleteFailure is writeFailure for StopIf's delete through kvpublish, but for a delete the server
// answered "no responders", since no stream captures the key's subject: a refusal when readStream,
// a read of the bucket's stream, shows the bucket gone, and an outage otherwise, as a stream
// electing a leader answers no publish either.
func deleteFailure(ctx context.Context, op string, err error, readStream func(context.Context) error) error {
	if errors.Is(err, nats.ErrNoResponders) {
		if streamErr := readStream(ctx); errors.Is(streamErr, jetstream.ErrStreamNotFound) {
			return &Refused{Op: op, Err: fmt.Errorf("%w: the bucket's stream is gone: %w", err, streamErr)}
		}
	}
	return writeFailure(op, err)
}
