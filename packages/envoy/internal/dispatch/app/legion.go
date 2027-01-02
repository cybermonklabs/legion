package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/plans"
	legionapi "github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func legion(core.Deps) Built {
	var server *core.Server
	served := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(plans.RoleHolderOperations(served), legionapi.TaskTakeOperations(served), issues.AttestationOperations(served),
			plans.RoleFailureOperations(served), issues.NoticeOperations(served), legionapi.WaitOperations(served)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
