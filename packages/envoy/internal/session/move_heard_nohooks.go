//go:build !testhooks && !envoy_observation_test

package session

import "github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"

func aroundMoveHeard(apply func(kvwatch.Entry)) func(kvwatch.Entry) { return apply }
