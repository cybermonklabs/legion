package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiinbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
)

func inbox(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: apiinbox.Operations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
