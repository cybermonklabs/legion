//go:build testhooks

package session

import "github.com/cybermonklabs/legion/packages/envoy/internal/bus"

func WithSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) SessionRegistryOption {
	return func(o *sessionRegistryOpts) { o.bucketWrap = bus.KeyValueWrapForTest(wrap) }
}

func WithKnownSessionBucketWrap(wrap func(bus.KeyValue) bus.KeyValue) KnownSessionsOption {
	return func(o *knownSessionsOpts) { o.bucketWrap = bus.KeyValueWrapForTest(wrap) }
}
