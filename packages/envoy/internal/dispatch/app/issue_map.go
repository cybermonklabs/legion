package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/nodes"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func issueMap(core.Deps) Built { return onServer(nodes.IssueMapOperations) }

func runCalls(core.Deps) Built { return onServer(issues.RunOperations) }

// onServer is a module whose handlers run on the server that the module was built for, which is there
// only once package api has registered it.
func onServer(operations func(server func() *core.Server) []routing.Binding) Built {
	var server *core.Server
	return Built{
		Operations: operations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
