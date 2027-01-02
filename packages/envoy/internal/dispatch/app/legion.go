package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	legionapi "github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func legion(core.Deps) Built {
	var server *core.Server
	served := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(issues.RoleHolderOperations(served), legionapi.TaskTakeOperations(served), issues.RecordOperations(served), issues.NoticeOperations(served), legionapi.WaitOperations(served)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
