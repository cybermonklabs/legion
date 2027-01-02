package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/checkins"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func agents(core.Deps) Built {
	var server *core.Server
	current := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(conversations.AgentOperations(current), checkins.AgentOperations(current)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
