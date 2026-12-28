package app

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Module is one line of the module list: a module of the server, and the function of its handler
// package that builds what the module serves, called once for each server.
//
// Build also runs with an empty api.Deps, for the route index and the published document, which
// need no database and no listener. So it reads no dependency: a handler, a hook or a loop it
// builds reads them when it runs.
type Module struct {
	Name  string
	Build func(api.Deps) Built
}

// Built is what a module built for one server.
type Built struct {
	// Rows are the routes of a module whose routes package api declares.
	Rows []api.Route
	// Operations are the module's operations, each bound to its handler.
	Operations []routing.Binding
	// Frozen is the handler of each v1legacy row the module handles, by the key the row names.
	Frozen map[api.HandlerKey]http.HandlerFunc
	// Background puts the module's loops in the background of the server it was built for; nil is
	// a module with none.
	Background func(*api.Background)
}

var modules = []Module{
	{Name: "api", Build: rowsOf(api.Bindings)},
	{Name: "v1legacy", Build: rowsOf(api.V1LegacyBindings)},
	GitHub(nil),
}

func rowsOf(bindings func(api.Deps) []api.Route) func(api.Deps) Built {
	return func(deps api.Deps) Built { return Built{Rows: bindings(deps)} }
}

// Modules is a copy of the module list, which a test composes with a module of its own added.
func Modules() []Module { return slices.Clone(modules) }
