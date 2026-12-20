package capabilitycensus

import (
	"go/ast"
	"go/types"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
)

// funcs is what a func value can be: the functions it names, the parameters of the function it is
// read in that hold it (for a call's path to follow, funcsOf), and unread where it can be a value
// the census cannot follow.
type funcs struct {
	fns    []*node
	params []int
	unread bool
}

func (f *funcs) add(more funcs) {
	for _, fn := range more.fns {
		if !slices.Contains(f.fns, fn) {
			f.fns = append(f.fns, fn)
		}
	}
	for _, param := range more.params {
		if !slices.Contains(f.params, param) {
			f.params = append(f.params, param)
		}
	}
	f.unread = f.unread || more.unread
}

// paramKey is a parameter of a function followed to every call of the function.
type paramKey struct {
	fn    *node
	param int
}

// storedKey is a variable or a field whose writes are followed.
type storedKey string

// funcsKey is a func value of a call of a function, read once: the value it calls through (index
// throughIndex), or its argument at index (-1 its receiver).
type funcsKey struct {
	fn    *node
	call  *call
	index int
}

// throughIndex is the funcsKey index of the value a call runs through.
const throughIndex = -2

// callFuncs is what v, a ReadFuncCall of n's, calls through can be (funcsOf), read once for its
// call.
func (r *reader) callFuncs(n *node, v value) funcs {
	key := funcsKey{fn: n, call: v.call, index: throughIndex}
	if held, ok := r.funcsRead[key]; ok && v.call != nil {
		return held
	}
	var all funcs
	for _, each := range v.of {
		all.add(r.funcsOf(n, each, false, map[any]bool{}))
	}
	if v.call != nil {
		r.funcsRead[key] = all
	}
	return all
}

// argumentFuncs is what argument index of c, a call of n's, can be as a func value (funcsOf), read
// once for the call.
func (r *reader) argumentFuncs(n *node, c *call, index int) funcs {
	key := funcsKey{fn: n, call: c, index: index}
	if held, ok := r.funcsRead[key]; ok && c != nil {
		return held
	}
	all := r.funcsOf(n, r.funcArgument(n, c, index), false, map[any]bool{})
	if c != nil {
		r.funcsRead[key] = all
	}
	return all
}

// funcsOf is what v, a func value read in n, can be, by the rules an error value is followed by: a
// function literal or a named function; nil, which is none; the result of a call, followed into
// the returns of each function the call runs, a parameter of that function read at the call; a
// parameter of n, kept for the call's path to follow, or, with sites, followed into its argument
// at every call of n (paramFuncs); a capture, read as the variable in the function that declares
// it, whose parameters are followed at every call of that function; a value a variable or a field
// holds, through the functions and the parameters the program writes there (storedFuncs). Any
// other value is unread.
func (r *reader) funcsOf(n *node, v value, sites bool, seen map[any]bool) funcs {
	switch v.kind {
	case program.ReadFunc:
		return funcs{fns: []*node{v.target}}
	case program.ReadNil:
		return funcs{}
	case program.ReadEither:
		var all funcs
		for _, each := range v.of {
			all.add(r.funcsOf(n, each, sites, seen))
		}
		return all
	case program.ReadParam:
		if !sites {
			return funcs{params: []int{v.number}}
		}
		return r.paramFuncs(n, v.number, seen)
	case program.ReadResult:
		return r.resultFuncs(n, v, sites, seen)
	case program.ReadCapture:
		var all funcs
		for _, each := range v.of {
			all.add(r.funcsOf(v.frame, each, true, seen))
		}
		return all
	case program.ReadStored:
		return r.storedFuncs(v.name, seen)
	}
	return funcs{unread: true}
}

// resultFuncs is what result v.number of v.call, a call of n's, can be as a func value: each func
// value the returns of each function the call runs give, where a parameter of that function is
// read at the call. A call of a method of an interface that a type outside the module can be the
// value of, and a call of a function the census does not hold or a walk stop holds, is unread.
func (r *reader) resultFuncs(n *node, v value, sites bool, seen map[any]bool) funcs {
	if strings.HasPrefix(v.name, program.InterfaceResult) && (v.call == nil || r.outsideInterface(strings.TrimPrefix(v.name, program.InterfaceResult))) {
		return funcs{unread: true}
	}
	callees := r.followed(v.call)
	if len(callees) == 0 {
		return funcs{unread: true}
	}
	key := followKey{call: v.call, result: v.number}
	if seen[key] {
		return funcs{}
	}
	seen[key] = true
	defer delete(seen, key)
	var all funcs
	for _, callee := range callees {
		if r.walkStopped[callee.name] {
			all.unread = true
			continue
		}
		for _, from := range r.funcReturnsOf(callee, v.number) {
			got := r.funcsOf(callee, from, false, seen)
			all.add(funcs{fns: got.fns, unread: got.unread})
			for _, param := range got.params {
				all.add(r.funcsOf(n, r.funcArgument(n, v.call, param), sites, seen))
			}
		}
	}
	return all
}

