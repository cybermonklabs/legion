package capabilitycensus

import (
	"go/types"
	"iter"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

type edgeTo struct {
	call   *call
	callee *node
}

type caller struct {
	fn   *node
	call *call
}

type edgeView uint8

const (
	ruleView edgeView = iota
	installView
	everyView
	viewCount
)

func (r *reader) edges(n *node, view edgeView) iter.Seq[edgeTo] {
	return func(yield func(edgeTo) bool) {
		for _, c := range n.calls {
			for _, callee := range r.callEdges(c, view) {
				if !yield(edgeTo{call: c, callee: callee}) {
					return
				}
			}
		}
		handed := n.handedRenders
		if view != everyView {
			handed = nil
		}
		for _, list := range [2][]*node{n.literals, handed} {
			for _, callee := range list {
				if callee != nil && r.inProduction(callee) && !yield(edgeTo{callee: callee}) {
					return
				}
			}
		}
	}
}

func (r *reader) successors(view edgeView) func(*node) iter.Seq[*node] {
	return func(n *node) iter.Seq[*node] {
		return func(yield func(*node) bool) {
			for each := range r.edges(n, view) {
				if !yield(each.callee) {
					return
				}
			}
		}
	}
}

func (r *reader) callEdges(c *call, view edgeView) []*node {
	if !c.edgesRead {
		c.edgesRead = true
		add := func(list *[]*node, callees []*node) {
			for _, callee := range callees {
				if callee != nil && r.inProduction(callee) && !slices.Contains(*list, callee) {
					*list = append(*list, callee)
				}
			}
		}
		rule, install, every := &c.viewEdges[ruleView], &c.viewEdges[installView], &c.viewEdges[everyView]
		add(rule, c.walk)
		for _, each := range c.startup {
			if !each.scoped {
				add(rule, each.fns)
			}
		}
		add(install, *rule)
		for _, each := range c.startup {
			add(install, each.fns)
		}
		if c.named {
			add(install, c.renders)
		}
		add(every, *install)
		add(every, c.callees)
		add(every, c.renders)
		if c.site == nil && c.called != nil {
			add(every, []*node{r.byObject[c.called.Origin()]})
		}
	}
	return c.viewEdges[view]
}

func (r *reader) reach(roots []*node, view edgeView, follows func(edgeTo) bool, kind walkKind) map[*node]bool {
	reached := map[*node]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		if n == nil || reached[n] {
			continue
		}
		reached[n] = true
		r.meet(n, kind)
		for each := range r.edges(n, view) {
			if follows(each) {
				queue = append(queue, each.callee)
			}
		}
	}
	return reached
}

func (r *reader) callersVia(n *node) []caller {
	if r.reverse == nil {
		r.reverse = map[*node][]caller{}
		for _, each := range r.all {
			for edge := range r.edges(each, installView) {
				r.reverse[edge.callee] = append(r.reverse[edge.callee], caller{fn: each, call: edge.call})
			}
		}
	}
	return r.reverse[n]
}

func (r *reader) callersOf(n *node) []caller {
	if r.callers == nil {
		r.callers = map[*node][]caller{}
		for _, each := range r.all {
			for _, c := range each.calls {
				for _, callee := range r.runs(c) {
					r.callers[callee] = append(r.callers[callee], caller{fn: each, call: c})
				}
			}
		}
	}
	return r.callers[n]
}

func (r *reader) runs(c *call) []*node {
	var runs []*node
	if c.site != nil {
		for fn := range c.site.Runs() {
			if each := r.nodes[fn]; each != nil && !slices.Contains(runs, each) {
				runs = append(runs, each)
			}
		}
		return runs
	}
	if c.called != nil {
		if callee := r.byObject[c.called.Origin()]; callee != nil {
			runs = append(runs, callee)
		}
	}
	return runs
}

var renderingRuns = []string{"Error", "String", "Unwrap", "Is", "As"}

func renderedBy(keys []string) []string {
	var names []string
	for _, key := range keys {
		for _, run := range methodsRun[key].runs {
			if slices.Contains(renderingRuns, run.name) && !slices.Contains(names, run.name) {
				names = append(names, run.name)
			}
		}
	}
	return names
}

func (r *reader) argumentRenders(each *call, fn *types.Func) {
	names := renderedBy(outsideOf(fn).keys())
	if len(names) == 0 {
		return
	}
	for _, argument := range each.expr.Args {
		r.rendersOf(each, r.pass.TypesInfo.TypeOf(argument), names)
	}
}

func (r *reader) rendersOf(each *call, t types.Type, names []string) {
	if t == nil {
		return
	}
	add := func(callee *node) {
		if !slices.Contains(each.renders, callee) {
			each.renders = append(each.renders, callee)
		}
	}
	if tuple, ok := t.(*types.Tuple); ok {
		for held := range tuple.Variables() {
			r.rendersOf(each, held.Type(), names)
		}
		return
	}
	if iface, ok := t.Underlying().(*types.Interface); ok {
		for method := range iface.Methods() {
			if !slices.Contains(names, method.Name()) {
				continue
			}
			for fn, keys := range r.prog.TypeImplementers(t, method.Id()) {
				callee := r.nodes[fn]
				kept := slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !r.productionPath(key[:strings.LastIndex(key, ".")]) })
				if callee == nil || !callee.rendering() || len(kept) == 0 {
					continue
				}
				if each.implements == nil {
					each.implements = map[*node][]string{}
				}
				each.implements[callee] = append(each.implements[callee], kept...)
				add(callee)
			}
		}
		return
	}
	for _, held := range []types.Type{t, types.NewPointer(t)} {
		for selection := range types.NewMethodSet(held).Methods() {
			fn, ok := selection.Obj().(*types.Func)
			if !ok || !slices.Contains(names, fn.Name()) || !program.Rendering(fn) {
				continue
			}
			if callee := r.heldNode(fn); callee != nil {
				add(callee)
			}
		}
	}
}

