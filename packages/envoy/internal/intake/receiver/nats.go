package receiver

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/stores"
)

type natsStore struct {
	js     nats.JetStreamContext
	bodies *bodies.Store
}

// NATSStore binds the provisioned body store. It creates neither a store nor a
// consumer. The program checks the delivery stream and both durables before use.
func NATSStore(js nats.JetStreamContext) (Store, error) {
	store, err := bodies.Open(js, bus.IntakeBodiesBucket)
	if err != nil {
		return nil, err
	}
	return &natsStore{js: js, bodies: store}, nil
}

// PutBody puts body whole through the one put of a body store (bodies.Store.Put).
func (s *natsStore) PutBody(ctx context.Context, name string, body []byte) error {
	return storeError(s.bodies.Put(ctx, name, body))
}

// DeleteBody deletes the object with two purges and no write (bodies.Store.Delete), never
// nats.go's Delete, whose delete marker a full store refuses. The caller races the whole store
// operation against its request bound and keeps the body's budget charge until this call ends.
func (s *natsStore) DeleteBody(ctx context.Context, name string) error {
	return s.bodies.Delete(ctx, name)
}

// Publish sends msg as Delivery.Message built it: its headers already name the stream it expects,
// so the publish adds no header Message did not count against nats-server's header block.
func (s *natsStore) Publish(ctx context.Context, msg *nats.Msg) (bool, error) {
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
	} {
		if errors.Is(err, before) {
			return true
		}
	}
	return false
}
