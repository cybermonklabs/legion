package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
)

func projects(core.Deps) Built {
	var server *core.Server
	running := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(usecases.ProjectOperations(running), checks.ProjectOperations(running), access.ProjectOperations(running)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
