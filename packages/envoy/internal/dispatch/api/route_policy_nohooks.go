//go:build !testhooks

package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
)

func routePolicyHooks() apirefusal.PolicyHooks { return apirefusal.PolicyHooks{} }
