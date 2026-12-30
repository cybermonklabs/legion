package app

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Module is one line of the module list: a module of the server, and the function of its handler
// package that builds what the module serves, called once for each server.
//
// Build also runs with an empty core.Deps, for the route index and the published document, which
// need no database and no listener. So it reads no dependency: a handler, a hook or a loop it
// builds reads them when it runs.
type Module struct {
	Name  string
	Build func(core.Deps) Built
}

// Built is what a module built for one server. Rows are the routes of a module whose routes package
// api declares, and Operations a module's own, each bound to its handler. Frozen is the handler of
// each v1legacy row that the module handles, by the key that the row names. Background puts the
// module's loops in the background of the server it was built for, and is nil where it has none.
type Built struct {
	Rows       []core.Route
	Operations []routing.Binding
	Frozen     map[core.HandlerKey]http.HandlerFunc
	Background func(*api.Background)
}

var modules = []Module{
	{Name: core.ModuleAPI, Build: rowsOf(api.Bindings)},
	{Name: core.ModuleV1Legacy, Build: rowsOf(api.V1LegacyBindings)},
}

func rowsOf(bindings func(core.Deps) []core.Route) func(core.Deps) Built {
	return func(deps core.Deps) Built { return Built{Rows: bindings(deps)} }
}

// Modules is a copy of the module list, which a test composes with a module of its own added.
func Modules() []Module { return slices.Clone(modules) }
