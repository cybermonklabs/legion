package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
)

func documents(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: slices.Concat(graph.RoundTripOperations(), apidocuments.EditOperations(func() *core.Server { return server })),
		Background: func(background *api.Background) { server = background.Server },
	}
}
