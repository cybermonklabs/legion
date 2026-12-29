//go:build testhooks

package store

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

func WithBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) OpenOption {
	return func(o *openOpts) { o.bucketWrap.wrap = wrap }
}
