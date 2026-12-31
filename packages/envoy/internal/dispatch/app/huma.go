package app

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app/humaconfig"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { humaconfig.SetErrors(routing.ErrorOf) }

// registeringMux is a mux that Huma only registers on. Huma's adapter asks its mux to serve a request
// too, but only where the adapter is served in the mux's place, and the server serves its own mux: so
// the handler here is nil.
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
