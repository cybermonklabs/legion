package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func priorityActs(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: issues.PriorityActOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
