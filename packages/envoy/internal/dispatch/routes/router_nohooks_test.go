//go:build !testhooks

package routes

import "github.com/sjawhar/envoy/internal/dispatch/api"

func everyRouteHooks() api.TestHooks { return api.TestHooks{} }
