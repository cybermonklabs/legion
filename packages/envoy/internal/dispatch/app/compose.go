package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/app/docbuild"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

// ComposedRoute is one route of the composed list, with the module of the line that composed it.
type ComposedRoute struct {
	Module string
	core.Route
}

// Key is the route as the server registers it: its method, a space and the pattern it is served
// at.
func (route ComposedRoute) Key() string { return route.Method() + " " + route.Pattern() }

// Composition is a module list built for one server: the routes that the modules serve, in the
// list's order, and the reasons that the server cannot serve them. Mount refuses to start while
// there is a reason.
type Composition struct {
	Routes []ComposedRoute
	Faults []string

	deps  core.Deps
	built []Built
	sets  []*routing.Set
}

// MountAPI composes the module list and mounts what it composed on mux: package api's table, whose
// route indexes and going catalogue read the composed routes, and whose rows that share a /api/v1
// route's core read that route's class through the composition, and each module's operations, on
// Huma. It refuses to mount routes the composition cannot serve (Build).
func MountAPI(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
	return MountModules(modules)(mux, lifetime, deps)
}

// MountModules is MountAPI over modules in place of the module list.
func MountModules(modules []Module) func(api.RouteMux, context.Context, core.Deps) api.Background {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		return Build(modules, deps).Mount(mux, lifetime)
	}
}

// Mount mounts the composed routes on mux and answers the server's background work, with each
// module's loops in it. It panics on a composition that has a fault, naming each, and on an
// operation that Huma cannot serve behind the server's layers (routing.Compose).
func (c Composition) Mount(mux api.RouteMux, lifetime context.Context) api.Background {
	return c.mount(mux, lifetime, api.Register)
}

func (c Composition) mount(mux api.RouteMux, lifetime context.Context, register func(api.RouteMux, context.Context, core.Deps) api.Background) api.Background {
	if len(c.Faults) > 0 {
		panic("app.MountAPI: the composed routes cannot be served: " + strings.Join(c.Faults, "; "))
	}
	deps := c.deps
	deps.Routes = routesOf(c.Routes)
	reads := make(map[string]routing.Read, len(c.Routes))
	for _, route := range c.Routes {
		reads[route.Key()] = route.Policy().Read
	}
	deps.Reads = func(name string) routing.Read { return reads[name] }
	deps.JoinOpenAPI = func(rendered []byte) ([]byte, error) {
		return docbuild.Join(api.OpenAPIFile{Version: 2, Path: api.OpenAPIV2DocumentPath, Bytes: rendered}, deps.Routes, c.sets)
	}
	background := register(mux, lifetime, deps)
	if set := deps.ProcessRoles; set == 0 || set.Has(roles.API) {
		var operations []routing.Binding
		for _, line := range c.built {
			operations = append(operations, line.Operations...)
		}
		if err := mountOperations(background, deps.TestHooks.On(), operations); err != nil {
			panic("app.MountAPI: an operation cannot be served: " + err.Error())
		}
	}
	for _, line := range c.built {
		if line.Background != nil {
			line.Background(&background)
		}
	}
	return background
}

// Build builds each module of modules once for a server with deps, and composes the routes they
// serve. Its faults are each reason the server could not serve them: a route two modules declare, a
// route a line serves that is another module's, a route with no handler, a frozen row whose handler
// key no module binds, a handler key that two modules bind or that no frozen row names, a route whose
// policy leaves its read class or its write scope undecided, a /api/v1 declaration whose approve or
// delegation policy names a /api/v2 route that no module serves, and an operation that a set of
// humadoc.Sets declares and no module binds.
func Build(modules []Module, deps core.Deps) Composition {
	return BuildSets(modules, humadoc.Sets(), deps)
}

