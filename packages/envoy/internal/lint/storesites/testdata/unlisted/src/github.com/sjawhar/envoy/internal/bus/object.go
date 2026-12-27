package bus

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func OpenLegacyObject(js nats.ObjectStoreManager, bucket string) (nats.ObjectStore, error) {
	return js.ObjectStore(bucket)
}

func CreateLegacyObject(js nats.ObjectStoreManager, cfg *nats.ObjectStoreConfig) (nats.ObjectStore, error) {
	return js.CreateObjectStore(cfg)
}

func OpenModernObject(ctx context.Context, js jetstream.ObjectStoreManager, bucket string) (jetstream.ObjectStore, error) {
	return js.ObjectStore(ctx, bucket)
}

func CreateModernObject(ctx context.Context, js jetstream.ObjectStoreManager, cfg jetstream.ObjectStoreConfig) (jetstream.ObjectStore, error) {
	return js.CreateObjectStore(ctx, cfg)
}

func ReadLegacyObject(store nats.ObjectStore) {
	store.Status()
}

func ReadModernObject(ctx context.Context, store jetstream.ObjectStore) {
	store.GetInfo(ctx, "object")
}

type ObjectOpener struct {
	Legacy nats.ObjectStoreManager
	Modern jetstream.ObjectStoreManager
}

func (o ObjectOpener) OpenLegacy(bucket string) error {
	_, err := o.Legacy.ObjectStore(bucket)
	return err
}

func (o ObjectOpener) CreateLegacy(cfg *nats.ObjectStoreConfig) error {
	_, err := o.Legacy.CreateObjectStore(cfg)
	return err
}

func (o ObjectOpener) OpenModern(ctx context.Context, bucket string) error {
	_, err := o.Modern.ObjectStore(ctx, bucket)
	return err
}

func (o ObjectOpener) CreateModern(ctx context.Context, cfg jetstream.ObjectStoreConfig) error {
	_, err := o.Modern.CreateObjectStore(ctx, cfg)
	return err
}
