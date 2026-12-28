// Package deliverytest is a test helper that imports the fixture by design.
package deliverytest

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery/deliveryseed" // allowed: a test package imports the fixture by design

// Seed seeds for a test.
func Seed() { deliveryseed.Seed() }
