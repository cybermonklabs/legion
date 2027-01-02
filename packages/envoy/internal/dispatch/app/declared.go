package app

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
)

// DeclaredRoutes is api.DeclaredRoutes over the module list, with the test hooks of a build that has
// them.
func DeclaredRoutes() []api.MountedRoute { return api.DeclaredRoutes(composed(api.EveryRouteDeps())) }

// DryRunRoutes is api.DryRunRoutes over the module list, with the test hooks of a build that has them.
func DryRunRoutes() []api.MountedRoute { return api.DryRunRoutes(composed(api.EveryRouteDeps())) }

// RouteDeclarations is api.RouteDeclarations over the module list.
func RouteDeclarations() []requestkit.RouteDeclaration {
	return api.RouteDeclarations(composed(core.Deps{}))
}

// V2RowRefusals is api.V2RowRefusals over the module list.
func V2RowRefusals() []apicode.Refusal { return api.V2RowRefusals(composed(core.Deps{})) }

func composed(deps core.Deps) []core.Route { return routesOf(Build(modules, deps).Routes) }
