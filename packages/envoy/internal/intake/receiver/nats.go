package receiver

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/serverheader"
)

type natsStore struct {
	js     nats.JetStreamContext
	bodies *bodies.Store
}

func NATSStore(js nats.JetStreamContext) (Store, error) {
	store, err := bodies.Open(js, bus.IntakeBodiesBucket)
	if err != nil {
		return nil, err
	}
	return &natsStore{js: js, bodies: store}, nil
}

func (s *natsStore) PutBody(ctx context.Context, name string, body []byte) error {
	return storeError(s.bodies.Put(ctx, name, body))
}

func (s *natsStore) DeleteBody(ctx context.Context, name string) error {
	return s.bodies.Delete(ctx, name)
}

func (s *natsStore) Publish(ctx context.Context, msg *nats.Msg) (bool, error) {
	if err := serverheader.Check(msg.Header); err != nil {
		return false, storeError(err)
	}
	ack, err := s.js.PublishMsg(msg, nats.Context(ctx))
	if err != nil {
		return false, storeError(err)
	}
	return ack.Duplicate, nil
}

func storeError(err error) error {
	var refusal *nats.APIError
	switch {
	case stores.Full(err):
		return errors.Join(ErrStoreFull, err)
	case errors.As(err, &refusal), errors.Is(err, nats.ErrNoStreamResponse), refusedBeforeSending(err):
		return errors.Join(ErrRefused, err)
	}
	return err
}

func refusedBeforeSending(err error) bool {
	for _, before := range []error{
		nats.ErrMaxPayload,
		nats.ErrReconnectBufExceeded,
		nats.ErrConnectionDraining,
		nats.ErrBadSubject,
		nats.ErrHeadersNotSupported,
		nats.ErrInvalidConnection,
		nats.ErrInvalidMsg,
		bodies.ErrName,
		serverheader.ErrNamed,
	} {
		if errors.Is(err, before) {
			return true
		}
	}
	return false
}
