//go:build testhooks

package api

import "github.com/sjawhar/envoy/internal/dispatch/apirefusal"

var routePolicyReport func(apirefusal.Violation)

func routePolicyHooks() apirefusal.PolicyHooks {
	return apirefusal.PolicyHooks{Report: routePolicyReport}
}