func (r *reader) heldNode(fn *types.Func) *node {
	fn = fn.Origin()
	if each := r.byObject[fn]; each != nil {
		return each
	}
	if fn.Pkg() == nil {
		return nil
	}
	name := funcName(fn)
	if found := r.prog.Func(fn.Pkg().Path(), name[strings.Index(name, ".")+1:]); found != nil {
		return r.nodes[found]
	}
	return nil
}

func (r *reader) outsideRenders(fn *program.Func) []*node {
	var found []*node
	add := func(each *node) {
		if each != nil && !slices.Contains(found, each) {
			found = append(found, each)
		}
	}
	for _, each := range fn.Function.Outside {
		held := outsideIn(fn.Package, each)
		names := renderedBy(held.keys())
		if len(names) == 0 {
			continue
		}
		for _, key := range held.handedTypes {
			for _, method := range r.prog.Methods(key) {
				if callee := r.nodes[method]; callee != nil && callee.rendering() && slices.Contains(names, methodName(method)) {
					add(callee)
				}
			}
		}
		for _, set := range held.handedInterfaces {
			for _, name := range strings.Fields(strings.Trim(set, "{}")) {
				if slices.Contains(names, name) {
					for _, callee := range r.renderersNamed()[name] {
						add(callee)
					}
				}
			}
		}
	}
	return found
}

func methodName(fn *program.Func) string {
	return fn.Function.Name[strings.LastIndex(fn.Function.Name, ".")+1:]
}

func (r *reader) renderersNamed() map[string][]*node {
	if r.renderers == nil {
		r.renderers = map[string][]*node{}
		for _, n := range r.all {
			if n.fn == nil || n.fn.Function.Name == "" || n.fn.Function.Receiver == "" || !n.rendering() {
				continue
			}
			name := methodName(n.fn)
			r.renderers[name] = append(r.renderers[name], n)
		}
	}
	return r.renderers
}

type walkKind uint8

const (
	writerWalk walkKind = 1 << iota
	writerReadWalk
	readOrderWalk
	installerWalk
	callerWalk
	renderingWalk
)

var walkNames = []string{"error writers' walk", "walk beneath Census.WriterReads", "read-order walk", "installer walk", "walk of the installers' callers",
	"walk beneath a method that renders or unwraps a value"}

func (k walkKind) String() string {
	var names []string
	for index, name := range walkNames {
		if k&(1<<index) != 0 {
			names = append(names, name)
		}
	}
	return strings.Join(names, " and the ")
}

func (r *reader) meet(n *node, kind walkKind) {
	if r.met == nil {
		r.met = map[*node]walkKind{}
	}
	r.met[n] |= kind
}

func (r *run) edgeFaults(entries map[string]CarryEntry) []finding {
	var findings []finding
	pinned := map[string]bool{}
	var code *builtCode
	met := slices.SortedFunc(maps.Keys(r.c.met), func(x, y *node) int { return strings.Compare(x.name, y.name) })
	for _, n := range met {
		for _, c := range n.calls {
			r.shapeOf(n, c)
		}
	}
	for _, each := range r.unread.unresolved {
		if len(each.w.arguments().incoming[each.key.fn]) == 0 {
			r.unread.params[each.key] = true
		}
	}
	for _, n := range met {
		var faults []callFault
		var at []*call
		for _, c := range n.calls {
			if r.unread.reported[c] {
				continue
			}
			found := r.shapeOf(n, c).faults
			if len(c.unreadArgs) > 0 && !r.unread.passed[c] && !r.paramsReported(c) {
				found = append(found, callFault{"it passes " + callText(n, c) + " a func value the census cannot follow, so what that call runs of " +
					"it is unread", paramAdvice})
			}
			for _, f := range found {
				faults, at = append(faults, f), append(at, c)
			}
		}
		if len(faults) == 0 {
			continue
		}
		name, named := r.entryOf(n)
		if entry, ok := entries[name]; ok {
			pinned[name] = true
			if code == nil {
				code = newBuiltCodeWithBoundaries(r.c.prog, r.c.collectionBoundaries)
			}
			stale, mismatch := r.pinFault(code, checkUnread, "Unfollowed of it", name, named, entry.Code)
			if !mismatch {
				continue
			}
			findings = append(findings, stale)
		}
		for index, f := range faults {
			r.unreadOn(n, at[index], f.message()+" (on the "+r.c.met[n].String()+")")
		}
	}
	for _, name := range slices.Sorted(maps.Keys(entries)) {
		if !pinned[name] {
			findings = append(findings, r.c.stopAt(name, checkUnread, "Census.Unfollowed names it, and no static walk meets a call of it the "+
				"census cannot follow: take the entry off"))
		}
	}
	return findings
}

func (r *run) paramsReported(c *call) bool {
	return !slices.ContainsFunc(c.unreadArgs, func(index int) bool {
		return !slices.ContainsFunc(c.callees, func(callee *node) bool { return r.unread.params[paramKey{callee, index}] })
	})
}

func (r *run) readOrderReach() {
	walks := slices.Collect(maps.Values(r.walks))
	if r.layers != nil {
		walks = append(walks, r.layers)
	}
	var roots []*node
	for _, w := range walks {
		for n := range w.visited {
			if n.api {
				roots = append(roots, n)
			}
		}
	}
	r.c.reach(roots, everyView, func(edgeTo) bool { return true }, readOrderWalk)
}

func (r *run) entryOf(n *node) (string, []*node) {
	name := n.function()
	if named := r.c.named[name]; len(named) > 0 {
		return name, named
	}
	return name, []*node{n}
}
