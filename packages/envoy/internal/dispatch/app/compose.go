package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/app/docbuild"
	"github.com/sjawhar/envoy/internal/dispatch/app/humadoc"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// ComposedRoute is one route of the composed list, with the module of the line that composed it.
type ComposedRoute struct {
	Module string
	core.Route
}

// Key is the route as the server registers it: its method, a space and the pattern it is served
// at.
func (route ComposedRoute) Key() string { return route.Method() + " " + route.Pattern() }

// Answering is the routes that answer the requests to route by rules of their own: route itself, or
// the entries of its cases.
func (route ComposedRoute) Answering() []ComposedRoute {
	if !route.Route.Route.HasCases() {
		return []ComposedRoute{route}
	}
	answering := make([]ComposedRoute, len(route.Route.Route.Entries))
	for index, entry := range route.Route.Route.Entries {
		answering[index] = route
		answering[index].Route.Route = entry.Route
	}
	return answering
}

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
// Huma. It refuses to mount routes the composition cannot serve (Build), and an operation that the API
// documents would leave out (Undocumented).
func MountAPI(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
	return ofServer(deps).Mount(mux, lifetime)
}

// ofServer is the module list built for deps, as a server serves it and as the commands that need none print
// it: an operation that the API documents would leave out is a fault of it.
func ofServer(deps core.Deps) Composition {
	composition := Build(modules, deps)
	composition.Faults = append(composition.Faults, composition.Undocumented()...)
	return composition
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
	deps := c.serverDeps()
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

func (c Composition) serverDeps() core.Deps {
	deps := c.deps
	deps.Routes = routesOf(c.Routes)
	reads := make(map[string]routing.Read, len(c.Routes))
	for _, route := range c.Routes {
		for _, answering := range route.Answering() {
			reads[answering.Key()] = answering.Policy().Read
		}
	}
	deps.Reads = func(name string) routing.Read { return reads[name] }
	deps.JoinOpenAPI = func(root string, rendered []byte) ([]byte, error) {
		file := api.OpenAPIFile{Version: 2, Path: api.OpenAPIV2DocumentPath, Bytes: rendered}
		if root == core.InternalPrefix {
			file = api.OpenAPIFile{Path: api.OpenAPIInternalDocumentPath, Bytes: rendered}
		}
		return docbuild.Join(file, deps.Routes, c.sets)
	}
	return deps
}

// Build builds each module of modules once for a server with deps, and composes the routes they
// serve. Its faults are each reason the server could not serve them: a route two modules declare, a
// route a line serves that is another module's, a route with no handler, a route whose policy
// leaves its read class or its write scope undecided, a /api/v1 declaration whose approve or
// delegation policy names a /api/v2 route that no module serves, an operation that a set of
// humadoc.Sets declares and no module binds, an operation whose address under /api/internal it cannot
// serve, one with an {id} in its path whose policy does not say what it names, a served address of a
// line that no operation of it has, a route that shares the Idempotency-Keys of an address whose keys
// it cannot hold, and a tool of the going catalogue that calls an address which no module serves. Of a
// route with cases it judges the entries.
func Build(modules []Module, deps core.Deps) Composition {
	composition := BuildSets(modules, humadoc.Sets(), deps)
	served := make([]core.ApiRoute, len(composition.Routes))
	for index, route := range composition.Routes {
		served[index] = route.Route.Route
	}
	composition.Faults = append(composition.Faults, going.UnservedTools(served, goingtools.WritesV2())...)
	return composition
}

// BuildSets is Build over sets in place of humadoc.Sets, for a test that serves a module of its own. Its
// modules can be that one alone, so it asks for no tool's address.
func BuildSets(modules []Module, sets []*routing.Set, deps core.Deps) Composition {
	composition := Composition{deps: deps, sets: sets}
	var faults []string
	for _, module := range modules {
		built, unserved := module.build(deps)
		composition.built = append(composition.built, built)
		faults = append(faults, unserved...)
	}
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
		for index, answering := range entry.Answering() {
			what := key
			if route.Route.HasCases() {
				what = fmt.Sprintf("the case %s of %s", route.Route.Entries[index].Name, key)
			}
			if !answering.Handled() {
				faults = append(faults, fmt.Sprintf("%s: %s has no handler", module, what))
			}
			faults = append(faults, policyFaults(answering, what)...)
		}
		composition.Routes = append(composition.Routes, entry)
	}
	for index, module := range modules {
		for _, route := range composition.built[index].Rows {
			compose(module.Name, route)
		}
		for _, binding := range composition.built[index].Operations {
			facts := binding.Facts()
			faults = append(faults, internalFaults(module.Name, facts)...)
			if facts.Policy.TestHook && !deps.TestHooks.On() {
				continue
			}
			for _, route := range api.OperationRoutes(binding) {
				compose(module.Name, route)
			}
		}
	}
	faults = append(faults, unboundFaults(sets, composition.built)...)
	faults = append(faults, sharedKeyFaults(composition.Routes)...)
	stamped := routesOf(composition.Routes)
	composition.Faults = append(faults, api.StampRoutes(stamped)...)
	for index, route := range stamped {
		composition.Routes[index].Route = route
	}
	return composition
}

