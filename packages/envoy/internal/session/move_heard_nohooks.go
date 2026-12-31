//go:build !testhooks && !envoy_observation_test

package session

import "github.com/sjawhar/envoy/internal/kvwatch"

func (c sessionCache) hear(entry kvwatch.Entry) { c.apply(entry) }
