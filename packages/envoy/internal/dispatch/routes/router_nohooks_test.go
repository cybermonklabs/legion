//go:build !testhooks

package routes

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func everyRouteHooks() core.TestHooks { return core.TestHooks{} }
