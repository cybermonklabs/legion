//go:build !testhooks

package routes

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func everyRouteHooks() core.TestHooks { return core.TestHooks{} }
