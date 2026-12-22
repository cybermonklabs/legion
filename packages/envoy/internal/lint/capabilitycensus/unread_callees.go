package capabilitycensus

import (
	"go/ast"
	"go/types"
	"slices"
	"strconv"
)

// What a walk enters at a call (walk.callees), and how it follows a call through a func parameter
// to what the calls it came through pass there (walkArgs, argue): a parameter whose function the
// walk came through no call into is read at every call the program holds, and its report waits for
// the run's end (unresolved).

// walkArgs is what a walk keeps to follow func parameters at the calls it came through: the edges
// into each function whose call runs it itself, the calls through each function's parameters it
// met, each function it reached through a value, an interface or an argument rather than by its
// name, and each edge a call took through a parameter of its function to what the call the walk
// came through passes there, which runs its callee as a call naming it does.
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

// argued is an argument a walk followed up, the parameter index of e's callee at e's call.
type argued struct {
	e     edge
	index int
}

// judgeWalkFrom is the walk of a judge from origins (walk.judging).
func (r *run) judgeWalkFrom(origins ...*node) *walk {
	w := r.walkFrom("")
	w.judging, w.origins = true, origins
	for _, origin := range origins {
		w.walk(origin)
	}
	return w
}

// dispatchedTo reports whether w reached n through a call that does not name it, whose caller
// makes no refusal of a constructor n is (madeIn), so its refusal is its own. One such call makes
// n a rule of the whole write's walk (walk.rules): a wider reading of a write's rules asks more of
// its judge and never less.
func (w *walk) dispatchedTo(n *node) bool {
	return w.args != nil && w.args.dispatched[n]
}

// callees is what w enters at c, a call of n's, with the reports of c's shape on w: on a judge's
// walk what the call runs itself, the function literals its value names, and what each parameter
// it runs through is passed at the calls w came through, but nothing for a go statement's call,
// whose result reaches no caller; on any other walk what run.callees enters, and those
// parameters' functions besides. A judge's walk enters as well what a variable or a field that a
// parameter stored can hold (shape.stored). Any other walk, a stop's pin walk among them, enters
// at every call through the variable or the field what a store no route walks makes (run.callees:
// call.startup, a store at construction, in an init or in main's wiring), and walks a literal
// where its declaring function runs and a function where a call it took hands it on, so it enters
// any other stored function only once it has walked it (walk.storedFor), and reads there what the
// call passes it: what a request's own path stores holds functions this walk never makes, such as
// the closures every other request queued on a ledger or a batch.
func (w *walk) callees(n *node, c *call) []*node {
	r := w.run
	s := r.shapeOf(n, c)
	for _, message := range s.faults {
		r.unreadAt(n, c, message)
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

// paramUse is a call through a parameter of a function the walk met: the parameter's index, and
// the call, of in's body.
type paramUse struct {
	index int
	in    *node
	call  *call
}

// argue keeps e, an edge w took, and, where its call runs its callee itself (by its name or
// through a parameter, walkArgs.through) or through a func value that can hold it (valueCall),
// follows each call w met through a parameter of the callee to what e's call passes there.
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
	for _, use := range slices.Clone(args.uses[e.callee]) {
		for _, fn := range w.argumentAt(use.in, use.call, e, use.index, map[argued]bool{}) {
			held := edge{caller: use.in, call: use.call, callee: fn}
			if !slices.Contains(w.edges, held) {
				w.edges = append(w.edges, held)
				args.through[held] = true
				w.argue(held)
				w.walk(fn)
			}
		}
	}
}

// unresolved is a call through a parameter whose function a walk had entered through no call that
// runs it, where the program's calls of the function pass a value the census cannot follow; with
// passed, the parameter of the call's own function (n) that key's function passes key on to.
type unresolved struct {
	w      *walk
	n      *node
	c      *call
	key    paramKey
	passed *paramKey
}

// paramCallees is what key, a parameter c (a call of n's) runs through, is passed at each call w
// came through into key's function, or, where w came through none yet (a walk's origin, a literal
// only passed so far), at every call of it the program holds (reader.paramFuncs). That reading's
// report waits for the run's end (unresolved): a call the walk takes later can still run key's
// function, and argue then reads the parameter at that call.
func (w *walk) paramCallees(n *node, c *call, key paramKey) []*node {
	incoming := w.arguments().incoming[key.fn]
	if len(incoming) == 0 {
		got := w.run.c.paramFuncs(key.fn, key.param, map[any]bool{})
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

// argumentAt is what e's call, which runs e's callee, passes the callee's parameter index that
// c, a call of n's, runs through: the functions the argument names, followed up the calls w came
// through where it is the caller's own parameter, and a report at c where it names none, is a
// local variable, or is a value the census cannot follow. Each caller whose parameter it is keeps
// the reading (paramUse), so argue reads it again at each call into that caller w takes later,
// whatever order the walk meets the calls in. Where w came through no call into the caller yet,
// the caller's parameter is read at every call of the caller the program holds, so that reading's
// report waits for the run's end (unresolved), as paramCallees' does.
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
		if local := r.c.localArgument(e.caller, e.call, position); local != "" {
			r.unreadAt(n, c, "it calls its parameter "+paramName(key)+", which "+e.caller.function()+" passes the local variable "+local+
				", which names no function the walk follows there: "+paramAdvice)
			return nil
		}
	}
	argument := r.c.paramArgument(e.caller, e.call, e.callee, index, at)
	got := r.c.funcsOf(e.caller, argument, false, false, map[any]bool{})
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
		r.unreadAt(n, c, "it calls its parameter "+paramName(key)+", which "+e.caller.function()+" passes a value the census cannot follow: "+paramAdvice)
	case len(fns) == 0 && len(got.params) == 0 && !inert:
		r.unreadAt(n, c, "it calls its parameter "+paramName(key)+", which "+e.caller.function()+" passes a value that names no function: "+paramAdvice)
	}
	return fns
}

