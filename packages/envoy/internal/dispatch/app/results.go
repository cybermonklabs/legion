package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiresults "github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
)

func results(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: apiresults.ResultOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
