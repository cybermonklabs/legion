package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func specCheckResults(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: checks.SpecCheckResultOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