// paramName names key's parameter by its name, or by its index where the census reads its
// function from its summary.
func paramName(key paramKey) string {
	switch {
	case key.param < 0:
		return "receiver"
	case key.param < len(key.fn.params):
		return key.fn.params[key.param].Name()
	}
	return strconv.Itoa(key.param)
}

// literal reports whether n is a function literal.
func (n *node) literal() bool {
	return n.lit != nil || n.fn != nil && n.fn.Function.Name == ""
}

// handed reports whether a call of n's can run literal, a literal n declares: called in place, or
// passed as an argument. A judge's walk enters such a literal only through that call, so a literal
// handed to a callee counts only where the callee runs it (walk.callees).
func (r *run) handed(n *node, literal *node) bool {
	return slices.ContainsFunc(n.calls, func(c *call) bool { return slices.Contains(c.callees, literal) || slices.Contains(c.walk, literal) })
}

// runs reports whether c, a call of caller's, runs callee itself, rather than passing it: callee is
// the function or the method it names, one its summary runs (program.CallSite.Runs), a function a
// row of routeLayerTable names for it, or one its func value names.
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

// runsItself is each of c's callees that c, a call of n's, runs itself (runs).
func (r *run) runsItself(n *node, c *call) []*node {
	var runs []*node
	for _, callee := range c.callees {
		if r.runs(n, c, callee) {
			runs = append(runs, callee)
		}
	}
	return runs
}

// receiverShift is 1 where e's call runs its callee, a method, through a value that takes the
// receiver as its first argument (a method expression's), and 0 for any other: in package api's
// syntax where the call's function type takes one parameter more than the method, so that a call
// of a variadic method by its name passing extra arguments is no such call; in any other package
// where the call passes one argument more than the method takes.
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

// localArgument is the name of the local variable the argument at index of c, a call of caller's
// syntax, is: a variable caller's own body declares, which is none of its parameters; "" for any
// other argument, a spread slice among them, whose elements are read (funcArgument).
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
