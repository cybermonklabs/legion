package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
)

func documents(core.Deps) Built {
	var server *core.Server
	return Built{
		Operations: apidocuments.Operations(func() *core.Server { return server }),
		Background: func(background *api.Background) { server = background.Server },
	}
}
