package bus

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
)

var ErrTooLarge = errors.New("too large to publish whole")

type Keep struct{ Origin string }

type StoredAck struct{ Sequence uint64 }

type Envelope struct{ EventID string }

type CopyTooLargeError struct{ Size, WithoutOrigin, MaxPayload int64 }

func (e *CopyTooLargeError) Error() string { return ErrTooLarge.Error() }

type MessageTooLargeError struct{ Size, MaxPayload int64 }

func (e *MessageTooLargeError) Error() string { return ErrTooLarge.Error() }

type Client struct{}

func (c *Client) StoreCopy(ctx context.Context, subject string, item Envelope, msgID string, keep Keep,
	publish func(context.Context, string, Envelope, string, Keep) (StoredAck, error)) (StoredAck, error) {
	return publish(ctx, subject, item, msgID, keep)
}

func (c *Client) StartCopy(ctx context.Context, subject string, item Envelope, msgID string, keep Keep, timeout time.Duration,
	start func(context.Context, string, Envelope, string, time.Duration, Keep) (func() (StoredAck, error), error)) (func() (StoredAck, error), error) {
	return start(ctx, subject, item, msgID, timeout, keep)
}

func (c *Client) PublishStoredAckKeptFor(ctx context.Context, subject string, item Envelope, msgID string, keep Keep) (StoredAck, error) {
	return StoredAck{}, nil
}

func (c *Client) StartRequestStoredWithin(ctx context.Context, subject string, item Envelope, msgID string, keep Keep) (func() (StoredAck, error), error) {
	return nil, nil
}

func (c *Client) PublishStoredAs(ctx context.Context, subject string, item Envelope, msgID string) error {
	return nil
}

func (c *Client) PublishStoredAck(ctx context.Context, subject string, item Envelope, msgID string) (StoredAck, error) {
	return StoredAck{}, nil
}

func (c *Client) PublishAckWithinKeptFor(ctx context.Context, item Envelope, keep Keep) (StoredAck, error) {
	return StoredAck{}, nil
}

func (c *Client) JS() nats.JetStreamContext { return nil }
