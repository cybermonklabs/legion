package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
)

func meModule(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: access.MeOperations(func() *core.Server { return server }, github.AccountOf),
		Background: func(background *api.Background) { server = background.Server },
	}
}
