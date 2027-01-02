package app

import (
	"errors"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/app/docbuild"
)

// RenderOpenAPI renders the OpenAPI documents of a server of the module list (docbuild.Render).
func RenderOpenAPI() ([]api.OpenAPIFile, error) {
	return Build(modules, api.EveryRouteDeps()).RenderOpenAPI()
}

// RenderOpenAPI is the package's RenderOpenAPI over the operations of c.
func (c Composition) RenderOpenAPI() ([]api.OpenAPIFile, error) {
	if len(c.Faults) > 0 {
		return nil, errors.New("the composed routes cannot be served: " + strings.Join(c.Faults, "; "))
	}
	return docbuild.Render(routesOf(c.Routes), c.sets)
}
