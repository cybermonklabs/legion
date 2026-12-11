//go:build testhooks

package session

import (
	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
)

// bucketWrapHook wraps a bucket's legacy handle only in the test build. Its zero value leaves
// the handle unchanged.
type bucketWrapHook struct {
	wrap func(nats.KeyValue) nats.KeyValue
}

func (h bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue {
	if h.wrap == nil {
		return kv
	}
	return bus.NewKeyValue(h.wrap(kv.Legacy()), kv.WatchHandle(), kv.Streams())
}

// WithSessionBucketWrap wraps the legacy handle of the session bucket OpenSessionRegistry opens, so
// a test sees or holds each call the registry makes through it: wrap is given the handle
// bus.EnsureKeyValue opened, and what it answers is paired with that handle's own connection
// (bus.NewKeyValue). A watcher's move to another connection (Rewatch) opens a handle of its own,
// which the wrap does not reach. The listener passes none.
func WithSessionBucketWrap(wrap func(nats.KeyValue) nats.KeyValue) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.bucketWrap.wrap = wrap }
}

// WithKnownSessionBucketWrap wraps the legacy handle of the bucket each attempt of the store opens
// (openBucket), at the start and in the background repair alike, so a test sees or holds each call
// the store makes through it: wrap is given the handle the attempt opened, and what it answers is
// paired with that handle's own connection (bus.NewKeyValue). A watcher's move to another
// connection (Rewatch) opens a handle of its own, which the wrap does not reach. The listener
// passes none.
func WithKnownSessionBucketWrap(wrap func(nats.KeyValue) nats.KeyValue) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.bucketWrap.wrap = wrap }
}
