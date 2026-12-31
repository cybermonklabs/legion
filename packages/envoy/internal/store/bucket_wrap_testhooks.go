//go:build testhooks

package store

import "github.com/sjawhar/envoy/internal/bus"

func WithBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) OpenOption {
	return func(o *openOpts) { o.bucketWrap = bus.KeyValueWrapForTest(wrap) }
}
