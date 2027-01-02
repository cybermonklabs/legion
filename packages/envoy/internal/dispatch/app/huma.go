package app

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { humaconfig.SetErrors(routing.ErrorOf) }

type registeringMux struct {
	api.RouteMux
	http.Handler
}

func mountOperations(background api.Background, testHooks bool, operations []routing.Binding) error {
	return routing.Compose(
		humaconfig.API(registeringMux{RouteMux: background.Mux}, humaconfig.New(routing.NewRegistry(api.SchemaNames()))),
		routing.Layer{Chain: background.Chain, Request: background.Request, Needs: api.OperationNeeds, TestHooks: testHooks},
		operations,
	)
}
