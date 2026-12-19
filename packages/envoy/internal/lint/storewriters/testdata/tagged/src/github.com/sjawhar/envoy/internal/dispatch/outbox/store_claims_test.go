//go:build !basebuild

package outbox

import "testing"

// TestAFallbackCopyThePassPublishedIsADelivery is in a file the run's tag leaves out and a build
// with no tag selects, so the rule reads it and counts its test.
func TestAFallbackCopyThePassPublishedIsADelivery(t *testing.T) {} // allowed: a driver in a test file the run ignores and a build with no tag selects

// TestAKeptDeliverysForwardSettleTakesTheStoreLockOrder is in the same file, so the rule reads it
// and counts its test too.
func TestAKeptDeliverysForwardSettleTakesTheStoreLockOrder(t *testing.T) {} // allowed: a driver in a test file the run ignores and a build with no tag selects
