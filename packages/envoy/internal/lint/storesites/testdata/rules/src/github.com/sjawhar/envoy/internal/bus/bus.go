package bus

import (
	"context"

	"github.com/nats-io/nats.go"
)

const Stream = "ENVOY_NOTIFICATIONS"

// StreamExists reads the notification stream: a site of bus itself, whose store is a constant.
func StreamExists(js nats.JetStreamContext) bool {
	_, err := js.StreamInfo(Stream)
	return err == nil
}

// EnsureKeyValue opens cfg's bucket and makes it where it is missing: a helper.
func EnsureKeyValue(ctx context.Context, js nats.JetStreamContext, cfg *nats.KeyValueConfig) (nats.KeyValue, error) {
	kv, err := js.KeyValue(cfg.Bucket)
	if err == nil {
		return kv, nil
	}
	return js.CreateKeyValue(cfg)
}

// Opener opens a bucket by its name: Open is a helper an interface can hide.
type Opener struct {
	JS nats.JetStreamContext
}

func (o Opener) Open(bucket string) error {
	_, err := o.JS.KeyValue(bucket)
	return err
}

// Watcher reads its own bucket, whose name no constant holds.
type Watcher struct {
	KV nats.KeyValue
}

func (w Watcher) Read() error {
	_, err := w.KV.Status()
	return err
}
