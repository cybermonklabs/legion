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

func MixedStreamAPIs(ctx context.Context, legacy nats.JetStreamContext, modern jetstream.JetStream) error {
	return mixedStreamAPIs(ctx, legacy, modern, "OBJ_A")
}

func mixedStreamAPIs(ctx context.Context, legacy nats.JetStreamContext, modern jetstream.JetStream, name string) error {
	if _, err := legacy.StreamInfo(name); err != nil {
		return err
	}
	_, err := modern.Stream(ctx, name)
	return err
}

func MixedOperationsLegacy() ([]byte, error) {
	return mixedOperationsLegacy(Legacy[0], "target")
}

func mixedOperationsLegacy(store nats.ObjectStore, name string) ([]byte, error) {
	if _, err := store.GetInfo(name); err != nil {
		return nil, err
	}
	return store.GetBytes(name)
}

func MixedOperationsModern(ctx context.Context) ([]byte, error) {
	return mixedOperationsModern(ctx, Modern[0], "target")
}

func mixedOperationsModern(ctx context.Context, store jetstream.ObjectStore, name string) ([]byte, error) {
	if _, err := store.GetInfo(ctx, name); err != nil {
		return nil, err
	}
	return store.GetBytes(ctx, name)
}

func MixedReadAPIs(ctx context.Context) ([][]byte, error) {
	return mixedReadAPIs(ctx, Legacy[0], Modern[0], "same")
}

func mixedReadAPIs(ctx context.Context, legacy nats.ObjectStore, modern jetstream.ObjectStore, name string) ([][]byte, error) {
	first, err := legacy.GetBytes(name)
	if err != nil {
		return nil, err
	}
	second, err := modern.GetBytes(ctx, name)
	return [][]byte{first, second}, err
}