// paramFuncs is what parameter param of n (-1 its receiver) can be as a func value at every call
// of n the program holds. It is unread where n is a function literal, or a function its program
// takes as a value, whose calls through the value the census cannot list, and where the program
// holds no call of n.
func (r *reader) paramFuncs(n *node, param int, seen map[any]bool) funcs {
	key := paramKey{n, param}
	if seen[key] {
		return funcs{}
	}
	seen[key] = true
	defer delete(seen, key)
	if r.takenAsValue(n) {
		return funcs{unread: true}
	}
	callers := r.callersOf(n)
	if len(callers) == 0 {
		return funcs{unread: true}
	}
	var all funcs
	for _, each := range callers {
		all.add(r.funcsOf(each.fn, r.funcArgument(each.fn, each.call, param), true, seen))
	}
	return all
}

// storedFuncs is what the variable or field key holds as a func value, or as the elements of a
// slice, an array or a map of them: each function the program writes there, and each parameter it
// writes there, followed at every call of its function. It is unread where a write stores any
// other value, takes the key's address or writes its element type through another slice, where a
// function written there is one the census does not hold, and where the program writes it
// nowhere.
func (r *reader) storedFuncs(key string, seen map[any]bool) funcs {
	if seen[storedKey(key)] {
		return funcs{}
	}
	seen[storedKey(key)] = true
	defer delete(seen, storedKey(key))
	fns, params, open, written := r.prog.StoredIn(key)
	if open || !written {
		return funcs{unread: true}
	}
	var all funcs
	for _, fn := range fns {
		if each := r.nodes[fn]; each != nil {
			all.add(funcs{fns: []*node{each}})
		} else {
			all.unread = true
		}
	}
	for _, each := range params {
		holder := r.nodes[each.Func]
		if holder == nil {
			all.unread = true
			continue
		}
		all.add(r.paramFuncs(holder, each.Param, seen))
	}
	return all
}

// funcArgument is where the argument index of c, a call of n's, comes from as a func value, index
// -1 its receiver: read from n's syntax in package api, and from the call's func arguments
// (program.Call.Funcs) in any other package.
func (r *reader) funcArgument(n *node, c *call, index int) value {
	unread := value{kind: program.ReadUnread, name: "argument the census reads nothing of"}
	switch {
	case c == nil:
		return unread
	case n.api:
		if c.expr == nil {
			return unread
		}
		var argument ast.Expr
		switch {
		case index < 0:
			argument = program.FuncReceiver(r.pass.TypesInfo, c.expr)
		case index < len(c.expr.Args) && !(c.expr.Ellipsis.IsValid() && index == len(c.expr.Args)-1):
			argument = c.expr.Args[index]
		}
		if argument == nil {
			return unread
		}
		v := value{kind: program.ReadEither}
		for _, origin := range r.sinkOf(n).FuncOrigins(argument) {
			v.of = append(v.of, r.origin(n, origin))
		}
		return v
	case c.site != nil:
		at := slices.IndexFunc(c.site.Call.Funcs, func(each program.ArgFrom) bool { return each.Index == index })
		if at < 0 {
			return unread
		}
		v := value{kind: program.ReadEither}
		for _, read := range c.site.Call.Funcs[at].From {
			v.of = append(v.of, r.read(n, read))
		}
		return v
	}
	return unread
}

// funcReturnsOf is where n's result index, a func value, comes from at its returns: read from n's
// syntax in package api, and from its summary (program.Function.FuncReturns) in any other.
func (r *reader) funcReturnsOf(n *node, index int) []value {
	var from []value
	switch {
	case n.api:
		for _, returned := range r.sinkOf(n).FuncReturns() {
			if returned.Result == index {
				for _, origin := range returned.From {
					from = append(from, r.origin(n, origin))
				}
			}
		}
	case n.fn != nil:
		for _, returned := range n.fn.Function.FuncReturns {
			if returned.Result == index {
				for _, read := range returned.From {
					from = append(from, r.read(n, read))
				}
			}
		}
	default:
		return []value{{kind: program.ReadUnread}}
	}
	return from
}

// captured is variable, a capture of n, a function literal of package api, read as a func value
// in the function of package api that declares it (program.Sink.Captured); unread where no
// function of package api declares it, or where that function assigns it after n.
func (r *reader) captured(n *node, variable *types.Var) value {
	unread := value{kind: program.ReadUnread, name: "capture " + variable.Name()}
	if n.lit == nil {
		return unread
	}
	var frame *node
	for _, each := range r.all {
		if !each.api || each.body == nil || each == n || each.body.Pos() > n.lit.Pos() || n.lit.End() > each.body.End() {
			continue
		}
		var sig *types.Signature
		switch {
		case each.object != nil:
			sig = each.object.Signature()
		case each.lit != nil:
			sig, _ = r.pass.TypesInfo.TypeOf(each.lit).(*types.Signature)
		}
		declared := each.body.Pos() <= variable.Pos() && variable.Pos() < each.body.End()
		if sig != nil {
			declared = declared || sig.Recv() == variable || slices.Contains(slices.Collect(sig.Params().Variables()), variable) ||
				slices.Contains(slices.Collect(sig.Results().Variables()), variable)
		}
		if declared && (frame == nil || each.body.Pos() > frame.body.Pos()) {
			frame = each
		}
	}
	if frame == nil {
		return unread
	}
	origins, ok := r.sinkOf(frame).Captured(variable, n.lit.Pos())
	if !ok {
		return unread
	}
	v := value{kind: program.ReadCapture, frame: frame}
	for _, origin := range origins {
		v.of = append(v.of, r.origin(frame, origin))
	}
	return v
}

