package receiver

import (
	"context"
	"errors"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/natsgrant"
)

type natsStore struct {
	js     nats.JetStreamContext
	bodies nats.ObjectStore
}

// NATSStore binds the provisioned body store. It creates neither a store nor a
// consumer. The program checks the delivery stream and both durables before use.
func NATSStore(js nats.JetStreamContext) (Store, error) {
	bodies, err := js.ObjectStore(natsgrant.IntakeBodiesBucket)
	if err != nil {
		return nil, err
	}
	return &natsStore{js: js, bodies: bodies}, nil
}

func (s *natsStore) PutBody(ctx context.Context, name string, body []byte) error {
	_, err := s.bodies.PutBytes(name, body, nats.Context(ctx))
	return storeError(err)
}
func (s *natsStore) DeleteBody(ctx context.Context, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The legacy ObjectStore API has no per-call delete option. The caller races
	// the whole store operation against its request bound and keeps the body's
	// budget charge until this call ends.
	err := s.bodies.Delete(name)
	if errors.Is(err, nats.ErrObjectNotFound) {
		return nil
	}
	return err
}
func (s *natsStore) Publish(ctx context.Context, msg *nats.Msg) (bool, error) {
	ack, err := s.js.PublishMsg(msg, nats.Context(ctx), nats.ExpectStream(natsgrant.IntakeDeliveriesStream))
	if err != nil {
		return false, storeError(err)
	}
	return ack.Duplicate, nil
}
func storeError(err error) error {
	if stores.Full(err) {
		return errors.Join(ErrStoreFull, err)
	}
	return err
}
