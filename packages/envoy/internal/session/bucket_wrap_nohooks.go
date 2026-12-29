//go:build !testhooks

package session

import "github.com/sjawhar/envoy/internal/bus"

type bucketWrapHook struct{}

func (bucketWrapHook) apply(kv bus.KeyValue) bus.KeyValue { return kv }
