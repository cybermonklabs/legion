//go:build !testhooks

package session

import "github.com/sjawhar/envoy/internal/bus"

// bucketWrapHook is empty: production builds install no bucket wrapper.
type bucketWrapHook struct{}

func (bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue { return kv }
