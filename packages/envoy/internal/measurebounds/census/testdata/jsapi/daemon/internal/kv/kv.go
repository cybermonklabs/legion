// Package kv holds the one implementation of intake's leaderReader, whose method holds a site of
// its own, so a call of the interface's method is no site.
package kv

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/nats-io/nats.go"
)

type Bucket struct {
	JS nats.JetStreamContext
}

func (b Bucket) GetFromLeader(ctx context.Context, key string) error {
	_, err := b.JS.StreamInfo("KV_bucket")
	eventline.APIError("Bucket.GetFromLeader", "STREAM.INFO", err)
	return err
}
