package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func main() {}

func legacy(js nats.ObjectStoreManager) {
	store, _ := js.ObjectStore("source")
	store.Get("object")             // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).Get on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetBytes("object")        // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetBytes on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetString("object")       // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetString on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetFile("object", "file") // want `legacy calls \(github.com/nats-io/nats.go.ObjectStore\).GetFile on a store that folds to no constant \[INFO MSG.GET\]`
}

func modern(ctx context.Context, js jetstream.ObjectStoreManager) {
	store, _ := js.ObjectStore(ctx, "source")
	store.Get(ctx, "object")             // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).Get on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetBytes(ctx, "object")        // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetBytes on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetString(ctx, "object")       // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetString on a store that folds to no constant \[INFO MSG.GET\]`
	store.GetFile(ctx, "object", "file") // want `modern calls \(github.com/nats-io/nats.go/jetstream.ObjectStore\).GetFile on a store that folds to no constant \[INFO MSG.GET\]`
}
