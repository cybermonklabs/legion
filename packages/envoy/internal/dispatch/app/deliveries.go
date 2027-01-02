package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func deliveries(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: conversations.DeliveryOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
