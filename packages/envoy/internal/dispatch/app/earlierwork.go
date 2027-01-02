package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func earlierWork(core.Deps) Built {
	var server *core.Server
	bound := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(issues.EarlierWorkOperations(bound), legion.EarlierWorkOperations(bound)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
