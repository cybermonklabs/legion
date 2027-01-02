package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/plans"
	legionapi "github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func legion(core.Deps) Built {
	var server *core.Server
	served := func() *core.Server { return server }
	return Built{
		Operations: append(plans.RoleHolderOperations(served), legionapi.TaskTakeOperations(served)...),
		Background: func(background *api.Background) { server = background.Server },
	}
}
