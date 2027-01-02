package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func issueCalls(core.Deps) Built {
	var server *core.Server
	serving := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(legion.IssueCallOperations(serving), issues.IssueCallOperations(serving)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
