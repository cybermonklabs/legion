package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func sessionMoves(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: access.SessionMoveOperations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
