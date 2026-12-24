//go:build !testhooks

package docs

import "github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"

func resetSafeDeleteSwitches(*safedeletehooks.Switches) {}
