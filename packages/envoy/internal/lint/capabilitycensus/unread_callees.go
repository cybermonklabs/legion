package capabilitycensus

import (
	"go/ast"
	"go/types"
	"slices"
	"strconv"
)

type walkArgs struct {
	incoming   map[*node][]edge
	uses       map[*node][]paramUse
	dispatched map[*node]bool
	through    map[edge]bool
}

func (w *walk) arguments() *walkArgs {
	if w.args == nil {
		w.args = &walkArgs{incoming: map[*node][]edge{}, uses: map[*node][]paramUse{}, dispatched: map[*node]bool{}, through: map[edge]bool{}}
	}
	return w.args
}

type argued struct {
	e     edge
	index int
}

func (r *run) judgeWalkFrom(origins ...*node) *walk {
	w := r.walkFrom("")
	w.judging, w.origins = true, origins
	for _, origin := range origins {
		w.walk(origin)
	}
	return w
}

func (w *walk) dispatchedTo(n *node) bool {
	return w.args != nil && w.args.dispatched[n]
}

func (w *walk) callees(n *node, c *call) []*node {
	r := w.run
	s := r.shapeOf(n, c)
	for _, f := range s.faults {
		r.unreadAt(n, c, f.message())
	}
	if (w.judging || w.pinning) && s.strict != "" {
		r.unreadAt(n, c, s.strict)
	}
	var callees []*node
	switch {
	case s.quiet, w.judging && c.goes:
		return nil
	case s.bodyReads:
		return r.unread.bodyReads
	case !w.judging:
		callees = slices.Clone(r.callees(c))
	case s.settled:
		return c.walk
	case s.through:
		for _, fn := range s.fns {
			if fn.literal() {
				callees = append(callees, fn)
			}
		}
	default:
		callees = r.runsItself(n, c)
		if s.group && s.carried {
			for _, fn := range c.walk {
				if !slices.Contains(callees, fn) {
					callees = append(callees, fn)
				}
			}
		}
	}
	for _, fn := range s.stored {
		switch {
		case slices.Contains(callees, fn):
		case w.judging || w.visited[fn]:
			callees = append(callees, fn)
		default:
			w.storedFor[fn] = append(w.storedFor[fn], edge{caller: n, call: c, callee: fn})
		}
	}
	if s.settled {
		return callees
	}
	for _, key := range s.params {
		args := w.arguments()
		args.uses[key.fn] = append(args.uses[key.fn], paramUse{index: key.param, in: n, call: c})
		for _, fn := range w.paramCallees(n, c, key) {
			args.through[edge{caller: n, call: c, callee: fn}] = true
			if !slices.Contains(callees, fn) {
				callees = append(callees, fn)
			}
		}
	}
	return callees
}

type paramUse struct {
	index int
	in    *node
	call  *call
}

func (w *walk) argue(e edge) {
	args := w.arguments()
	if e.call.called == nil || w.run.c.byObject[e.call.called.Origin()] != e.callee {
		args.dispatched[e.callee] = true
	}
	if !w.run.runs(e.caller, e.call, e.callee) && !args.through[e] && !w.valueCall(e) {
		return
	}
	args.incoming[e.callee] = append(args.incoming[e.callee], e)
	w.watchIncoming(e)
	w.replayUses(e, func(use paramUse, fn *node) {
		held := edge{caller: use.in, call: use.call, callee: fn}
		if !slices.Contains(w.edges, held) {
			w.edges = append(w.edges, held)
			args.through[held] = true
			w.argue(held)
			w.walk(fn)
		}
	})
}

func (w *walk) replayUses(e edge, reach func(use paramUse, fn *node)) {
	for _, use := range slices.Clone(w.arguments().uses[e.callee]) {
		for _, fn := range w.argumentAt(use.in, use.call, e, use.index, map[argued]bool{}) {
			reach(use, fn)
		}
	}
}

type unresolved struct {
	w      *walk
	n      *node
	c      *call
	key    paramKey
	passed *paramKey
}

func (w *walk) paramCallees(n *node, c *call, key paramKey) []*node {
	incoming := w.arguments().incoming[key.fn]
	if len(incoming) == 0 {
		got := w.run.c.paramFuncs(key.fn, key.param, map[any]bool{})
		if scoped, ok := w.scopedParam(n, c, key); ok {
			got.fns = scoped.fns
		}
		if got.unread {
			w.run.unread.unresolved = append(w.run.unread.unresolved, unresolved{w: w, n: n, c: c, key: key})
		}
		return got.fns
	}
	var fns []*node
	for _, e := range slices.Clone(incoming) {
		fns = append(fns, w.argumentAt(n, c, e, key.param, map[argued]bool{})...)
	}
	return fns
}

