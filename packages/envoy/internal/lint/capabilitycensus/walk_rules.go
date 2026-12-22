package capabilitycensus

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"net/http"
	"slices"
	"strings"
)

// The rules a walk reached (walk.rules): each function of package api it ran whose refusal is a
// rule (qualifies), and each entry of another package with a refusal beneath it (entryRule,
// makersBeneath), each refusal less what a site stop or a route stop holds (walk.made,
// walk.counts), with a code a parameter brings read at the calls the walk reached.

// reached is every function the walk reaches along edges that carry, and every rule it names in an
// at-call whose result it carries (carry.go).
func (w *walk) reached() map[string]bool {
	return w.carried().names
}

// atCallCodes is every rule the walk names in an at-call it reaches and whose result it carries,
// with each code the at-calls give it (carry.go).
func (w *walk) atCallCodes() map[string][]code {
	return w.carried().atCalls
}

// rules is every rule the walk reached: each function of package api it ran that makes a refusal
// that is a rule (a constructor's is its caller's, but where the walk reached it through a call
// that does not name it, an interface's or a func value's, dispatchedTo), or that makes one inside
// a field write's value the walk ran (values), each function of a Drops stop it met whose own body
// makes one at a sink (a Drops stop's reason is that a refusal beneath it never reaches the
// answer, and a status it writes is the answer), and each entry of another package it called from
// package api with a refusal beneath it.
func (w *walk) rules(origin string, handlers []*node) []rule {
	tainted := map[*node]bool{}
	for _, each := range w.edges {
		if each.caller.api && each.callee.api && each.call.expr != nil && w.run.c.rowDerived(each.caller, each.call.expr) {
			tainted[each.callee] = true
		}
	}
	var rules []rule
	ruleOf := func(n *node, refusals []made) {
		var codes []code
		for _, refusal := range refusals {
			for _, each := range refusal.codes {
				if !slices.Contains(codes, each) && (refusal.read || w.run.qualifies(n, each, refusal.at, tainted[n])) {
					codes = append(codes, each)
				}
			}
		}
		if len(codes) > 0 {
			rules = append(rules, rule{node: n, codes: sortedCodes(codes), origin: origin, inline: slices.Contains(handlers, n)})
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.visited), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api && (!n.inherits || w.dispatchedTo(n)) {
			ruleOf(n, w.made(n))
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.values), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api && !n.inherits && !w.visited[n] {
			ruleOf(n, slices.DeleteFunc(w.made(n), func(refusal made) bool {
				return !slices.ContainsFunc(w.values[n], func(value fieldValue) bool { return value.holds(refusal.at) })
			}))
		}
	}
	for _, n := range slices.SortedFunc(maps.Keys(w.dropped), func(x, y *node) int { return strings.Compare(x.name, y.name) }) {
		if n.api {
			ruleOf(n, slices.DeleteFunc(w.made(n), func(refusal made) bool { return !refusal.sink }))
		}
	}
	entered := map[*node]bool{}
	for _, each := range w.edges {
		if !each.caller.api || each.callee.api || !w.visited[each.callee] || entered[each.callee] {
			continue
		}
		entered[each.callee] = true
		if found, ok := w.entryRule(each.callee, origin); ok {
			rules = append(rules, found)
		}
	}
	return rules
}

// entryRule is the rule an entry of another package counts as: the refusals beneath it that the
// walk counts (counts), so a read's not-found beneath it is a rule only where the walk runs the
// function that hands the writer its error, as it is in package api.
func (w *walk) entryRule(entry *node, origin string) (rule, bool) {
	found := rule{node: entry, origin: origin}
	for _, each := range w.run.makersBeneath(w, entry) {
		var codes []code
		for _, refusal := range each.refusals {
			if w.counts(refusal) {
				codes = unionCodes(codes, refusal.codes)
			}
		}
		if len(codes) == 0 {
			continue
		}
		found.codes = unionCodes(found.codes, codes)
		names := make([]string, 0, len(codes))
		for _, held := range sortedCodes(codes) {
			names = append(names, held.String())
		}
		found.beneath = append(found.beneath, fmt.Sprintf("%s (%s) %s", each.node.name, w.run.c.line(each.node), strings.Join(names, ", ")))
	}
	if len(found.beneath) == 0 {
		return rule{}, false
	}
	found.codes = sortedCodes(found.codes)
	return found, true
}

