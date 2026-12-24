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

type Outage struct {
	Op  string
	Err error
}

func (e *Outage) Error() string { return "presence: " + e.Op + ": " + e.Err.Error() }

func (e *Outage) Unwrap() error { return e.Err }

type Refused struct {
	Op  string
	Err error
}

func (e *Refused) Error() string { return "presence: " + e.Op + ": refused: " + e.Err.Error() }

func (e *Refused) Unwrap() error { return e.Err }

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

func failure(op string, err error, conn *nats.Conn, before error, subjects ...string) error {
	if violation := kvpublish.GrantRefusal(conn, before, subjects...); violation != nil {
		return &Refused{Op: op, Err: fmt.Errorf("%w (%w)", violation, err)}
	}
	if serverRefused(err) || errors.Is(err, bus.ErrPublishDenied) || errors.Is(err, jetstream.ErrBucketNotFound) || errors.Is(err, jetstream.ErrInvalidKey) {
		return &Refused{Op: op, Err: err}
	}
	return &Outage{Op: op, Err: err}
}

func writeFailure(op string, err error) error {
	if kvpublish.IsOutage(err) {
		return &Outage{Op: op, Err: err}
	}
	return &Refused{Op: op, Err: err}
}

func deleteFailure(ctx context.Context, op string, err error, readStream func(context.Context) error) error {
	if errors.Is(err, nats.ErrNoResponders) {
		if streamErr := readStream(ctx); errors.Is(streamErr, jetstream.ErrStreamNotFound) {
			return &Refused{Op: op, Err: fmt.Errorf("%w: the bucket's stream is gone: %w", err, streamErr)}
		}
	}
	return writeFailure(op, err)
}
