package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

func main() {}

func legacy(js nats.ObjectStoreManager) {
	store, _ := js.ObjectStore("legacy")
	cfg := legacyConfig("created")
	created, _ := js.CreateObjectStore(cfg)
	alias := store
	alias.Status()
	created.Seal()
	info := alias.GetInfo
	info("object")
}

func legacyConfig(bucket string) *nats.ObjectStoreConfig {
	return &nats.ObjectStoreConfig{Bucket: bucket}
}

func modern(ctx context.Context, js jetstream.ObjectStoreManager) {
	store, _ := js.ObjectStore(ctx, "modern")
	cfg := jetstream.ObjectStoreConfig{}
	cfg.Bucket = "created"
	created, _ := js.CreateObjectStore(ctx, cfg)
	updated, _ := js.UpdateObjectStore(ctx, jetstream.ObjectStoreConfig{Bucket: "updated"})
	upserted, _ := js.CreateOrUpdateObjectStore(ctx, jetstream.ObjectStoreConfig{Bucket: "upserted"})
	alias := store
	alias.Status(ctx)
	created.Seal(ctx)
	updated.GetInfo(ctx, "object")
	upserted.Delete(ctx, "object")
	list := alias.List
	list(ctx)
}

func helpers(ctx context.Context, old nats.ObjectStoreManager, current jetstream.ObjectStoreManager) {
	bus.OpenLegacyObject(old, "helper_old")
	bus.CreateLegacyObject(old, &nats.ObjectStoreConfig{Bucket: "helper_created_old"})
	bus.OpenModernObject(ctx, current, "helper_new")
	bus.CreateModernObject(ctx, current, jetstream.ObjectStoreConfig{Bucket: "helper_created_new"})
	oldStore, _ := old.ObjectStore("handle_old")
	bus.ReadLegacyObject(oldStore)
	newStore, _ := current.ObjectStore(ctx, "handle_new")
	bus.ReadModernObject(ctx, newStore)
}

type legacyOpener interface {
	OpenLegacy(bucket string) error
}

type legacyCreator interface {
	CreateLegacy(cfg *nats.ObjectStoreConfig) error
}

type modernOpener interface {
	OpenModern(ctx context.Context, bucket string) error
}

type modernCreator interface {
	CreateModern(ctx context.Context, cfg jetstream.ObjectStoreConfig) error
}

func hidden(ctx context.Context, old nats.ObjectStoreManager, current jetstream.ObjectStoreManager) {
	var openOld legacyOpener = bus.ObjectOpener{Legacy: old}
	var createOld legacyCreator = bus.ObjectOpener{Legacy: old}
	var openNew modernOpener = bus.ObjectOpener{Modern: current}
	var createNew modernCreator = bus.ObjectOpener{Modern: current}
	openOld.OpenLegacy("hidden_old")
	createOld.CreateLegacy(&nats.ObjectStoreConfig{Bucket: "hidden_created_old"})
	openNew.OpenModern(ctx, "hidden_new")
	createNew.CreateModern(ctx, jetstream.ObjectStoreConfig{Bucket: "hidden_created_new"})
}

func localAccessors(oldResult nats.ObjectResult, newResult jetstream.ObjectResult, oldWatcher nats.ObjectWatcher, newWatcher jetstream.ObjectWatcher, oldStatus nats.ObjectStoreStatus, newStatus jetstream.ObjectStoreStatus, oldBucket *nats.ObjectBucketStatus, newBucket *jetstream.ObjectBucketStatus, names jetstream.ObjectStoreNamesLister, stores jetstream.ObjectStoresLister) {
	oldResult.Info()
	oldResult.Error()
	oldResult.Read(nil)
	oldResult.Close()
	newResult.Info()
	newResult.Error()
	newResult.Read(nil)
	newResult.Close()
	oldWatcher.Updates()
	oldWatcher.Stop()
	newWatcher.Updates()
	newWatcher.Stop()
	oldStatus.Bucket()
	oldStatus.Size()
	newStatus.Bucket()
	newStatus.Size()
	oldBucket.StreamInfo()
	newBucket.StreamInfo()
	names.Name()
	names.Error()
	stores.Status()
	stores.Error()
}
