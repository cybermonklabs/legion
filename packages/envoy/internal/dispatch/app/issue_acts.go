package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

func issueActs(core.Deps) Built {
	var server *core.Server
	composed := func() *core.Server { return server }
	return Built{
		Operations: slices.Concat(legion.IssueActs(composed), issues.IssueActs(composed)),
		Background: func(background *api.Background) { server = background.Server },
	}
}
