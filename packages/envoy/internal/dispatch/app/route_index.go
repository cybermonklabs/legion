package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func routeIndex(core.Deps) Built {
	var served *api.Background
	return Built{
		Operations: api.RouteIndexOperations(func() *api.Background { return served }),
		Background: func(background *api.Background) { served = background },
	}
}
