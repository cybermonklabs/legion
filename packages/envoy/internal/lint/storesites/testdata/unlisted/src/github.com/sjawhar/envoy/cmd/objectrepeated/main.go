package main

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func main() {}

func legacy() {
	store, _ := unknownLegacy()
	store.GetBytes("first")
	store.GetBytes("second")
}

func modern(ctx context.Context) {
	store, _ := unknownModern()
	store.GetBytes(ctx, "first")
	store.GetBytes(ctx, "second")
}

func known(js nats.ObjectStoreManager) {
	store, _ := js.ObjectStore("source")
	store.GetBytes("first")
	store.GetBytes("second")
}

func aliases(js nats.JetStreamContext) {
	lookup := js.StreamInfo
	lookup("S")
	lookup("S")
}

func ambiguous() {
	store, _ := unknownLegacy()
	useErrors(store.GetFile("first", "one"), store.GetFile("second", "two"))
}

func unknownLegacy() (nats.ObjectStore, error) { return nil, nil }

func unknownModern() (jetstream.ObjectStore, error) { return nil, nil }

func useErrors(...error) {}
