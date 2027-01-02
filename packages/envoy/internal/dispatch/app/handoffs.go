package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func handoffs(core.Deps) Built {
	var server *core.Server
	onServer := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(issues.HandoffOperations(onServer), legion.HandoffOperations(onServer)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
