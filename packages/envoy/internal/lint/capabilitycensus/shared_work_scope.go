package capabilitycensus

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

func (c *checker) scopedSharedWork(table Census, own []sharedFact) []finding {
	all := slices.Clone(own)
	for _, each := range c.pass.AllPackageFacts() {
		if held, ok := each.Fact.(*sharedWorkFact); ok && each.Package != c.pass.Pkg {
			all = append(all, held.Faults...)
		}
	}
	scope := c.installedScope()
	var faults []finding
	faulted := map[string]bool{}
	for _, each := range all {
		if !scope[each.Path+"."+each.Name] {
			continue
		}
		if entry, ok := table.UnsharedWork[each.Function]; ok && table.means(each.Function, each.Path) {
			faulted[each.Function] = true
			if entry.Code == each.Code {
				continue
			}
			faults = append(faults, finding{site: each.Declared, check: checkStop, subject: each.Function, message: "its entry of Census.UnsharedWork " +
				"pins its code as " + entry.Code + ", and that code now hashes to " + each.Code + ": read again where the work it starts or hands " +
				"on can reach, and pin its hash where the entry's reason holds for it, or take the entry off"})
		}
		faults = append(faults, finding{site: each.Site, check: checkStop, subject: each.Subject, message: each.Message})
	}
	for _, name := range slices.Sorted(maps.Keys(table.UnsharedWork)) {
		if !faulted[name] {
			faults = append(faults, finding{check: checkStop, subject: name, message: "Census.UnsharedWork names it, and no fault of it is on " +
				"the walk of a route that installs a request's steps: take the entry off"})
		}
	}
	return faults
}

func (c *checker) installedScope() map[string]bool {
	installers := map[*node]bool{}
	var steps []*node
	for key, stores := range c.readParamStores() {
		if !slices.ContainsFunc(stores, c.scopedContextKey) {
			continue
		}
		for _, each := range c.callersOf(key.fn) {
			installers[each.fn] = true
			steps = append(steps, c.funcsOf(each.fn, c.paramArgument(each.fn, each.call, key.fn, key.param, key.param), false, true, map[any]bool{}).fns...)
		}
	}
	if len(installers) == 0 {
		return nil
	}
	installs := c.reachingAny(installers)
	layers := c.apiNode(routeLayersName)
	admitting := c.admittingRoutes()
	handlers := map[*routes.Declaration]*node{}
	for _, declared := range c.read.Declared {
		if declared.Handler != nil {
			handlers[declared.Declaration] = c.nodeOf(declared.Handler)
		}
	}
	var roots []*node
	for _, route := range c.read.Table.Routes() {
		handler := handlers[route.Declaration]
		if handler != nil && (installs[handler] || admitting[route.Name()] && layers != nil && installs[layers]) {
			roots = append(roots, handler)
		}
	}
	if len(roots) == 0 {
		return nil
	}
	if layers != nil {
		roots = append(roots, layers)
	}
	scope := map[string]bool{}
	for n := range c.reach(append(roots, steps...), installView, func(edgeTo) bool { return true }, installerWalk) {
		scope[c.declaredKey(n)] = true
	}
	return scope
}

func (c *checker) declaredKey(n *node) string {
	if declaring := c.declaringOf(n); len(declaring) > 0 {
		n = declaring[len(declaring)-1]
	}
	switch {
	case n.api && n.object != nil:
		return c.pass.Pkg.Path() + "." + strings.TrimPrefix(n.name, c.pass.Pkg.Name()+".")
	case n.fn != nil:
		return n.fn.Package.Path + "." + n.fn.Function.Name
	}
	return n.name
}

func (c *checker) reachingAny(installers map[*node]bool) map[*node]bool {
	reaching := map[*node]bool{}
	var queue []*node
	for n := range installers {
		queue = append(queue, n)
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n == nil || reaching[n] {
			continue
		}
		reaching[n] = true
		c.meet(n, callerWalk)
		for _, each := range c.callersVia(n) {
			if each.call != nil && each.call.goes {
				continue
			}
			queue = append(queue, each.fn)
		}
		queue = append(queue, c.declaringOf(n)...)
	}
	return reaching
}
