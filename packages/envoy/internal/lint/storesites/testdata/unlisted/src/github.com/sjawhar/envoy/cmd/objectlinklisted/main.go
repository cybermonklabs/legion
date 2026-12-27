package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func main() {}

func legacy(js nats.ObjectStoreManager) {
	store, _ := js.ObjectStore("source")
	store.Get("object")
	store.GetBytes("object")
	store.GetString("object")
	store.GetFile("object", "file")
}

func modern(ctx context.Context, js jetstream.ObjectStoreManager) {
	store, _ := js.ObjectStore(ctx, "source")
	store.Get(ctx, "object")
	store.GetBytes(ctx, "object")
	store.GetString(ctx, "object")
	store.GetFile(ctx, "object", "file")
}