// makersBeneath is every function outside package api that the walk reaches from entry without
// coming back into package api, and that makes a refusal no site stop names.
func (r *run) makersBeneath(w *walk, entry *node) []maker {
	for _, read := range r.beneath[entry] {
		if !slices.ContainsFunc(slices.Collect(maps.Keys(read.admits)), func(key string) bool { return w.admits([]string{key}) != read.admits[key] }) {
			return read.makers
		}
	}
	admits := map[string]bool{}
	var makers []maker
	seen := map[*node]bool{}
	var visit func(n *node)
	visit = func(n *node) {
		if seen[n] || n.api {
			return
		}
		if _, stop := r.stops.walk[n.name]; stop {
			return
		}
		seen[n] = true
		held := maker{node: n}
		for _, refusal := range n.refusals {
			var codes []code
			for _, each := range refusal.codes {
				if _, stop := r.stops.site[n.name][each.key()]; !stop {
					codes = unionCodes(codes, []code{each})
				}
			}
			if len(codes) > 0 {
				refusal.codes = codes
				held.refusals = append(held.refusals, refusal)
				held.codes = unionCodes(held.codes, codes)
			}
		}
		if len(held.codes) > 0 {
			makers = append(makers, held)
		}
		for _, c := range n.calls {
			for _, callee := range r.callees(c) {
				if types, ok := c.implements[callee]; ok {
					admitted := w.admits(types)
					for _, key := range types {
						admits[key] = w.admits([]string{key})
					}
					if !admitted {
						continue
					}
				}
				visit(callee)
			}
		}
		for _, literal := range n.literals {
			visit(literal)
		}
	}
	visit(entry)
	slices.SortFunc(makers, func(x, y maker) int { return strings.Compare(x.node.name, y.node.name) })
	r.beneath[entry] = append(r.beneath[entry], beneathRead{admits: admits, makers: makers})
	return makers
}

// counts reports whether the walk counts refusal: not where a route stop of its route holds it
// (made.cut), nor, on a write's walk, a read's not-found whose writer it does not run (made.by). A
// writer the write's walk runs through any of its calls counts: a write's rules are what its judge
// must reach, so a wider reading asks more of the judge and never less.
func (w *walk) counts(refusal made) bool {
	return !slices.Contains(refusal.cut, w.route) && (!w.answers || refusal.by == nil || w.visited[refusal.by] || w.dropped[refusal.by])
}

// made is n's refusals with each code a parameter holds read at the call sites the walk reached,
// less those a site stop names, those a route stop of the walk's route holds (made.cut), and on a
// write's walk a read's not-found whose writer it does not run (made.by); and each code n passes,
// at a call, to the parameter a stopped function makes a refusal of (passed). A site stop holds
// only refusals whose code n's own body names, the ones its count counts (madeOf), so a code a
// parameter brings is never held.
func (w *walk) made(n *node) []made {
	var refusals []made
	for _, refusal := range n.refusals {
		if !w.counts(refusal) {
			continue
		}
		codes, held := refusal.codes, w.run.stops.site[n.name]
		if refusal.param >= 0 {
			codes, held = w.parameterCodes(n, refusal.param, map[*node]bool{}), nil
		}
		var kept []code
		for _, each := range codes {
			if _, stop := held[each.key()]; !stop && w.refusing(each) {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{at: refusal.at, codes: kept, param: -1, sink: refusal.sink, read: refusal.read, by: refusal.by})
		}
	}
	return append(refusals, w.passed(n)...)
}

// refusing reports whether each refuses on the walk's route: a 4xx or a code whose status the
// census cannot read, and a 3xx on any route but a GET.
func (w *walk) refusing(each code) bool {
	return each.refuses() || each.redirects() && !strings.HasPrefix(w.route, http.MethodGet+" ")
}

