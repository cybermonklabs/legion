package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func people(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: access.PeopleOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
