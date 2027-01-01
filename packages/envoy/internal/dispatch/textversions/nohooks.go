//go:build !testhooks

package textversions

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

// TestHooks is empty: the production build runs the fill with no test hook.
type TestHooks struct{}

func (TestHooks) holdOptions(options duty.HoldOptions) duty.HoldOptions { return options }
