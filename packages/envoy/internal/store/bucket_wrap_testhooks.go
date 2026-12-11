//go:build testhooks

package store

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// bucketWrapHook wraps the interest bucket's legacy handle only in the test build. Its zero value
// leaves the handle unchanged.
type bucketWrapHook struct {
	wrap func(nats.KeyValue) nats.KeyValue
}

func (h bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue {
	if h.wrap == nil {
		return kv
	}
	return bus.NewKeyValue(h.wrap(kv.Legacy()), kv.WatchHandle(), kv.Streams())
}

// WithBucketWrap wraps the legacy handle of the interest bucket Open opens, so a test sees or holds
// each call the registry makes through it: wrap is given the handle bus.EnsureKeyValue opened, and
// what it answers is paired with that handle's own connection (bus.NewKeyValue), so every call
// through it is bounded and watched as one through the handle itself. A watcher's move to another
// connection (Rewatch) opens a handle of its own, which the wrap does not reach. The listener
// passes none.
func WithBucketWrap(wrap func(nats.KeyValue) nats.KeyValue) OpenOption {
	return func(o *openOpts) { o.bucketWrap.wrap = wrap }
}
