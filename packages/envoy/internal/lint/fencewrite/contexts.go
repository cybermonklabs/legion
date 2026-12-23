package fencewrite

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

// derivations is how many origins deep the rule follows one context, through calls' returns,
// fields' writers and steps, before it takes the context as made from nothing.
const derivations = 12

// contexts holds each transaction of the shared pool a daemon route's walk reaches to a context
// that comes from the request (program.Origin says where each comes from). A context reaches a
// function through its parameters: a parameter is the request's where every reached call hands it
// one that is, through a function value handed down too (retryRecord's write).
type contexts struct {
	p     *program.Program
	guard *keyedwrite.Guard
	// reached is the reached functions, in the program's order; fields each function's writes of
	// a context to each field, by the field's key; values each function handed to each parameter
	// of a function type, by any call of the program.
	reached []*program.Func
	fields  map[string][]fieldWrite
	values  map[param][]*program.Func
	// notRequest is each context parameter of a reached function that some reached call hands a
	// context that is not the request's, with each such context by the declared function it was
	// made in; mark decides it.
	notRequest map[param]map[*program.Func]*root
}

// param is a function's parameter, by its index.
type param struct {
	fn    *program.Func
	index int
}

// fieldWrite is where the context a function writes to a field comes from.
type fieldWrite struct {
	fn      *program.Func
	origins []program.Origin
}

// root is where a context that is not the request's was made: what says so, and the declared
// function it was made in, which Allowed may name; nil for a literal of a package-level
// declaration.
type root struct {
	what string
	in   *program.Func
}

func newContexts(p *program.Program, guard *keyedwrite.Guard, reached []*program.Func) *contexts {
	c := &contexts{p: p, guard: guard, reached: reached, fields: map[string][]fieldWrite{}, values: map[param][]*program.Func{}, notRequest: map[param]map[*program.Func]*root{}}
	for _, fn := range p.Functions {
		for _, written := range fn.Function.ContextFields {
			key := fn.Package.Strings[written.Var]
			c.fields[key] = append(c.fields[key], fieldWrite{fn: fn, origins: written.Origins})
		}
		for _, site := range fn.Calls {
			var indices []int
			for _, argument := range site.Arguments {
				indices = append(indices, argument.Index)
			}
			for _, returning := range site.Call.Returning {
				indices = append(indices, returning.Arg)
			}
			for callee := range site.Runs() {
				for _, index := range indices {
					key := param{callee, index}
					for _, handed := range p.Argument(site, index) {
						if !slices.Contains(c.values[key], handed) {
							c.values[key] = append(c.values[key], handed)
						}
					}
				}
			}
		}
	}
	return c
}

// report reports each transaction of the shared pool that a reached function begins on a context
// that is not the request's, but where Allowed names the function that begins it or the one the
// context was made in.
func (c *contexts) report(pass *analysis.Pass) {
	c.mark()
	for _, fn := range c.reached {
		for _, begin := range fn.Function.Begins {
			made := c.origin(fn.Package, begin.Origins, nil, 0)
			if made == nil || c.guard.Allowed(fn) || c.guard.Allowed(made.in) {
				continue
			}
			why := "a transaction of the shared pool on a context that is not the request's (" + made.what + "), so it holds no fence step"
			program.Report(pass, fn.Package.Site(begin.At), refusal, fn.Name, why)
		}
	}
}

// mark finds the context parameters of the reached functions that are not the request's: each is
// the request's until a reached call hands it a context that is not, and then a call it hands its
// own to is read again, until no call finds another.
func (c *contexts) mark() {
	for changed := true; changed; {
		changed = false
		for _, fn := range c.reached {
			for _, site := range fn.Calls {
				for _, argument := range site.Call.Contexts {
					made := c.origin(fn.Package, argument.Origins, nil, 0)
					if made == nil {
						continue
					}
					for _, target := range c.targets(site) {
						key := param{target, argument.Index}
						if c.notRequest[key] == nil {
							c.notRequest[key] = map[*program.Func]*root{}
						}
						if c.notRequest[key][made.in] == nil {
							c.notRequest[key][made.in] = &root{c.place(fn.Package, site.Call.At, fn.Name+"'s call") + ", which hands it " + made.what, made.in}
							changed = true
						}
					}
				}
			}
		}
	}
}