func internalFaults(module string, facts routing.OperationFacts) []string {
	named := fmt.Sprintf("%s: %s %s", module, facts.Huma.Method, facts.Huma.Path)
	switch alone := facts.Policy.Versions == routing.OnlyInternal; {
	case !alone && len(facts.Policy.Programs) > 0:
		return []string{named + " names programs that an address under " + core.InternalPrefix + " is for, and is served at a public one"}
	case alone && facts.Policy.TestHook:
		return []string{named + " is served under " + core.InternalPrefix + " alone, and a test hook stands under /api/v2/_test"}
	}
	return nil
}

func sharedKeyFaults(composed []ComposedRoute) []string {
	holders := map[string]core.ApiRoute{}
	for _, route := range composed {
		served := route.Route.Route
		if served.Version == core.ApiV2 && !served.AtInternal() && !served.HasCases() && served.SharedKeysOf == "" && usecases.KeyedMethod(served) {
			holders[route.Key()] = served
		}
	}
	var faults []string
	for _, route := range composed {
		sharing := route.Route.Route
		shared := sharing.SharedKeysOf
		if shared == "" {
			continue
		}
		holder, served := holders[shared]
		fault := ""
		switch held, want := routing.PatternWildcards(route.Pattern()), routing.PatternWildcards(shared); {
		case sharing.Versions != routing.OnlyV2 && sharing.Versions != routing.OnlyInternal:
			fault = ", and /api/v1 serves it too, where its keys are its own"
		case !usecases.KeyedMethod(sharing):
			fault = ", and takes no Idempotency-Key itself"
		case !served && !endedWrite(shared):
			fault = ", which is no write of /api/v2 that holds keys of its own or has ended"
		case !slices.Equal(held, want):
			fault = fmt.Sprintf(", and holds the path values %v where that address holds %v", held, want)
		case sharing.SessionOwnsKey != (holder.SessionOwnsKey || routes.EndedSessionKeys[shared]):
			fault = ", and only one of the two gives a session its own keys (SessionOwnsKey)"
		case served && judgesKeptAnswer(holder) != judgesKeptAnswer(sharing):
			fault = ", and only one of the two judges who still gets a kept answer (AuthorizeStoredSuccess)"
		}
		if fault != "" {
			faults = append(faults, fmt.Sprintf("%s: %s shares the Idempotency-Keys of %s%s", route.Module, route.Key(), shared, fault))
		}
	}
	return faults
}

func judgesKeptAnswer(route core.ApiRoute) bool {
	return route.AuthorizeStoredSuccess != nil || route.Hooks.AuthorizeStoredSuccess != nil
}

func endedWrite(address string) bool {
	_, ended := routes.EndedV2Routes[address]
	return ended && !strings.HasPrefix(address, http.MethodGet+" ")
}

func policyFaults(route ComposedRoute, what string) []string {
	policy := route.Policy()
	switch {
	case route.Method() == http.MethodGet && (policy.Read == routing.Read{}):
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
	composition := ofServer(core.Deps{})
	if len(composition.Faults) > 0 {
		return errors.New("the composed routes cannot be served: " + strings.Join(composition.Faults, "; "))
	}
	return api.WriteRouteIndexOf(w, version, routesOf(composition.Routes))
}
