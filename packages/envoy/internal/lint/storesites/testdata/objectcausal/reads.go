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
