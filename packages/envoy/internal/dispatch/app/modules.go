package app

import (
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
	{Name: "priorities", Build: priorities},
}

func rowsOf(bindings func(core.Deps) []core.Route) func(core.Deps) Built {
	return func(deps core.Deps) Built { return Built{Rows: bindings(deps)} }
}
