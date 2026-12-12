package presence

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/listenerwire/native"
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

// grantRefusal is the permissions violation the server sent conn since before, the asynchronous
// error conn held when the operation began, when it names a subject of the presence bucket: the
// server's answer to a request the grant does not cover, which it drops unanswered, so the request
// itself ends only as its context does. It is nil when conn is nil or holds no such violation.
func grantRefusal(conn *nats.Conn, before error) error {
	return kvpublish.GrantRefusal(conn, before, "KV_"+native.PresenceBucket, "$KV."+native.PresenceBucket+".")
}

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
// requests went out on, nil where the caller handed op none, and before the asynchronous error it
// held when op began (grantRefusal). An err that is already one of the two is returned as it is.
func failure(op string, err error, conn *nats.Conn, before error) error {
	var outage *Outage
	var refused *Refused
	switch {
	case errors.As(err, &outage), errors.As(err, &refused):
		return err
	}
	if violation := grantRefusal(conn, before); violation != nil {
		return &Refused{Op: op, Err: fmt.Errorf("%w (%w)", violation, err)}
	}
	if serverRefused(err) || errors.Is(err, jetstream.ErrBucketNotFound) || errors.Is(err, jetstream.ErrInvalidKey) {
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

// publishFailure is failure for StopIf's delete, a publish to a key of the presence bucket through
// the caller's JetStream client. A publish no stream answered is a refusal when readStream, a read
// of the bucket's stream, shows the bucket gone, since no stream then captures the key, and an
// outage otherwise: a stream electing a leader answers no publish either.
func publishFailure(ctx context.Context, op string, err error, conn *nats.Conn, before error, readStream func(context.Context) error) error {
	if errors.Is(err, jetstream.ErrNoStreamResponse) && grantRefusal(conn, before) == nil {
		if streamErr := readStream(ctx); errors.Is(streamErr, jetstream.ErrStreamNotFound) {
			return &Refused{Op: op, Err: fmt.Errorf("%w: the bucket's stream is gone: %w", err, streamErr)}
		}
	}
	return failure(op, err, conn, before)
}
