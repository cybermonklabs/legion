package fencewrite

import (
	"fmt"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/keyedwrite"
)

const derivations = 12

type contexts struct {
	p          *program.Program
	guard      *keyedwrite.Guard
	reached    []*program.Func
	fields     map[string][]fieldWrite
	values     map[param][]*program.Func
	notRequest map[param]map[*program.Func]*root
}

type param struct {
	fn    *program.Func
	index int
}

type fieldWrite struct {
	fn      *program.Func
	origins []program.Origin
}

type root struct {
	what string
	in   *program.Func
}

type originEvaluation struct {
	*contexts
	memo map[fieldDepth]fieldResult
}

type fieldDepth struct {
	key   string
	depth int
}

type fieldResult struct {
	reached bool
	picked  *root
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
				first := site.Receivers(callee)
				last := first
				if first < 0 {
					first, last = 0, 1
				}
				for _, index := range indices {
					handed := p.Argument(site, index)
					for offset := first; offset <= last; offset++ {
						formal := index - offset
						if formal < 0 {
							continue
						}
						key := param{callee, formal}
						for _, target := range handed {
							if !slices.Contains(c.values[key], target) {
								c.values[key] = append(c.values[key], target)
							}
						}
					}
				}
			}
		}
	}
	return c
}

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

func (c *contexts) mark() {
	record := func(target *program.Func, index int, what string, in *program.Func) bool {
		key := param{target, index}
		if c.notRequest[key] == nil {
			c.notRequest[key] = map[*program.Func]*root{}
		}
		if c.notRequest[key][in] != nil {
			return false
		}
		c.notRequest[key][in] = &root{what, in}
		return true
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range c.reached {
			for _, site := range fn.Calls {
				for _, target := range c.targets(site) {
					if site.Call.Parameters < 0 {
						for _, index := range target.Function.ContextParameters {
							if record(target, index, c.place(fn.Package, site.Call.At, fn.Name+"'s call whose context binding the summary cannot read"), fn.Declared()) {
								changed = true
							}
						}
					}
					first := site.Receivers(target)
					last := first
					if first < 0 {
						first, last = 0, 1
					}
					for _, argument := range site.Call.Contexts {
						made := c.origin(fn.Package, argument.Origins, nil, 0)
						if made == nil {
							continue
						}
						for offset := first; offset <= last; offset++ {
							formal := argument.Index - offset
							if formal < 0 {
								continue
							}
							if record(target, formal, c.place(fn.Package, site.Call.At, fn.Name+"'s call")+", which hands it "+made.what, made.in) {
								changed = true
							}
						}
					}
				}
			}
		}
	}
}

func (c *contexts) targets(site *program.CallSite) []*program.Func {
	targets := slices.Collect(site.Runs())
	if through := site.Call.Through; through.Func > 0 {
		if owner := c.p.At(site.Func.Package, through.Func); owner != nil {
			targets = append(targets, c.values[param{owner, through.Index}]...)
		}
	}
	return targets
}

func (c *contexts) prefer(picked, made *root) *root {
	if picked == nil || made != nil && c.guard.Allowed(picked.in) && !c.guard.Allowed(made.in) {
		return made
	}
	return picked
}

func (c *contexts) origin(pkg *program.Package, origins []program.Origin, env map[param]*root, depth int) *root {
	evaluation := originEvaluation{contexts: c}
	return evaluation.origin(pkg, origins, env, depth)
}

func (e *originEvaluation) origin(pkg *program.Package, origins []program.Origin, env map[param]*root, depth int) *root {
	var picked *root
	for _, o := range origins {
		picked = e.prefer(picked, e.one(pkg, o, env, depth))
		if picked != nil && !e.guard.Allowed(picked.in) {
			return picked
		}
	}
	return picked
}

func (e *originEvaluation) field(key string, depth int) fieldResult {
	at := fieldDepth{key: key, depth: depth}
	if completed, ok := e.memo[at]; ok {
		return completed
	}
	var result fieldResult
	for _, written := range e.fields[key] {
		if !e.guard.Reaches(written.fn) {
			continue
		}
		result.reached = true
		result.picked = e.prefer(result.picked, e.origin(written.fn.Package, written.origins, nil, depth+1))
		if result.picked != nil && !e.guard.Allowed(result.picked.in) {
			break
		}
	}
	if e.memo == nil {
		e.memo = map[fieldDepth]fieldResult{}
	}
	e.memo[at] = result
	return result
}

func (e *originEvaluation) one(pkg *program.Package, o program.Origin, env map[param]*root, depth int) *root {
	c := e.contexts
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
		result := e.field(pkg.Strings[o.Var], depth)
		if !result.reached {
			return c.at(pkg, o, "the field "+o.What+", which no reached function fills")
		}
		if result.picked != nil {
			return &root{c.place(pkg, o.At, "the field "+o.What) + ", filled from " + result.picked.what, result.picked.in}
		}
		return nil
	case program.FromCall:
		bodies := c.p.Resolve(pkg, o.Callee)
		if len(bodies) == 0 {
			if len(o.Args) > 0 {
				return e.origin(pkg, o.Args[0].Origins, env, depth+1)
			}
			return c.at(pkg, o, c.p.Callee(pkg, o.Callee)+"(), which takes no context")
		}
		var picked *root
		for _, body := range bodies {
			var made *root
			if len(body.Function.ContextResults) == 0 {
				made = c.at(pkg, o, body.Name+"(), whose context its returns do not show")
			} else {
				inner := map[param]*root{}
				for _, argument := range o.Args {
					inner[param{body, argument.Index}] = e.origin(pkg, argument.Origins, env, depth+1)
				}
				made = e.origin(body.Package, body.Function.ContextResults, inner, depth+1)
			}
			picked = c.prefer(picked, made)
			if picked != nil && !c.guard.Allowed(picked.in) {
				return picked
			}
		}
		return picked
	case program.FromStep:
		if e.origin(pkg, o.Of, env, depth+1) != nil {
			return c.at(pkg, o, "store.WithFenceStep with a step that is not the request's")
		}
		return nil
	}
	return c.at(pkg, o, fmt.Sprintf("an origin of kind %d the rule does not know", o.Kind))
}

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

func nameOf(fn *program.Func) string {
	if fn == nil {
		return ""
	}
	return fn.Name
}

func (c *contexts) at(pkg *program.Package, o program.Origin, what string) *root {
	return &root{c.place(pkg, o.At, what), c.p.At(pkg, o.In)}
}

func (c *contexts) place(pkg *program.Package, at program.Pos, what string) string {
	site := pkg.Site(at)
	return fmt.Sprintf("%s at %s:%d", what, site.Path, site.Line)
}
