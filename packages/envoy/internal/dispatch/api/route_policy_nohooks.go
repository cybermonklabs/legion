//go:build !testhooks

package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

func routePolicyHooks() apirefusal.PolicyHooks { return apirefusal.PolicyHooks{} }
