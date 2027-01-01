//go:build testhooks

package textversions

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

// ShortTestHoldRenewal is the renewal interval of a hold under TestHooks.ShortHold.
const ShortTestHoldRenewal = 2 * time.Second

// TestHooks is what a test process changes in the fill (Config.TestHooks). ShortHold shortens the
// hold's renewal interval and expiry, not its loss margin
// (cmd/dispatch: DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD).
type TestHooks struct{ ShortHold bool }

func (h TestHooks) holdOptions(options duty.HoldOptions) duty.HoldOptions {
	if h.ShortHold {
		options.Renew = ShortTestHoldRenewal
		options.TTL = 3 * ShortTestHoldRenewal
	}
	return options
}
