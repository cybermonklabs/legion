package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apinodes "github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
)

func nodes(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: apinodes.Operations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
