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

func (w *walk) reached() map[string]bool {
	return w.carried().names
}

func (w *walk) atCallCodes() map[string][]code {
	return w.carried().atCalls
}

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
			ruleOf(n, slices.DeleteFunc(w.made(n), func(refusal made) bool { return w.skippedAt(n, refusal.at) }))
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
		for edge := range r.c.edges(n, ruleView) {
			if edge.call != nil {
				if types, ok := edge.call.implements[edge.callee]; ok {
					admitted := w.admits(types)
					for _, key := range types {
						admits[key] = w.admits([]string{key})
					}
					if !admitted {
						continue
					}
				}
			}
			visit(edge.callee)
		}
	}
	visit(entry)
	slices.SortFunc(makers, func(x, y maker) int { return strings.Compare(x.node.name, y.node.name) })
	r.beneath[entry] = append(r.beneath[entry], beneathRead{admits: admits, makers: makers})
	return makers
}

func (w *walk) counts(refusal made) bool {
	return !slices.Contains(refusal.cut, w.route) && (!w.answers || refusal.by == nil || w.visited[refusal.by] || w.dropped[refusal.by])
}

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

func (w *walk) refusing(each code) bool {
	return each.refuses() || each.redirects() && !strings.HasPrefix(w.route, http.MethodGet+" ")
}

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

func (r *run) qualifies(n *node, each code, at token.Pos, tainted bool) bool {
	switch {
	case each.key() == "" || each.status == 0:
		return true
	case each.status == http.StatusForbidden || each.status == http.StatusConflict || each.status == http.StatusGone:
		return true
	}
	return n.takesStore || n.callsAccess || n.takesRow || tainted || n.readBefore(at)
}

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

func (r *run) codesBeneath(n *node) []code {
	codes, _ := r.refusalsBeneath(n)
	return codes
}

func (r *run) refusalsBeneath(n *node) ([]code, []string) {
	w := r.walkFrom("", n)
	var codes []code
	var makers []string
	for visited := range w.visited {
		if visited.api {
			for _, refusal := range w.made(visited) {
				codes = unionCodes(codes, refusal.codes)
				makers = append(makers, visited.function())
			}
			continue
		}
		for _, each := range r.makersBeneath(w, visited) {
			codes = unionCodes(codes, each.codes)
			makers = append(makers, each.node.function())
		}
	}
	slices.Sort(makers)
	return codes, slices.Compact(makers)
}

func (r *run) renderingFaults(entries map[string]CarryEntry) []finding {
	var faults []finding
	pinned := map[string]bool{}
	var code *builtCode
	for _, n := range r.c.all {
		if !n.rendering() || !r.c.inProduction(n) {
			continue
		}
		codes, makers := r.refusalsBeneath(n)
		if len(codes) == 0 {
			continue
		}
		name, named := r.entryOf(n)
		if entry, ok := entries[name]; ok {
			pinned[name] = true
			if code == nil {
				code = newBuiltCodeWithBoundaries(r.c.prog, r.c.collectionBoundaries)
			}
			if stale, mismatch := r.pinFault(code, checkRule, "Renderings of it", name, named, entry.Code); mismatch {
				faults = append(faults, stale)
			}
			continue
		}
		faults = append(faults, r.c.findingAt(n, checkRule, "a method that renders or unwraps a value makes "+codesText(codes)+
			" (in "+strings.Join(makers, ", ")+")"+
			", and the walks of the rules leave every such method out (edges.go), so no judge is held to it: make the refusal in a "+
			"function the write calls, and leave the method to render what it is handed, or name it in Census.Renderings with why no "+
			"refusal comes of it, pinning its code"))
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if !pinned[name] {
			faults = append(faults, r.c.stopAt(name, checkRule, "Census.Renderings names it, and it is no method that renders or unwraps a "+
				"value and reaches a code: take the entry off"))
		}
	}
	return faults
}
