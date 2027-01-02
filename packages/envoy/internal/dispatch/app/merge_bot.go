package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func mergeBot(core.Deps) Built { return onServer(delivery.MergeBotOperations) }

func issueChanges(core.Deps) Built { return onServer(legion.IssueChangeOperations) }

func onServer(operations func(server func() *core.Server) []routing.Binding) Built {
	var server *core.Server
	return Built{
		Operations: operations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
