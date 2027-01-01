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
)

// ComposedRoute is one route of the composed list, with the module of the line that composed it.
type ComposedRoute struct {
	Module string
	core.Route
}

// Key is the route as the server registers it: its method, a space and the pattern it is served
// at.
func (route ComposedRoute) Key() string { return route.Method() + " " + route.Pattern() }

var boundHandlers = map[core.HandlerKey]http.HandlerFunc{}

// MountAPI composes the module list and mounts what it composed on mux: package api's table, whose
// route indexes and going catalogue read the composed routes, and whose rows that share a /api/v1
// route's core read that route's class through the composition. It refuses to mount routes the
// composition cannot serve (Compose).
func MountAPI(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
	return MountModules(modules)(mux, lifetime, deps)
}

// MountModules is MountAPI over modules in place of the module list.
func MountModules(modules []Module) func(api.RouteMux, context.Context, core.Deps) api.Background {
	return func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		return api.Register(mux, lifetime, composedDeps(modules, deps))
	}
}

func composedDeps(modules []Module, deps core.Deps) core.Deps {
	deps.BoundHandlers = boundHandlers
	composed, faults := Compose(modules, deps)
	if len(faults) > 0 {
		panic("app.MountAPI: the composed routes cannot be served: " + strings.Join(faults, "; "))
	}
	deps.Routes = routesOf(composed)
	reads := make(map[string]core.Read, len(composed))
	for _, route := range composed {
		reads[route.Key()] = route.Policy().Read
	}
	deps.Reads = func(name string) core.Read { return reads[name] }
	return deps
}

// Compose is the routes each module of modules serves on a server built with deps and the
// handlers the modules bind (boundHandlers), in the list's order, and every fault that stops the
// server from serving them: a route two modules declare, a route a line serves that is another
// module's, a route with no handler, a v1legacy declaration whose handler key no module binds, and
// a route whose policy leaves its read class or its write scope undecided. Of a route with cases it
// judges the entries.
func Compose(modules []Module, deps core.Deps) ([]ComposedRoute, []string) {
	deps.BoundHandlers = boundHandlers
	var composed []ComposedRoute
	var faults []string
	declaredBy := map[string]string{}
	for _, module := range modules {
		for _, route := range module.Bindings(deps) {
			entry := ComposedRoute{Module: module.Name, Route: route}
			key := entry.Key()
			if other, declared := declaredBy[key]; declared {
				faults = append(faults, fmt.Sprintf("%s is declared by %s and by %s", key, other, module.Name))
				continue
			}
			declaredBy[key] = module.Name
			if owner := route.Module(); owner != module.Name {
				faults = append(faults, fmt.Sprintf("%s: %s is a route of module %s", module.Name, key, owner))
			}
			if handlerKey := route.HandlerKey(); handlerKey != "" && deps.BoundHandlers[handlerKey] == nil {
				faults = append(faults, fmt.Sprintf("%s: %s names the handler key %s, which no module binds", module.Name, key, handlerKey))
			} else if !route.Handled() && !route.Route.HasCases() {
				faults = append(faults, fmt.Sprintf("%s: %s has no handler", module.Name, key))
			}
			if route.Route.HasCases() {
				faults = append(faults, caseFaults(entry)...)
			} else {
				faults = append(faults, policyFaults(entry, key)...)
			}
			composed = append(composed, entry)
		}
	}
	return composed, faults
}

// caseFaults are the faults of the entries that answer a route with cases, which states no handler,
// read class or write scope of its own.
func caseFaults(route ComposedRoute) []string {
	var faults []string
	for _, cases := range []core.Cases{route.Route.Route.Cases, route.Route.Route.DryRun} {
		for _, name := range slices.Sorted(maps.Keys(cases)) {
			entry := ComposedRoute{Module: route.Module, Route: route.Route}
			entry.Route.Route.RouteRow = cases[name].Entry
			what := fmt.Sprintf("the case %s of %s", name, route.Key())
			if !entry.Handled() {
				faults = append(faults, fmt.Sprintf("%s: %s has no handler", route.Module, what))
			}
			faults = append(faults, policyFaults(entry, what)...)
		}
	}
	return faults
}

func policyFaults(route ComposedRoute, what string) []string {
	policy := route.Policy()
	switch {
	case route.Method() == http.MethodGet && (policy.Read == core.Read{}):
		return []string{fmt.Sprintf("%s: %s is a GET with no read class", route.Module, what)}
	case route.Method() != http.MethodGet && policy.Scope == "":
		return []string{fmt.Sprintf("%s: %s is a write with no write scope", route.Module, what)}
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
	composed, faults := Compose(modules, core.Deps{})
	if len(faults) > 0 {
		return errors.New("the composed routes cannot be served: " + strings.Join(faults, "; "))
	}
	return api.WriteRouteIndexOf(w, version, routesOf(composed))
}