// BuildSets is Build over sets in place of humadoc.Sets, for a test that serves a module of its own.
//
// It builds every module before it reads a route, since a frozen row of one module is handled by
// another, wherever the two stand in the list.
func BuildSets(modules []Module, sets []*routing.Set, deps core.Deps) Composition {
	composition := Composition{deps: deps, sets: sets}
	for _, module := range modules {
		composition.built = append(composition.built, module.Build(deps))
	}
	var faults []string
	frozen := map[core.HandlerKey]http.HandlerFunc{}
	boundBy := map[core.HandlerKey]string{}
	for index, line := range composition.built {
		for _, key := range slices.Sorted(maps.Keys(line.Frozen)) {
			if other, bound := boundBy[key]; bound {
				faults = append(faults, fmt.Sprintf("the handler key %s is bound by %s and by %s", key, other, modules[index].Name))
				continue
			}
			boundBy[key], frozen[key] = modules[index].Name, line.Frozen[key]
		}
	}
	composition.deps.BoundHandlers = frozen

	named := map[core.HandlerKey]bool{}
	composedBy := map[string]string{}
	compose := func(module string, route core.Route) {
		entry := ComposedRoute{Module: module, Route: route}
		key := entry.Key()
		if other, declared := composedBy[key]; declared {
			faults = append(faults, fmt.Sprintf("%s is declared by %s and by %s", key, other, module))
			return
		}
		composedBy[key] = module
		if owner := route.Module(); owner != module {
			faults = append(faults, fmt.Sprintf("%s: %s is a route of module %s", module, key, owner))
		}
		handled, handlerKey := route.Handled(), route.HandlerKey()
		if handlerKey != "" {
			named[handlerKey] = true
			handled = frozen[handlerKey] != nil
		}
		switch {
		case handlerKey != "" && boundBy[handlerKey] == "":
			faults = append(faults, fmt.Sprintf("%s: %s names the handler key %s, which no module binds", module, key, handlerKey))
		case !handled:
			faults = append(faults, fmt.Sprintf("%s: %s has no handler", module, key))
		}
		faults = append(faults, policyFaults(entry)...)
		composition.Routes = append(composition.Routes, entry)
	}
	for index, module := range modules {
		for _, route := range composition.built[index].Rows {
			compose(module.Name, route)
		}
		for _, binding := range composition.built[index].Operations {
			if binding.Facts().Policy.TestHook && !deps.TestHooks.On() {
				continue
			}
			for _, route := range api.OperationRoutes(binding) {
				compose(module.Name, route)
			}
		}
	}
	faults = append(faults, unboundFaults(sets, composition.built)...)
	for _, key := range slices.Sorted(maps.Keys(boundBy)) {
		if !named[key] {
			faults = append(faults, fmt.Sprintf("%s binds the handler key %s, which no frozen row names", boundBy[key], key))
		}
	}
	stamped := routesOf(composition.Routes)
	composition.Faults = append(faults, api.StampRoutes(stamped)...)
	for index, route := range stamped {
		composition.Routes[index].Route = route
	}
	return composition
}

func policyFaults(route ComposedRoute) []string {
	policy := route.Policy()
	switch {
	case route.Method() == http.MethodGet && (policy.Read == routing.Read{}):
		return []string{fmt.Sprintf("%s: %s is a GET with no read class", route.Module, route.Key())}
	case route.Method() != http.MethodGet && policy.Scope == "":
		return []string{fmt.Sprintf("%s: %s is a write with no write scope", route.Module, route.Key())}
	}
	return nil
}

func routesOf(composed []ComposedRoute) []core.Route {
	routes := make([]core.Route, len(composed))
	for index, route := range composed {
		routes[index] = route.Route
	}
	return routes
}

// WriteRouteIndex writes the body the index of one version of the API answers on a server without
// test hooks, read from the composed routes alone: no database, no listener. Version 1 is GET
// /api/v1's, version 2 GET /api/v2's, and any other is refused. `envoy-dispatch routes` prints
// it, and the docs site's API reference is generated from that output.
func WriteRouteIndex(w io.Writer, version int) error {
	composition := Build(modules, core.Deps{})
	if len(composition.Faults) > 0 {
		return errors.New("the composed routes cannot be served: " + strings.Join(composition.Faults, "; "))
	}
	return api.WriteRouteIndexOf(w, version, routesOf(composition.Routes))
}
