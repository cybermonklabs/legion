package objectcausal

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

var Legacy [2]nats.ObjectStore
var Modern [2]jetstream.ObjectStore

func ReadLegacy() ([][]byte, error) {
	first, err := Legacy[0].GetBytes("link")
	if err != nil {
		return nil, err
	}
	second, err := Legacy[1].GetBytes("link")
	return [][]byte{first, second}, err
}

func ReadModern(ctx context.Context) ([][]byte, error) {
	first, err := Modern[0].GetBytes(ctx, "link")
	if err != nil {
		return nil, err
	}
	second, err := Modern[1].GetBytes(ctx, "link")
	return [][]byte{first, second}, err
}

func SameLegacy() ([]byte, error) {
	return Legacy[0].GetBytes("same")
}

func SameModern(ctx context.Context) ([]byte, error) {
	return Modern[0].GetBytes(ctx, "same")
}

func ReadHelpersLegacy() ([][]byte, error) {
	first, err := nestedLegacy(Legacy[0], "link")
	if err != nil {
		return nil, err
	}
	second, err := nestedLegacy(Legacy[1], "link")
	return [][]byte{first, second}, err
}

func ReadHelpersModern(ctx context.Context) ([][]byte, error) {
	first, err := nestedModern(ctx, Modern[0], "link")
	if err != nil {
		return nil, err
	}
	second, err := nestedModern(ctx, Modern[1], "link")
	return [][]byte{first, second}, err
}

func SameHelpersLegacy() ([]byte, error) {
	return nestedLegacy(Legacy[0], "same")
}

func SameHelpersModern(ctx context.Context) ([]byte, error) {
	return nestedModern(ctx, Modern[0], "same")
}

func nestedLegacy(store nats.ObjectStore, name string) ([]byte, error) {
	return readLegacy(store, name)
}

func nestedModern(ctx context.Context, store jetstream.ObjectStore, name string) ([]byte, error) {
	return readModern(ctx, store, name)
}

func readLegacy(store nats.ObjectStore, name string) ([]byte, error) {
	return store.GetBytes(name)
}

func readModern(ctx context.Context, store jetstream.ObjectStore, name string) ([]byte, error) {
	return store.GetBytes(ctx, name)
}
