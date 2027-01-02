package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/checks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func resultSupersessions(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: checks.SupersessionOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
