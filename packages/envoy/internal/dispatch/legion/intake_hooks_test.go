//go:build testhooks

package legion

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

var _ stopBudgetSetter = (*delivery.HeldDurable)(nil)
