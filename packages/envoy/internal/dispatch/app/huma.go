package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { humaconfig.SetErrors(routing.ErrorOf) }

func mountOperations(background api.Background, testHooks bool, operations []routing.Binding) error {
	return humaserve.Mount(background.Mux, api.SchemaNames(), routing.Layer{
		Chain: background.Chain, Request: background.Request, Needs: api.OperationNeeds, TestHooks: testHooks,
	}, operations)
}
