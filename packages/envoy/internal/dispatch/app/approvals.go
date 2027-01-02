package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/plans"
)

func approvals(core.Deps) Built {
	var server *core.Server
	running := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(documents.ApprovalOperations(running), plans.ParentApprovalOperations(running)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