func (w *walk) argumentAt(n *node, c *call, e edge, index int, seen map[argued]bool) []*node {
	if seen[argued{e, index}] {
		return nil
	}
	seen[argued{e, index}] = true
	key := paramKey{e.callee, index}
	r := w.run
	at := index + r.c.receiverShift(e)
	if e.caller.name == routeLayersName && key.param >= 0 && key.param < len(key.fn.params) && handlerFunc(key.fn.params[key.param].Type()) {
		return nil
	}
	last := at
	if index >= 0 && index == r.c.variadic(e.callee) {
		last = r.c.callArity(e.caller, e.call) - 1
	}
	for position := at; position <= last; position++ {
		if local := r.c.localArgument(e.caller, e.call, position); local != "" && !literalsOnly(r.c.argumentFuncs(e.caller, e.call, position)) {
			r.unreadAt(n, c, "it calls its parameter "+paramName(key)+", which "+e.caller.function()+" passes the local variable "+local+
				", which names no function the walk follows there: "+paramAdvice)
			return nil
		}
	}
	argument := r.c.paramArgument(e.caller, e.call, e.callee, index, at)
	got := r.c.funcsOf(e.caller, argument, false, false, map[any]bool{})
	if scoped, ok := r.c.scopedRead(e.caller, argument); ok {
		got = w.heldArgument(n, c, scoped)
	}
	fns := slices.Clone(got.fns)
	unread, inert := got.unread || len(got.seams) > 0, got.inert
	for _, param := range got.params {
		pending := paramUse{index: param, in: n, call: c}
		if uses := w.arguments().uses; !slices.Contains(uses[e.caller], pending) {
			uses[e.caller] = append(uses[e.caller], pending)
		}
		up := w.arguments().incoming[e.caller]
		if len(up) == 0 {
			wide := r.c.paramFuncs(e.caller, param, map[any]bool{})
			if wide.unread || len(wide.seams) > 0 {
				r.unread.unresolved = append(r.unread.unresolved, unresolved{w: w, n: n, c: c, key: paramKey{e.caller, param}, passed: &key})
			}
			inert = inert || wide.inert
			fns = append(fns, wide.fns...)
			continue
		}
		for _, each := range up {
			fns = append(fns, w.argumentAt(n, c, each, param, seen)...)
		}
	}
	switch {
	case unread:
		r.unread.passed[e.call] = true
		r.unreadAt(n, c, "it calls its parameter "+paramName(key)+", which "+e.caller.function()+" passes a value the census cannot follow: "+paramAdvice)
	case len(fns) == 0 && len(got.params) == 0 && !inert:
		r.unreadAt(n, c, "it calls its parameter "+paramName(key)+", which "+e.caller.function()+" passes a value that names no function: "+paramAdvice)
	}
	return fns
}

func paramName(key paramKey) string {
	switch {
	case key.param < 0:
		return "receiver"
	case key.param < len(key.fn.params):
		return key.fn.params[key.param].Name()
	}
	return strconv.Itoa(key.param)
}

func literalsOnly(got funcs) bool {
	return !got.unread && len(got.fns) > 0 && len(got.params)+len(got.held)+len(got.captured)+len(got.seams)+len(got.unkept) == 0 &&
		!slices.ContainsFunc(got.fns, func(fn *node) bool { return !fn.literal() })
}

func (n *node) literal() bool {
	return n.lit != nil || n.fn != nil && n.fn.Function.Name == ""
}

func (r *run) handed(n *node, literal *node) bool {
	return slices.ContainsFunc(n.calls, func(c *call) bool { return slices.Contains(c.callees, literal) || slices.Contains(c.walk, literal) })
}

func (r *run) runs(caller *node, c *call, callee *node) bool {
	if c.called != nil && r.c.byObject[c.called.Origin()] == callee {
		return true
	}
	if c.site != nil {
		for fn := range c.site.Runs() {
			if r.c.nodes[fn] == callee {
				return true
			}
		}
	}
	if settled, ok := r.c.layerTable.calls[c]; ok {
		return slices.ContainsFunc(r.c.layerTable.rows, func(row layerRow) bool { return row.named[settled.runs] == callee })
	}
	return slices.Contains(r.shapeOf(caller, c).fns, callee)
}

func (r *run) runsItself(n *node, c *call) []*node {
	var runs []*node
	for _, callee := range c.callees {
		if r.runs(n, c, callee) {
			runs = append(runs, callee)
		}
	}
	return runs
}

func (r *reader) receiverShift(e edge) int {
	if e.callee.object == nil || e.callee.object.Signature().Recv() == nil {
		return 0
	}
	if e.call.expr != nil {
		if t := r.pass.TypesInfo.TypeOf(e.call.expr.Fun); t != nil {
			if sig, ok := t.Underlying().(*types.Signature); ok && sig.Params().Len() == e.callee.object.Signature().Params().Len()+1 {
				return 1
			}
		}
		return 0
	}
	if e.call.site != nil && e.call.site.Call.Arity == len(e.callee.params)+1 {
		return 1
	}
	return 0
}

func (r *reader) localArgument(caller *node, c *call, index int) string {
	if !caller.api || c.expr == nil || index < 0 || index >= len(c.expr.Args) || c.expr.Ellipsis.IsValid() && index == len(c.expr.Args)-1 {
		return ""
	}
	ident, ok := ast.Unparen(c.expr.Args[index]).(*ast.Ident)
	if !ok {
		return ""
	}
	variable, ok := r.pass.TypesInfo.Uses[ident].(*types.Var)
	if !ok || packageLevel(variable) || slices.Contains(caller.params, variable) {
		return ""
	}
	if variable.Pos() < caller.body.Pos() || variable.Pos() >= caller.body.End() {
		return ""
	}
	return variable.Name()
}
