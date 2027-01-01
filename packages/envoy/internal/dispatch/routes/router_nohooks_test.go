//go:build !testhooks

package routes

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const hookRoutesBuilt = false

func everyRouteHooks() core.TestHooks { return core.TestHooks{} }