// caller is one call of a function, and the function whose body makes it.
type caller struct {
	fn   *node
	call *call
}

// callersOf is each call of the program that runs n itself, with its arguments: one that names n,
// an implementation of an interface method it names, or a variable or a field that holds n
// (program.CallSite.Runs), and a call of package api's syntax that names n.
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

// runs is each function c runs itself with its arguments (callersOf).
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

// takenAsValue reports whether n is a function literal, or a function a package of the program
// takes as a value (program.Package.Taken): one some calls run through a value.
func (r *reader) takenAsValue(n *node) bool {
	if r.taken == nil {
		r.taken = map[string]bool{}
		for _, pkg := range r.prog.Packages {
			for _, name := range pkg.Taken {
				r.taken[name] = true
			}
		}
	}
	name := textName(n)
	return name == "" || r.taken[name]
}

// conversion is a conversion to an interface of the module (program.Conversion), from the type or
// the interface from.
type conversion struct {
	from         string
	via, outside bool
}

// interfaceValues is each conversion a program makes to each interface of the module, and, once
// read, whether a type outside the module can be each one's value (outside).
type interfaceValues struct {
	conversions map[string][]conversion
	outsides    map[string]bool
}

func newInterfaceValues(packages []*program.Package) *interfaceValues {
	values := &interfaceValues{conversions: map[string][]conversion{}, outsides: map[string]bool{}}
	for _, pkg := range packages {
		for _, each := range pkg.Conversions {
			to := pkg.Strings[each.Interface]
			values.conversions[to] = append(values.conversions[to], conversion{from: pkg.Strings[each.From], via: each.Via, outside: each.Outside})
		}
	}
	return values
}

// outside reports whether a type outside the module can be the value of the interface key: a
// conversion converts a value of such a type to it, or to an interface of the module whose values
// it takes.
func (values *interfaceValues) outside(key string) bool {
	if outside, ok := values.outsides[key]; ok {
		return outside
	}
	visited := map[string]bool{}
	var reaches func(key string) bool
	reaches = func(key string) bool {
		if visited[key] {
			return false
		}
		visited[key] = true
		for _, each := range values.conversions[key] {
			if each.outside || each.via && reaches(each.from) {
				return true
			}
		}
		return false
	}
	values.outsides[key] = reaches(key)
	return values.outsides[key]
}

// outsideInterface reports whether a type outside the module can be the value of the interface
// key in the program (interfaceValues).
func (r *reader) outsideInterface(key string) bool {
	if r.interfaces == nil {
		r.interfaces = newInterfaceValues(r.prog.Packages)
	}
	return r.interfaces.outside(key)
}

// readFuncCallees adds to each call through a func value each function the value can be (funcsOf),
// so a walk enters each function whose errors the follow reads. A parameter of the calling
// function is left to the calls that pass it, whose walk enters what they pass (Passed), as the
// follow reads it along the call's path.
func (r *reader) readFuncCallees() {
	for _, n := range r.all {
		for _, c := range n.calls {
			through, ok := r.throughValue(n, c)
			if !ok {
				continue
			}
			for _, fn := range r.funcsOf(n, through, false, map[any]bool{}).fns {
				if !fn.renders && !slices.Contains(c.callees, fn) {
					c.callees = append(c.callees, fn)
				}
			}
		}
	}
}

// throughValue is the func value c, a call of n's, runs through, read from n's syntax in package
// api and from the call's summary (program.Call.Through) in any other; ok is false for a call of
// a function or a method.
func (r *reader) throughValue(n *node, c *call) (value, bool) {
	through := value{kind: program.ReadEither}
	switch {
	case n.api:
		if c.expr == nil || c.called != nil {
			return value{}, false
		}
		fun, ok := r.pass.TypesInfo.Types[c.expr.Fun]
		if !ok || !fun.IsValue() || fun.IsBuiltin() {
			return value{}, false
		}
		if _, isFunc := fun.Type.Underlying().(*types.Signature); !isFunc {
			return value{}, false
		}
		for _, origin := range r.sinkOf(n).FuncOrigins(c.expr.Fun) {
			through.of = append(through.of, r.origin(n, origin))
		}
	case c.site != nil && len(c.site.Call.Through) > 0:
		for _, read := range c.site.Call.Through {
			through.of = append(through.of, r.read(n, read))
		}
	default:
		return value{}, false
	}
	return through, true
}
