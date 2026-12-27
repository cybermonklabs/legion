package objectfolded

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func ReadLegacy(js nats.ObjectStoreManager) ([]byte, error) {
	store, err := js.ObjectStore("A")
	if err != nil {
		return nil, err
	}
	return store.GetBytes("same")
}

func ReadModern(ctx context.Context, js jetstream.ObjectStoreManager) ([]byte, error) {
	store, err := js.ObjectStore(ctx, "A")
	if err != nil {
		return nil, err
	}
	return store.GetBytes(ctx, "same")
}
