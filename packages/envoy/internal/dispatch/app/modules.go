package app

import (
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Module is one line of the module list: a module of the server, and the function of its handler
// package that builds what the module serves, called once for each server.
//
// Build also runs with an empty core.Deps, for the route index and the published document, which
// need no database and no listener. So it reads no dependency: a handler, a hook or a loop it
// builds reads them when it runs.
//
// Served names each operation of the module whose address the server served before the module took it
// over, by its method and its path, as "GET /agents" or, under /api/internal alone,
// "GET /api/internal/agents". The server's decoder goes on reading the requests of these, so no answer
// changes, and Huma reads those of every other operation. An address leaves the list once nobody can
// tell the two readers apart; until then Huma refuses no request there.
type Module struct {
	Name  string
	Build func(core.Deps) Built
	// An entry that is the address at /api/v1, as "GET /api/v1/agents", keeps the decoder there alone, and
	// Huma reads the requests of its operation at /api/v2.
	Served []string
}

func (module Module) build(deps core.Deps) (built Built, faults []string) {
	built = module.Build(deps)
	operations := make([]routing.Binding, len(built.Operations))
	unnamed := slices.Clone(module.Served)
	for index, binding := range built.Operations {
		operations[index] = binding
		facts := binding.Facts()
		if at := slices.Index(unnamed, facts.Ref.Method+" "+facts.Ref.Path); at >= 0 {
			operations[index] = binding.AtServedAddress()
			unnamed = slices.Delete(unnamed, at, at+1)
		} else if first, served := facts.Registration(1); served {
			if at := slices.Index(unnamed, first.Method+" "+first.Path); at >= 0 {
				operations[index] = binding.HumaReadsV2()
				unnamed = slices.Delete(unnamed, at, at+1)
			}
		}
	}
	built.Operations = operations
	for _, name := range unnamed {
		faults = append(faults, fmt.Sprintf("%s: its line says that %s was served before, and it binds no such operation", module.Name, name))
	}
	return built, faults
}

// Built is what a module built for one server. Rows are the routes of a module whose routes package
// api declares, and Operations a module's own, each bound to its handler. Background
// gets the background of the server that the module was built for, before it serves: a module puts its
// loops there, and takes from it the server that its operations run on. It is nil where a module needs
// neither.
type Built struct {
	Rows       []core.Route
	Operations []routing.Binding
	Background func(*api.Background)
}

var modules = []Module{
	{Name: core.ModuleAPI, Build: rowsOf(api.Bindings)},
	{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},
	{Name: "credential-requests", Build: operationsOf(access.CredentialRequestOperations)},
	{Name: "priorities", Build: operationsOf(issues.PriorityOperations), Served: []string{
		"GET /priorities", "POST /priorities", "PATCH /priorities/{id}", "DELETE /priorities/{id}",
	}},
	{Name: "searches", Build: operationsOf(search.SearchOperations)},
	{Name: "deployment", Build: operationsOf(platform.DeploymentOperations), Served: []string{"POST /api/internal/rum/forward"}},
}

func rowsOf(bindings func(core.Deps) []core.Route) func(core.Deps) Built {
	return func(deps core.Deps) Built { return Built{Rows: bindings(deps)} }
}

func operationsOf(bindings func(server func() *core.Server) []routing.Binding) func(core.Deps) Built {
	return func(core.Deps) Built {
		var server *core.Server
		return Built{
			Operations: bindings(func() *core.Server { return server }),
			Background: func(background *api.Background) { server = background.Server },
		}
	}
}
