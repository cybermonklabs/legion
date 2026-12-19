package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/scratchmodule"
)

// Module is one line of the module list: a module of the server, and the function of its handler
// package that gives the routes it serves on a server built with the given dependencies.
type Module struct {
	Name     string
	Bindings func(api.Deps) []api.Route
}

// modules is the server's one list of modules, one line each: api first while it holds rows,
// v1legacy second, then every other module in sorted order. A new module adds its line here, and a
// new route adds none.
var modules = []Module{
	{Name: "api", Bindings: api.Bindings},
	{Name: "v1legacy", Bindings: api.V1LegacyBindings},
	{Name: "scratch", Bindings: scratchmodule.Bindings},
}

// Modules is a copy of the module list, which a test composes with a module of its own added.
func Modules() []Module { return slices.Clone(modules) }