// targets is each function site runs: what it names or the variable or field it runs through
// holds, and, for a call of a parameter of a function type, each function handed to that
// parameter.
func (c *contexts) targets(site *program.CallSite) []*program.Func {
	targets := slices.Collect(site.Runs())
	if through := site.Call.Through; through.Func > 0 {
		if owner := c.p.At(site.Func.Package, through.Func); owner != nil {
			targets = append(targets, c.values[param{owner, through.Index}]...)
		}
	}
	return targets
}

// origin is where a context made from origins, of pkg's summary, comes from: the first that is
// not the request's, nil where each is. env, where a function's returns are read for one call,
// holds what that call hands its context parameters.
func (c *contexts) origin(pkg *program.Package, origins []program.Origin, env map[param]*root, depth int) *root {
	for _, o := range origins {
		if made := c.one(pkg, o, env, depth); made != nil {
			return made
		}
	}
	return nil
}

func (c *contexts) one(pkg *program.Package, o program.Origin, env map[param]*root, depth int) *root {
	if depth > derivations {
		return c.at(pkg, o, "a derivation too deep to follow")
	}
	switch o.Kind {
	case program.FromRequest:
		return nil
	case program.FromNothing:
		return c.at(pkg, o, o.What)
	case program.FromParam:
		owner := c.p.At(pkg, o.Param.Func)
		if owner == nil {
			return c.at(pkg, o, "the parameter "+o.What+" of a function the summary does not keep")
		}
		key := param{owner, o.Param.Index}
		if made, bound := env[key]; bound {
			return made
		}
		if made := c.pick(c.notRequest[key]); made != nil {
			return &root{"the parameter " + o.What + ", which " + made.what, made.in}
		}
		return nil
	case program.FromField:
		reached := 0
		for _, written := range c.fields[pkg.Strings[o.Var]] {
			if !c.guard.Reaches(written.fn) {
				continue
			}
			reached++
			if made := c.origin(written.fn.Package, written.origins, nil, depth+1); made != nil {
				return &root{c.place(pkg, o.At, "the field "+o.What) + ", filled from " + made.what, made.in}
			}
		}
		if reached == 0 {
			return c.at(pkg, o, "the field "+o.What+", which no reached function fills")
		}
		return nil
	case program.FromCall:
		bodies := c.p.Resolve(pkg, o.Callee)
		if len(bodies) == 0 {
			if len(o.Args) > 0 {
				return c.origin(pkg, o.Args[0].Origins, env, depth+1)
			}
			return c.at(pkg, o, c.p.Callee(pkg, o.Callee)+"(), which takes no context")
		}
		for _, body := range bodies {
			if len(body.Function.ContextResults) == 0 {
				return c.at(pkg, o, body.Name+"(), whose context its returns do not show")
			}
			inner := map[param]*root{}
			for _, argument := range o.Args {
				inner[param{body, argument.Index}] = c.origin(pkg, argument.Origins, env, depth+1)
			}
			if made := c.origin(body.Package, body.Function.ContextResults, inner, depth+1); made != nil {
				return made
			}
		}
		return nil
	case program.FromStep:
		if c.origin(pkg, o.Of, env, depth+1) != nil {
			return c.at(pkg, o, "legion.WithTransactionStep with a step that is not the request's")
		}
		return nil
	}
	return c.at(pkg, o, fmt.Sprintf("an origin of kind %d the rule does not know", o.Kind))
}

// pick is the context, among made, that a parameter is judged by: one made in a function Allowed
// does not name, where there is one, so that an allowed context handed to the parameter hides no
// other; else the first, by the name of the function it was made in.
func (c *contexts) pick(made map[*program.Func]*root) *root {
	functions := make([]*program.Func, 0, len(made))
	for fn := range made {
		functions = append(functions, fn)
	}
	slices.SortFunc(functions, func(a, b *program.Func) int { return strings.Compare(nameOf(a), nameOf(b)) })
	var picked *root
	for _, fn := range functions {
		if !c.guard.Allowed(fn) {
			return made[fn]
		}
		if picked == nil {
			picked = made[fn]
		}
	}
	return picked
}

// nameOf is fn's name, empty for nil.
func nameOf(fn *program.Func) string {
	if fn == nil {
		return ""
	}
	return fn.Name
}

// at is a context made at o from no request, said as what.
func (c *contexts) at(pkg *program.Package, o program.Origin, what string) *root {
	return &root{c.place(pkg, o.At, what), c.p.At(pkg, o.In)}
}

// place is what, said of a place in pkg, with where it is.
func (c *contexts) place(pkg *program.Package, at program.Pos, what string) string {
	site := pkg.Site(at)
	return fmt.Sprintf("%s at %s:%d", what, site.Path, site.Line)
}
