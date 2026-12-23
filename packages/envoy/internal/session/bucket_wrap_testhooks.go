//go:build testhooks

package session

import "github.com/sjawhar/envoy/internal/bus"

// bucketWrapHook wraps a bucket's handle only in the test build. Its zero value leaves the handle
// unchanged.
type bucketWrapHook struct {
	wrap func(bus.KeyValue) bus.KeyValue
}

func (h bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue {
	if h.wrap == nil {
		return kv
	}
	return h.wrap(kv)
}

// WithSessionBucketWrap wraps the handle of the session bucket OpenSessionRegistry opens, so a test
// sees or holds each call the registry makes through it: wrap is given the handle
// bus.EnsureKeyValue opened, and answers the handle the registry uses in its place, which a test
// builds over the given handle's own jetstream handle and connection (bus.NewKeyValue), wrapping
// its legacy handle and the jetstream handle a write under its caller's context goes through
// (bus.KeyValue.WatchHandle) alike. A watcher's move to another connection (Rewatch) opens a
// handle of its own, which the wrap does not reach. The listener passes none.
func WithSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.bucketWrap.wrap = wrap }
}

// WithKnownSessionBucketWrap wraps the handle of the bucket each attempt of the store opens
// (openBucket), at the start and in the background repair alike, so a test sees or holds each call
// the store makes through it: wrap is given the handle the attempt opened, and answers the handle
// the store uses in its place, which a test builds over the given handle's own jetstream handle
// and connection (bus.NewKeyValue), wrapping its legacy handle and the jetstream handle a write
// under its caller's context goes through (bus.KeyValue.WatchHandle) alike. A watcher's move to
// another connection (Rewatch) opens a handle of its own, which the wrap does not reach. The
// listener passes none.
func WithKnownSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.bucketWrap.wrap = wrap }
}
