//go:build testhooks

package store

import "github.com/sjawhar/envoy/internal/bus"

// bucketWrapHook wraps the interest bucket's handle only in the test build. Its zero value leaves
// the handle unchanged.
type bucketWrapHook struct {
	wrap func(bus.KeyValue) bus.KeyValue
}

func (h bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue {
	if h.wrap == nil {
		return kv
	}
	return h.wrap(kv)
}

// WithBucketWrap wraps the handle of the interest bucket Open opens, so a test sees or holds each
// call the registry makes through it: wrap is given the handle bus.EnsureKeyValue opened, and
// answers the handle the registry uses in its place, which a test builds over the given handle's
// own jetstream handle and connection (bus.NewKeyValue), wrapping its legacy handle and the
// jetstream handle a write under its caller's context goes through (bus.KeyValue.WatchHandle)
// alike, so every call through it is bounded and watched as one through the handle itself. A
// watcher's move to another connection (Rewatch) opens a handle of its own, which the wrap does
// not reach. The listener passes none.
func WithBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) OpenOption {
	return func(o *openOpts) { o.bucketWrap.wrap = wrap }
}
