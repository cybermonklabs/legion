package app

import (
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// Module is one line of the module list: a module of the server, and the function of its handler
// package that gives the routes it serves on a server built with the given dependencies.
type Module struct {
	Name     string
	Bindings func(core.Deps) []core.Route
}

var modules = []Module{
	{Name: "api", Bindings: api.Bindings},
	{Name: "v1legacy", Bindings: api.V1LegacyBindings},
}

// Modules is a copy of the module list, which a test composes with a module of its own added.
func Modules() []Module { return slices.Clone(modules) }
