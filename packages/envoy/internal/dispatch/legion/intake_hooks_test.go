//go:build testhooks

package legion

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"

var _ stopBudgetSetter = (*delivery.HeldDurable)(nil)
