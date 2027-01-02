package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func projectCalls(core.Deps) Built {
	var server *core.Server
	serving := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(issues.ProjectCallOperations(serving), legion.ProjectCallOperations(serving)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
