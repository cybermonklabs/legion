//go:build testhooks

package session

import "github.com/sjawhar/envoy/internal/bus"

type bucketWrapHook struct {
	wrap func(bus.KeyValue) bus.KeyValue
}

func (h bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue {
	if h.wrap == nil {
		return kv
	}
	return h.wrap(kv)
}

func WithSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.bucketWrap.wrap = wrap }
}

func WithKnownSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.bucketWrap.wrap = wrap }
}