// passed is each refusal a stopped function of package api makes of a code its caller n passes
// it, at n's call: the walk does not enter the stopped function, so the code is n's refusal, as a
// writer's code is its caller's. A writer's and a constructor's are n's already (madeIn).
func (w *walk) passed(n *node) []made {
	var refusals []made
	for _, c := range n.calls {
		if c.expr == nil || c.called == nil {
			continue
		}
		callee := w.run.c.byObject[c.called.Origin()]
		if callee == nil || callee.inherits || !w.run.stopped(w.route, callee) || slices.Contains(w.run.stops.writers, callee.name) {
			continue
		}
		var codes []code
		for _, refusal := range callee.refusals {
			if refusal.param < 0 || refusal.param >= len(c.expr.Args) {
				continue
			}
			ref := w.run.c.classify(n, c.expr.Args[refusal.param])
			switch {
			case ref.skip:
			case ref.param >= 0:
				codes = unionCodes(codes, w.parameterCodes(n, ref.param, map[*node]bool{}))
			default:
				codes = unionCodes(codes, ref.codes)
			}
		}
		var kept []code
		for _, each := range codes {
			if each.refuses() {
				kept = append(kept, each)
			}
		}
		if len(kept) > 0 {
			refusals = append(refusals, made{at: c.expr.Pos(), codes: kept, param: -1})
		}
	}
	return refusals
}

// parameterCodes is the codes n's parameter index holds at each call of n the walk reached.
func (w *walk) parameterCodes(n *node, index int, seen map[*node]bool) []code {
	if seen[n] {
		return nil
	}
	seen[n] = true
	var codes []code
	called := false
	for _, each := range w.edges {
		if each.callee != n {
			continue
		}
		if each.call.expr == nil {
			called = true
			codes = unionCodes(codes, []code{unreadable})
			continue
		}
		if index >= len(each.call.expr.Args) {
			continue
		}
		called = true
		ref := w.run.c.classify(each.caller, each.call.expr.Args[index])
		switch {
		case ref.skip:
		case ref.param >= 0:
			codes = unionCodes(codes, w.parameterCodes(each.caller, ref.param, seen))
		default:
			codes = unionCodes(codes, ref.codes)
		}
	}
	if !called {
		return []code{unreadable}
	}
	return codes
}

// qualifies reports whether a refusal n makes at at with each makes n a rule.
func (r *run) qualifies(n *node, each code, at token.Pos, tainted bool) bool {
	switch {
	case each.key() == "" || each.status == 0:
		return true
	case each.status == http.StatusForbidden || each.status == http.StatusConflict || each.status == http.StatusGone:
		return true
	}
	return n.takesStore || n.callsAccess || n.takesRow || tainted || n.readBefore(at)
}

// rowDerived reports whether a call of caller's passes an argument built from a field of a row of
// package model, or from a local that a call reaching a read assigned earlier in caller's body.
func (r *reader) rowDerived(caller *node, expr *ast.CallExpr) bool {
	derived := false
	for _, argument := range expr.Args {
		ast.Inspect(argument, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.FuncLit:
				return false
			case *ast.SelectorExpr:
				if selection, ok := r.pass.TypesInfo.Selections[x]; ok && selection.Kind() == types.FieldVal && isRowType(selection.Recv()) {
					derived = true
				}
			case *ast.Ident:
				if variable, ok := r.pass.TypesInfo.Uses[x].(*types.Var); ok {
					if at, read := caller.readLocals[variable]; read && at < expr.Pos() {
						derived = true
					}
				}
			}
			return !derived
		})
	}
	return derived
}

// codesBeneath is every code a refusal makes in what the walk reaches from n.
func (r *run) codesBeneath(n *node) []code {
	w := r.walkFrom("", n)
	var codes []code
	for visited := range w.visited {
		if visited.api {
			for _, refusal := range w.made(visited) {
				codes = unionCodes(codes, refusal.codes)
			}
			continue
		}
		for _, each := range r.makersBeneath(w, visited) {
			codes = unionCodes(codes, each.codes)
		}
	}
	return codes
}
