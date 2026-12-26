package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
)

func main() {}

func legacy(js nats.ObjectStoreManager) {
	store, _ := bus.OpenLegacyObject(js, "source")
	store.GetBytes("object")
}

func modern(ctx context.Context, js jetstream.ObjectStoreManager) {
	store, _ := bus.OpenModernObject(ctx, js, "source")
	store.GetBytes(ctx, "object")
}

func legacyUnknown() {
	store, _ := unknownLegacy()
	store.GetBytes("object")
}

func modernUnknown(ctx context.Context) {
	store, _ := unknownModern()
	store.GetBytes(ctx, "object")
}

func unknownLegacy() (nats.ObjectStore, error) {
	return nil, nil
}

func unknownModern() (jetstream.ObjectStore, error) {
	return nil, nil
}
