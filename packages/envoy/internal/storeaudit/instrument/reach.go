package instrument

import (
	"fmt"
	"go/ast"
	"go/types"

	register "github.com/sjawhar/envoy/internal/storesites"
)

// reachable holds the callables that a function value or an interface can lead a call to, once
// they can lead to a request. It over-approximates: an application mapped for no reason costs a
// map row, and one left out costs a refused request.
type reachable struct {
	types   map[string]bool
	shapes  map[string]bool
	generic map[string]bool
	methods map[string]bool
}

func newReachable() *reachable {
	return &reachable{types: map[string]bool{}, shapes: map[string]bool{}, generic: map[string]bool{}, methods: map[string]bool{}}
}

func shape(signature *types.Signature) string {
	return fmt.Sprintf("%d/%d/%t", signature.Params().Len(), signature.Results().Len(), signature.Variadic())
}

func (r *reachable) hold(signature *types.Signature) {
	key := shape(signature)
	r.shapes[key] = true
	if text := signatureText(signature); text != "" {
		r.types[text] = true
	} else {
		r.generic[key] = true
	}
}

func (r *reachable) called(signature *types.Signature) bool {
	key := shape(signature)
	if text := signatureText(signature); text != "" {
		return r.types[text] || r.generic[key]
	}
	return r.shapes[key]
}

func methodKey(fn *types.Func) string { return fn.Name() + "/" + shape(fn.Signature()) }

// reach marks each callable whose execution can lead through module code to a store request, a raw
// observation or a native publication, or that creates a callable value that can. A call of
// another library ends the walk: a callback that the library runs has its creation instead.
func (c *census) reach() {
	taken := map[*types.Func][]*types.Signature{}
	for _, own := range c.callables {
		for _, value := range own.values {
			taken[value.fn] = append(taken[value.fn], value.signature)
			if value.boundary() {
				own.reaches = true
				c.reachable.hold(value.signature)
			}
		}
		for _, app := range own.calls {
			own.reaches = own.reaches || c.boundary(app)
		}
	}
	held := map[*callable]bool{}
	for changed := true; changed; {
		changed = false
		for _, own := range c.callables {
			if held[own] || !own.reaches && !c.leadsOn(own) {
				continue
			}
			own.reaches, held[own], changed = true, true, true
			switch {
			case own.fn != nil:
				c.reachable.methods[methodKey(own.fn)] = true
				for _, signature := range taken[own.fn] {
					c.reachable.hold(signature)
				}
			case own.outer != nil && !own.immediate:
				c.reachable.hold(own.signature)
			}
		}
	}
}

func (c *census) leadsOn(own *callable) bool {
	for _, nested := range own.nested {
		if nested.reaches {
			return true
		}
	}
	for _, value := range own.values {
		if target := c.byFunc[value.fn]; target != nil && target.reaches {
			return true
		}
	}
	for _, app := range own.calls {
		if c.leads(app) {
			return true
		}
	}
	return false
}

// boundary says app itself is a store request, a raw observation or a native publication.
func (c *census) boundary(app *application) bool {
	return app.native || app.publication != nil || app.call != nil && c.recorderCall(app.in.pkg.info, app.call, "Raw")
}

func (v *value) boundary() bool { return v.native || v.publication != nil || v.indexed }

func (c *census) leads(app *application) bool {
	switch {
	case app.skipped:
		return false
	case c.boundary(app):
		return true
	case app.body != nil:
		return app.body.reaches || c.reachable.called(app.signature)
	case app.literal != nil:
		return app.literal.reaches
	case app.target == nil:
		return c.reachable.called(app.signature)
	case abstract(app.target):
		return c.names[app.target.Name()] || c.reachable.methods[methodKey(app.target)]
	}
	target := c.byFunc[app.target]
	return target != nil && target.reaches
}

// mark settles which applications the map holds and which callables need an activation or their
// creation recorded.
func (c *census) mark() {
	adopting := map[types.Object]*callable{}
	for _, own := range c.callables {
		if own.adopts != nil {
			adopting[own.adopts] = own
		}
	}
	for _, own := range c.callables {
		for _, app := range own.calls {
			app.mapped = c.leads(app)
			if app.assigned != nil && c.recorderCall(own.pkg.info, app.call, "Spawn") {
				if literal := adopting[app.assigned]; literal != nil && literal.reaches {
					app.kind, app.literal, app.mapped = register.ApplicationGo, literal, true
				}
			}
			if c.boundary(app) || app.target != nil && abstract(app.target) && (c.entries[app.source.Origin] || c.sites[app.source.Origin]) {
				own.owner().enters = true
			}
			if app.call != nil && c.recorderCall(own.pkg.info, app.call, "Raw") {
				own.owner().raw = true
			}
		}
		for _, value := range own.values {
			value.creates = c.entries[value.source.Origin]
		}
		if own.literal != nil && !own.immediate && own.reaches {
			own.creates = c.holdsEntry(own.literal)
		}
	}
}

// holdsEntry says a helper's request expression is inside literal, nested literals included: the
// helper relation then outlives the helper's activation, and only the creation still names it.
func (c *census) holdsEntry(literal *ast.FuncLit) bool {
	start, end := c.origin(literal.Pos()), c.origin(literal.End())
	for origin := range c.entries {
		if origin.Path == start.Path && after(origin, start) && after(end, origin) {
			return true
		}
	}
	return false
}

func after(a, b register.Origin) bool {
	return a.Line > b.Line || a.Line == b.Line && a.Column > b.Column
}
