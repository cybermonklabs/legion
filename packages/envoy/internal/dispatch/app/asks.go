package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func asks(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: apiasks.AskOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
