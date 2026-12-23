//go:build !testhooks

package routes

import "github.com/sjawhar/envoy/internal/dispatch/api"

// everyRouteHooks answers the empty switch: the production build's API has no test hooks, and its
// table is every route that build mounts.
func everyRouteHooks() api.TestHooks { return api.TestHooks{} }
