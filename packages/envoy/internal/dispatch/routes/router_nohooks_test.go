//go:build !testhooks

package routes

import "github.com/sjawhar/envoy/internal/dispatch/api"

const hookRoutesBuilt = false

func everyRouteHooks() api.TestHooks { return api.TestHooks{} }
