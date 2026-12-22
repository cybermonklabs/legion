// Package kv holds the implementation of intake's leaderReader, in a package of its own, so a run
// over intake alone still finds that the interface's method reaches an API request.
package kv

import (
	"context"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/eventline"
)

type Bucket struct {
	JS nats.JetStreamContext
}

func (b Bucket) GetFromLeader(ctx context.Context, key string) error {
	_, err := b.JS.StreamInfo("KV_bucket")
	eventline.APIError("Bucket.GetFromLeader", "STREAM.INFO", err)
	return err
}
